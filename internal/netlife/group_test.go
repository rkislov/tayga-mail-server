package netlife

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

func TestCancellationClosesAcceptedConnectionAndListener(t *testing.T) {
	var g Group
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if e := g.Start(ctx); e != nil {
		t.Fatal(e)
	}
	raw, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	listener, e := g.Track(raw)
	if e != nil {
		t.Fatal(e)
	}
	accepted := make(chan net.Conn, 1)
	go func() {
		c, e := listener.Accept()
		if e == nil {
			accepted <- c
		}
	}()
	client, e := net.Dial("tcp", raw.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	var server net.Conn
	select {
	case server = <-accepted:
	case <-time.After(time.Second):
		t.Fatal("accept timeout")
	}
	defer server.Close()
	cancel()
	if e = g.Close(); e != nil {
		t.Fatal(e)
	}
	if g.Context().Err() != context.Canceled {
		t.Fatal("worker context survived cancellation")
	}
	client.SetReadDeadline(time.Now().Add(time.Second))
	var data [1]byte
	if _, e = client.Read(data[:]); e != io.EOF {
		t.Fatal("accepted transport survived", e)
	}
	replacement, e := net.Listen("tcp", raw.Addr().String())
	if e != nil {
		t.Fatal("port retained", e)
	}
	replacement.Close()
	late, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = g.Track(late); e == nil {
		t.Fatal("listener published after cancellation")
	}
	if _, e = late.Accept(); e == nil {
		t.Fatal("late listener leaked")
	}
}
func TestCancellationInterruptsTLSHandshake(t *testing.T) {
	var g Group
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if e := g.Start(ctx); e != nil {
		t.Fatal(e)
	}
	raw, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	tracked, e := g.Track(raw)
	if e != nil {
		t.Fatal(e)
	}
	listener := tls.NewListener(tracked, &tls.Config{})
	handshaking := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		c, e := listener.Accept()
		if e != nil {
			done <- e
			return
		}
		defer c.Close()
		close(handshaking)
		done <- c.(*tls.Conn).Handshake()
	}()
	client, e := net.Dial("tcp", raw.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	defer client.Close()
	<-handshaking
	cancel()
	select {
	case e := <-done:
		if e == nil {
			t.Fatal("handshake succeeded without ClientHello")
		}
	case <-time.After(time.Second):
		t.Fatal("TLS handshake survived cancellation")
	}
	g.Close()
}
func TestAcceptAndCloseRaceDoesNotLeakTransport(t *testing.T) {
	for i := 0; i < 32; i++ {
		var g Group
		ctx, cancel := context.WithCancel(context.Background())
		if e := g.Start(ctx); e != nil {
			t.Fatal(e)
		}
		raw, e := net.Listen("tcp", "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		l, e := g.Track(raw)
		if e != nil {
			t.Fatal(e)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			c, e := l.Accept()
			if e == nil {
				defer c.Close()
				c.SetReadDeadline(time.Now().Add(time.Second))
				var data [1]byte
				c.Read(data[:])
			}
		}()
		c, e := net.Dial("tcp", raw.Addr().String())
		if e != nil {
			t.Fatal(e)
		}
		cancel()
		var wg sync.WaitGroup
		for n := 0; n < 4; n++ {
			wg.Add(1)
			go func() { defer wg.Done(); g.Close() }()
		}
		wg.Wait()
		c.Close()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("accept/close race leaked connection")
		}
	}
}
