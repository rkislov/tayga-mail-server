package pgnotify

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

// A real local TCP peer that speaks just enough PostgreSQL to stall an actual
// lib/pq handshake, LISTEN or Ping while the listener's mutex is held.
func stalledPeer(t *testing.T, phase string) (string, <-chan struct{}) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	reached := make(chan struct{})
	done := make(chan struct{})
	peerCtx, cancelPeer := context.WithCancel(context.Background())
	// Access to conn stays in this goroutine; cleanup waits for it via done.
	t.Cleanup(func() {
		cancelPeer()
		ln.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("PostgreSQL peer did not stop")
		}
	})
	go func() {
		defer close(done)
		c, e := ln.Accept()
		if e != nil {
			return
		}
		conn := c
		defer conn.Close()
		stop := context.AfterFunc(peerCtx, func() { conn.Close() })
		defer stop()
		conn.SetDeadline(time.Now().Add(StartupTimeout + 5*time.Second))
		reader := bufio.NewReader(conn)
		var length uint32
		if binary.Read(reader, binary.BigEndian, &length) != nil || length < 8 || length > 10000 {
			return
		}
		if _, e = io.CopyN(io.Discard, reader, int64(length)-4); e != nil {
			return
		}
		if phase == "handshake" {
			close(reached)
			io.Copy(io.Discard, reader)
			return
		}
		send := func(kind byte, data []byte) {
			conn.Write(append(append([]byte{kind}, byteLen(len(data)+4)...), data...))
		}
		send('R', []byte{0, 0, 0, 0})
		send('S', []byte("server_version\x0016.0\x00"))
		send('Z', []byte{'I'})
		// The first query is LISTEN, and the second is Ping.
		for n := 0; n < 2; n++ {
			if _, e = reader.ReadByte(); e != nil {
				return
			}
			if binary.Read(reader, binary.BigEndian, &length) != nil || length < 4 || length > 10000 {
				return
			}
			if _, e = io.CopyN(io.Discard, reader, int64(length)-4); e != nil {
				return
			}
			if phase == "listen" || n == 1 {
				close(reached)
				io.Copy(io.Discard, reader)
				return
			}
			send('C', []byte("LISTEN\x00"))
			send('Z', []byte{'I'})
		}
	}()
	return "postgres://test@" + ln.Addr().String() + "/test?sslmode=disable", reached
}
func byteLen(n int) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, uint32(n)); return b }

func TestCancellationInterruptsHandshakeListenAndPing(t *testing.T) {
	for _, phase := range []string{"handshake", "listen", "ping"} {
		t.Run(phase, func(t *testing.T) {
			dsn, reached := stalledPeer(t, phase)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				listener, err := Start(ctx, dsn, "test_channel", nil)
				if err != nil {
					result <- err
					return
				}
				defer listener.Close()
				if phase != "ping" {
					result <- fmt.Errorf("start unexpectedly completed")
					return
				}
				result <- listener.Ping()
			}()
			select {
			case <-reached:
			case err := <-result:
				t.Fatal("peer phase not reached", err)
			case <-time.After(3 * time.Second):
				t.Fatal("peer phase not reached")
			}
			cancel()
			select {
			case err := <-result:
				if err == nil {
					t.Fatal("canceled operation succeeded")
				}
				if phase != "ping" && !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("cancellation blocked behind lib/pq listener lock")
			}
		})
	}
}
func TestStartupDeadlineInterruptsHandshake(t *testing.T) {
	dsn, reached := stalledPeer(t, "handshake")
	started := time.Now()
	_, err := Start(context.Background(), dsn, "test_channel", nil)
	if err == nil {
		t.Fatal("unresponsive PostgreSQL accepted")
	}
	select {
	case <-reached:
	default:
		t.Fatal("no handshake attempted")
	}
	if elapsed := time.Since(started); elapsed < StartupTimeout || elapsed > StartupTimeout+2*time.Second {
		t.Fatal("startup deadline", elapsed, err)
	}
}
