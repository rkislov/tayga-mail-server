// Package pgnotify bounds PostgreSQL notification transport operations and
// ensures cancellation closes sockets even while lib/pq holds its listener lock.
package pgnotify

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/lib/pq"
)

const StartupTimeout = 10 * time.Second
const ReadTimeout = 45 * time.Second
const WriteTimeout = 5 * time.Second

type Listener struct {
	*pq.Listener
	cancel context.CancelFunc
	once   sync.Once
	err    error
}

func (l *Listener) Close() error {
	l.once.Do(func() {
		// Close the sockets first. pq.Close alone waits for the mutex held by Ping
		// and LISTEN, which can themselves be blocked waiting for a network reply.
		l.cancel()
		// lib/pq sends to Notify without a cancellation select. Drain after close
		// so a full buffer cannot strand its reconnect goroutine forever.
		go func() {
			for range l.Notify {
			}
		}()
		l.err = l.Listener.Close()
	})
	return l.err
}

// Start subscribes before returning. Callers must Ping at least every 15s:
// absence of replies for ReadTimeout forces a reconnect and a gap notification.
func Start(ctx context.Context, dsn, channel string, event pq.EventCallbackType) (*Listener, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	networkCtx, cancel := context.WithCancel(ctx)
	raw := pq.NewDialListener(&dialer{ctx: networkCtx}, dsn, time.Second, 10*time.Second, event)
	l := &Listener{Listener: raw, cancel: cancel}
	// Parent cancellation interrupts a connection attempt, TLS handshake, LISTEN
	// and Ping. The raw socket also observes networkCtx directly.
	context.AfterFunc(networkCtx, func() { l.Close() })
	timer := time.AfterFunc(StartupTimeout, func() { l.Close() })
	err := l.Listen(channel)
	stopped := timer.Stop()
	if err != nil || !stopped || networkCtx.Err() != nil {
		l.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, fmt.Errorf("listen %s: %w", channel, err)
		}
		return nil, fmt.Errorf("listen %s: startup deadline exceeded", channel)
	}
	return l, nil
}

type dialer struct{ ctx context.Context }

func (d *dialer) Dial(network, address string) (net.Conn, error) {
	return d.DialTimeout(network, address, 5*time.Second)
}
func (d *dialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	if timeout <= 0 || timeout > 5*time.Second {
		timeout = 5 * time.Second
	}
	conn, err := (&net.Dialer{Timeout: timeout, KeepAlive: 15 * time.Second}).DialContext(d.ctx, network, address)
	if err != nil {
		return nil, err
	}
	c := &connection{Conn: conn}
	c.stop = context.AfterFunc(d.ctx, func() { _ = conn.Close() })
	return c, nil
}

type connection struct {
	net.Conn
	stop func() bool
	once sync.Once
	err  error
}

func (c *connection) Close() error {
	c.once.Do(func() { c.stop(); c.err = c.Conn.Close() })
	return c.err
}
func (c *connection) Read(p []byte) (int, error) {
	if err := c.Conn.SetReadDeadline(time.Now().Add(ReadTimeout)); err != nil {
		return 0, err
	}
	return c.Conn.Read(p)
}
func (c *connection) Write(p []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Now().Add(WriteTimeout)); err != nil {
		return 0, err
	}
	return c.Conn.Write(p)
}
