package fetchmail

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	imapwire "github.com/tayga/tms/internal/imaplimit"
	"io"
	"net"
	"strings"
)

const imapLineLimit = imapwire.LineLimit

func limitIMAP(conn net.Conn, limit int64) *imapwire.LimitedConn { return imapwire.Limit(conn, limit) }

// Upgrade before starting the IMAP parser so the resource guard sees plaintext
// on both implicit TLS and STARTTLS connections. Discard pre-TLS capabilities;
// client.New will obtain fresh capabilities over the verified TLS connection.
func imapStartTLS(ctx context.Context, conn net.Conn, tlsOpts *tls.Config) (net.Conn, error) {
	r := bufio.NewReader(conn)
	greeting, err := popLine(r)
	if err != nil || !strings.HasPrefix(strings.ToUpper(greeting), "* OK") {
		return nil, errors.New("IMAP greeting rejected")
	}
	if _, err = io.WriteString(conn, "collector_tls STARTTLS\r\n"); err != nil {
		return nil, err
	}
	for i := 0; i < 50; i++ {
		line, e := popLine(r)
		if e != nil {
			return nil, e
		}
		if strings.HasPrefix(line, "*") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "collector_tls" || strings.ToUpper(fields[1]) != "OK" {
			return nil, errors.New("IMAP STARTTLS unavailable")
		}
		if r.Buffered() != 0 {
			return nil, errors.New("unexpected data before IMAP TLS handshake")
		}
		tc := tls.Client(conn, tlsOpts)
		if err = tc.HandshakeContext(ctx); err != nil {
			return nil, err
		}
		return &imapReplayConn{Conn: tc, reader: io.MultiReader(strings.NewReader("* OK secure connection ready\r\n"), tc)}, nil
	}
	return nil, errors.New("IMAP STARTTLS response exceeds limit")
}

type imapReplayConn struct {
	net.Conn
	reader io.Reader
}

func (c *imapReplayConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
