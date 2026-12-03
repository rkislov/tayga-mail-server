package imaplimit

import (
	"bufio"
	"errors"
	"net"
	"strconv"
	"strings"
)

// go-imap v1 allocates a literal before reading it and doesn't expose its
// Reader.MaxLiteralSize on the client. Validate framing before passing it to
// that parser. Literal bodies stream through unchanged (including CRLF/braces).
// Bound both individual literals and aggregate response size.
type LimitedConn struct {
	net.Conn
	reader   *bufio.Reader
	pending  []byte
	literal  int64
	response int64
	limit    int64
}

const LineLimit = 2 << 20

func Limit(conn net.Conn, limit int64) *LimitedConn {
	return &LimitedConn{Conn: conn, reader: bufio.NewReader(conn), limit: limit}
}
func (c *LimitedConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(c.pending) > 0 {
		n := copy(p, c.pending)
		c.pending = c.pending[n:]
		return n, nil
	}
	if c.literal > 0 {
		if int64(len(p)) > c.literal {
			p = p[:c.literal]
		}
		n, e := c.reader.Read(p)
		c.literal -= int64(n)
		return n, e
	}
	var line []byte
	for {
		part, e := c.reader.ReadSlice('\n')
		if len(line)+len(part) > LineLimit {
			return 0, errors.New("IMAP response line exceeds limit")
		}
		line = append(line, part...)
		if e == bufio.ErrBufferFull {
			continue
		}
		if e != nil {
			return 0, e
		}
		break
	}
	c.response += int64(len(line))
	trimmed := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
	if strings.HasSuffix(trimmed, "}") {
		if start := strings.LastIndexByte(trimmed, '{'); start >= 0 {
			count := strings.TrimSuffix(trimmed[start+1:len(trimmed)-1], "+")
			n, e := strconv.ParseUint(count, 10, 32)
			if e == nil {
				if int64(n) > c.limit {
					return 0, errors.New("IMAP literal exceeds message size limit")
				}
				c.literal = int64(n)
				c.response += int64(n)
			}
		}
	}
	if c.response > c.limit+LineLimit {
		return 0, errors.New("IMAP response exceeds size limit")
	}
	if c.literal == 0 {
		c.response = 0
	}
	c.pending = line
	return c.Read(p)
}
