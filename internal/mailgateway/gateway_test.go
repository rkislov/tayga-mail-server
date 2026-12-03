package mailgateway

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func TestFrontendRejectsCleartextCredentialsBeforeAuthentication(t *testing.T) {
	for _, protocol := range []string{"imap", "pop3"} {
		t.Run(protocol, func(t *testing.T) {
			server, client := net.Pipe()
			defer client.Close()
			client.SetDeadline(time.Now().Add(3 * time.Second))
			g := &Gateway{PublicTLS: &tls.Config{MinVersion: tls.VersionTLS12}}
			done := make(chan struct{})
			go func() {
				defer close(done)
				if protocol == "imap" {
					g.imap(context.Background(), server, false)
				} else {
					g.pop3(context.Background(), server, false)
				}
			}()
			reader := bufio.NewReader(client)
			if _, err := reader.ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			if protocol == "pop3" {
				fmt.Fprint(client, "USER alice@example.test\r\n")
				if _, err := reader.ReadString('\n'); err != nil {
					t.Fatal(err)
				}
				fmt.Fprint(client, "PASS private-password\r\n")
			} else {
				fmt.Fprint(client, "a LOGIN alice@example.test private-password\r\n")
			}
			line, err := reader.ReadString('\n')
			if err != nil || !strings.Contains(line, "TLS") || strings.Contains(line, "private-password") {
				t.Fatalf("privacy response: %q %v", line, err)
			}
			client.Close()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("session did not close")
			}
		})
	}
}

func TestFrontendIMAPRejectsOversizedLiteralWithoutContinuation(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	client.SetDeadline(time.Now().Add(3 * time.Second))
	done := make(chan struct{})
	go func() { defer close(done); (&Gateway{}).imap(context.Background(), server, false) }()
	reader := bufio.NewReader(client)
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(client, "a LOGIN {1048576}\r\n")
	if line, err := reader.ReadString('\n'); err == nil {
		t.Fatalf("oversized literal accepted: %q", line)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("oversized literal stalled parser")
	}
}
