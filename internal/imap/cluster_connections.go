package imapserver

import (
	"crypto/tls"
	"net"
	"sync"
)

// Track transports rather than go-imap session objects: closing a transport is
// safe while a command changes authentication or SELECT state. The protocol
// goroutine owns session cleanup after the connection is interrupted.
type updateListener struct {
	net.Listener
	hub *Hub
}

func (l *updateListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if tracked := l.hub.trackConnection(c); tracked != nil {
			return tracked, nil
		}
	}
}

type updateConnection struct {
	net.Conn
	hub  *Hub
	once sync.Once
	err  error
}

func (c *updateConnection) Close() error {
	c.once.Do(func() {
		c.hub.mu.Lock()
		delete(c.hub.connections, c)
		c.hub.mu.Unlock()
		c.err = c.Conn.Close()
	})
	return c.err
}
func (h *Hub) trackConnection(c net.Conn) net.Conn {
	h.mu.Lock()
	if h.busRequired && !h.busReady {
		h.mu.Unlock()
		c.Close()
		return nil
	}
	tracked := &updateConnection{Conn: c, hub: h}
	if h.connections == nil {
		h.connections = make(map[*updateConnection]struct{})
	}
	h.connections[tracked] = struct{}{}
	h.mu.Unlock()
	return tracked
}

// A notification gap has no replay cursor in IMAP. Clients must reconnect and
// SELECT again before trusting their sequence numbers and mailbox counts.
func (h *Hub) busState(ready bool) {
	h.mu.Lock()
	h.busRequired = true
	h.busReady = ready
	connections := h.detachConnectionsLocked()
	h.mu.Unlock()
	closeUpdateConnections(connections)
}
func (h *Hub) detachConnectionsLocked() []*updateConnection {
	connections := make([]*updateConnection, 0, len(h.connections))
	for c := range h.connections {
		connections = append(connections, c)
	}
	clear(h.connections)
	// Drop queued counts from the old sessions before new clients SELECT.
	for _, ch := range h.subs {
	drain:
		for {
			select {
			case <-ch:
			default:
				break drain
			}
		}
	}
	return connections
}
func (h *Hub) resync() {
	h.mu.Lock()
	connections := h.detachConnectionsLocked()
	h.mu.Unlock()
	closeUpdateConnections(connections)
}
func closeUpdateConnections(connections []*updateConnection) {
	for _, c := range connections {
		// A fault reset must not wait for a TLS close_notify from an unresponsive
		// peer. Closing the raw transport also interrupts an in-flight handshake.
		if secure, ok := c.Conn.(*tls.Conn); ok {
			_ = secure.NetConn().Close()
		}
		_ = c.Close()
	}
}

func (h *Hub) busHealthy() { h.mu.Lock(); h.busReady = true; h.mu.Unlock() }
