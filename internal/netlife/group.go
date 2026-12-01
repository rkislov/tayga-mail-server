// Package netlife owns native protocol transports independently of protocol
// session state. Cancellation interrupts sockets and context-aware operations.
package netlife

import (
	"context"
	"errors"
	"net"
	"sync"
)

type Group struct {
	mu          sync.Mutex
	ctx         context.Context
	cancel      context.CancelFunc
	closed      bool
	closeDone   chan struct{}
	closeErr    error
	listeners   map[*listener]struct{}
	connections map[*connection]struct{}
}

func (g *Group) Start(parent context.Context) error {
	if err := parent.Err(); err != nil {
		return err
	}
	g.mu.Lock()
	if g.closed || g.ctx != nil {
		g.mu.Unlock()
		return net.ErrClosed
	}
	g.ctx, g.cancel = context.WithCancel(parent)
	ctx := g.ctx
	g.mu.Unlock()
	context.AfterFunc(ctx, func() { g.Close() })
	return nil
}
func (g *Group) Context() context.Context {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ctx != nil {
		return g.ctx
	}
	return context.Background()
}

// Track must wrap the raw listener before tls.NewListener: protocol libraries
// detect implicit TLS by asserting *tls.Conn, which must remain outermost.
func (g *Group) Track(raw net.Listener) (net.Listener, error) {
	g.mu.Lock()
	if g.closed || (g.ctx != nil && g.ctx.Err() != nil) {
		g.mu.Unlock()
		raw.Close()
		return nil, net.ErrClosed
	}
	l := &listener{Listener: raw, group: g}
	if g.listeners == nil {
		g.listeners = make(map[*listener]struct{})
	}
	g.listeners[l] = struct{}{}
	g.mu.Unlock()
	return l, nil
}
func (g *Group) Close() error {
	g.mu.Lock()
	if g.closed {
		done := g.closeDone
		g.mu.Unlock()
		<-done
		return g.closeErr
	}
	g.closed = true
	g.closeDone = make(chan struct{})
	cancel := g.cancel
	listeners := make([]*listener, 0, len(g.listeners))
	for l := range g.listeners {
		listeners = append(listeners, l)
	}
	connections := make([]*connection, 0, len(g.connections))
	for c := range g.connections {
		connections = append(connections, c)
	}
	g.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	var first error
	closeOne := func(e error) {
		if e != nil && !errors.Is(e, net.ErrClosed) && first == nil {
			first = e
		}
	}
	for _, l := range listeners {
		closeOne(l.Close())
	}
	for _, c := range connections {
		closeOne(c.Close())
	}
	g.closeErr = first
	close(g.closeDone)
	return first
}

type listener struct {
	net.Listener
	group *Group
	once  sync.Once
	err   error
}

func (l *listener) Close() error {
	l.once.Do(func() {
		l.group.mu.Lock()
		delete(l.group.listeners, l)
		l.group.mu.Unlock()
		l.err = l.Listener.Close()
	})
	return l.err
}
func (l *listener) Accept() (net.Conn, error) {
	raw, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	g := l.group
	g.mu.Lock()
	if g.closed || (g.ctx != nil && g.ctx.Err() != nil) {
		g.mu.Unlock()
		raw.Close()
		return nil, net.ErrClosed
	}
	c := &connection{Conn: raw, group: g}
	if g.connections == nil {
		g.connections = make(map[*connection]struct{})
	}
	g.connections[c] = struct{}{}
	g.mu.Unlock()
	return c, nil
}

type connection struct {
	net.Conn
	group *Group
	once  sync.Once
	err   error
}

func (c *connection) Close() error {
	c.once.Do(func() { c.group.mu.Lock(); delete(c.group.connections, c); c.group.mu.Unlock(); c.err = c.Conn.Close() })
	return c.err
}
