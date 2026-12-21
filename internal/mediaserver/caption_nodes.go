// SPDX-License-Identifier: Apache-2.0
package mediaserver

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A connection owns all recognizer state for exactly one room. Only retry
// admission, before the first audio frame. Switching mid-word would corrupt
// a transcript. Reserve a slot under the lock before dialing to avoid herds.
type speechNode struct {
	network, address       string
	active, limit, ceiling int
	latency                time.Duration
	retry                  time.Time
}
type speechCluster struct {
	mu     sync.Mutex
	nodes  []*speechNode
	tls    *tls.Config
	source string
}

func newSpeechCluster(o Options) (*speechCluster, error) {
	c := &speechCluster{source: o.CaptionSource}
	seen := map[string]bool{}
	for _, raw := range strings.Split(o.CaptionNodes, ",") {
		// A configured quota also weights the very first burst of connections,
		// before any remote node has advertised its own room limit.
		raw, query, hasQuery := strings.Cut(strings.TrimSpace(raw), "?")
		if raw == "" || seen[raw] || len(seen) >= 64 {
			return nil, errors.New("invalid or duplicate caption node")
		}
		seen[raw] = true
		n := &speechNode{ceiling: o.CaptionRooms}
		if hasQuery {
			value, ok := strings.CutPrefix(query, "rooms=")
			quota, err := strconv.ParseUint(value, 10, 16)
			if !ok || err != nil || quota == 0 || quota > 250 {
				return nil, errors.New("expected caption node quota ?rooms=1..250")
			}
			n.ceiling = min(int(quota), o.CaptionRooms)
		}
		n.limit = n.ceiling
		scheme, addr, ok := strings.Cut(raw, "://")
		if !ok {
			return nil, errors.New("expected unix:// or tls:// caption node")
		}
		n.address = addr
		switch scheme {
		case "unix":
			if !filepath.IsAbs(addr) || filepath.Clean(addr) != addr {
				return nil, errors.New("expected absolute caption node socket")
			}
			n.network = "unix"
		case "tls":
			host, port, err := net.SplitHostPort(addr)
			p, perr := strconv.ParseUint(port, 10, 16)
			if err != nil || host == "" || p == 0 || perr != nil {
				return nil, errors.New("invalid caption node host:port")
			}
			if ip, e := netip.ParseAddr(host); e == nil && ip.IsUnspecified() {
				return nil, errors.New("missing caption node address")
			}
			n.network = "tcp"
			if c.tls == nil {
				ca, err := os.ReadFile(o.CaptionNodeCA)
				if err != nil {
					return nil, fmt.Errorf("caption node CA: %w", err)
				}
				roots := x509.NewCertPool()
				if !roots.AppendCertsFromPEM(ca) {
					return nil, errors.New("invalid caption node CA")
				}
				cert, err := tls.LoadX509KeyPair(o.CaptionNodeCert, o.CaptionNodeKey)
				if err != nil {
					return nil, fmt.Errorf("caption client certificate: %w", err)
				}
				c.tls = &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13}
			}
		default:
			return nil, errors.New("unsupported caption node transport")
		}
		c.nodes = append(c.nodes, n)
	}
	return c, nil
}

func (c *speechCluster) reserve(seen map[*speechNode]bool) *speechNode {
	c.mu.Lock()
	defer c.mu.Unlock()
	var best *speechNode
	var score float64
	now := time.Now()
	for _, n := range c.nodes {
		if seen[n] || n.active >= n.limit || now.Before(n.retry) {
			continue
		}
		// Latency is measured over a full 100 ms input batch. Use a bounded
		// penalty so that a recovered idle node gets probed again.
		cost := float64(n.active+1) / float64(n.limit) * (1 + min(4.0, float64(n.latency)/float64(100*time.Millisecond)))
		if best == nil || cost < score {
			best, score = n, cost
		}
	}
	if best != nil {
		best.active++
	}
	return best
}

func (c *speechCluster) dial(ctx context.Context, n *speechNode) (net.Conn, *bufio.Scanner, int) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var conn net.Conn
	var err error
	if n.network == "unix" {
		conn, err = (&net.Dialer{}).DialContext(ctx, n.network, n.address)
	} else {
		conn, err = (&tls.Dialer{Config: c.tls}).DialContext(ctx, n.network, n.address)
	}
	if err != nil {
		return nil, nil, 0
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	deadline, _ := ctx.Deadline()
	_ = conn.SetDeadline(deadline)
	scan := bufio.NewScanner(conn)
	scan.Buffer(make([]byte, 4096), 512<<10)
	if scan.Scan() && stop() {
		fields := strings.Fields(scan.Text())
		if len(fields) == 3 && fields[0] == "ready" && fields[1] == c.source {
			limit, e := strconv.Atoi(fields[2])
			if e == nil && limit > 0 && limit <= 250 && conn.SetDeadline(time.Time{}) == nil {
				return conn, scan, limit
			}
		}
	}
	stop()
	_ = conn.Close()
	return nil, nil, 0
}

func (c *speechCluster) acquire(parent context.Context) (*captionWorker, func()) {
	ctx, cancel := context.WithTimeout(parent, 6*time.Second)
	defer cancel()
	tried := map[*speechNode]bool{}
	for ctx.Err() == nil {
		n := c.reserve(tried)
		if n == nil {
			break
		}
		tried[n] = true
		conn, scan, limit := c.dial(ctx, n)
		c.mu.Lock()
		if conn == nil {
			n.active--
			if parent.Err() == nil {
				n.retry = time.Now().Add(2 * time.Second)
			}
			c.mu.Unlock()
			continue
		}
		n.limit = min(n.ceiling, limit)
		c.mu.Unlock()
		done := make(chan struct{})
		closeConn := sync.OnceFunc(func() { _ = conn.Close(); close(done) })
		w := &captionWorker{stdin: conn, scan: scan, cancel: closeConn, done: done}
		w.observe = func(d time.Duration) {
			c.mu.Lock()
			n.latency = (7*n.latency + d) / 8
			c.mu.Unlock()
		}
		return w, sync.OnceFunc(func() {
			closeConn()
			c.mu.Lock()
			n.active--
			if n.active == 0 {
				n.latency = 0
			}
			if parent.Err() == nil {
				n.retry = time.Now().Add(2 * time.Second)
			}
			c.mu.Unlock()
		})
	}
	return nil, nil
}
