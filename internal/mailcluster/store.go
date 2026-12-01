// Package mailcluster routes mailbox filesystem operations between backends.
package mailcluster

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/tayga/tms/internal/cluster"
	"github.com/tayga/tms/internal/mailstore"
	"github.com/tayga/tms/internal/storage"
)

const Prefix = "/__cluster/mail/"

func Account(userID string) string { return "mail:" + userID }

type Backend struct {
	Context   context.Context
	Directory *cluster.Directory
	Node      cluster.Node
	Store     storage.Driver
	Mailstore *mailstore.Store
	Peers     map[string]bool
	Client    *http.Client
	Before    func() error
	MaxBytes  int64
}

func (b *Backend) PeerAllowed(r *http.Request) bool {
	return r.TLS != nil && len(r.TLS.VerifiedChains) > 0 && len(r.TLS.VerifiedChains[0]) > 0 && b.Peers[r.TLS.VerifiedChains[0][0].Subject.CommonName]
}

type request struct {
	Route     cluster.Route       `json:"route"`
	Operation mailstore.Operation `json:"operation"`
}
type response struct {
	Result  mailstore.Result `json:"result"`
	Error   string           `json:"error,omitempty"`
	Missing bool             `json:"missing,omitempty"`
}

func NewClient(config *tls.Config) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = config.Clone()
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (b *Backend) limit() int64 {
	if b.MaxBytes > 0 {
		return b.MaxBytes
	}
	return 128 << 20
}

func (b *Backend) Route(op mailstore.Operation) (mailstore.Result, bool, error) {
	ctx := b.Context
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	email := op.Email
	if email == "" {
		var err error
		email, _, err = b.Mailstore.AccountPath(op.Path)
		if err != nil {
			return mailstore.Result{}, true, err
		}
	}
	u, err := b.Store.GetUserByEmail(ctx, email)
	if err != nil {
		return mailstore.Result{}, true, err
	}
	if err = b.Mailstore.ValidateScope(op, u.Email); err != nil {
		return mailstore.Result{}, true, err
	}
	route, err := b.Directory.Resolve(ctx, Account(u.ID))
	if err != nil {
		return mailstore.Result{}, true, err
	}
	if route.NodeID == b.Node.ID && route.Incarnation == b.Node.Incarnation {
		if err = b.Directory.Check(ctx, route); err != nil {
			return mailstore.Result{}, true, err
		}
		if b.Before != nil {
			if err = b.Before(); err != nil {
				return mailstore.Result{}, true, err
			}
		}
		result, err := b.Mailstore.Local().Execute(op)
		return result, true, err
	}
	result, err := b.call(ctx, route, op)
	return result, true, err
}

func (b *Backend) call(ctx context.Context, route cluster.Route, op mailstore.Operation) (mailstore.Result, error) {
	if b.Client == nil {
		return mailstore.Result{}, cluster.ErrUnavailable
	}
	data, err := json.Marshal(request{Route: route, Operation: op})
	if err != nil {
		return mailstore.Result{}, err
	}
	if int64(len(data)) > b.limit() {
		return mailstore.Result{}, errors.New("mail cluster operation exceeds configured transfer limit")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, route.URL+Prefix+"fs", bytes.NewReader(data))
	if err != nil {
		return mailstore.Result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.Client.Do(req)
	if err != nil {
		return mailstore.Result{}, fmt.Errorf("mail cluster connection failed; operation outcome may be unknown: %w", err)
	}
	defer resp.Body.Close()
	var result response
	if err = json.NewDecoder(io.LimitReader(resp.Body, b.limit())).Decode(&result); err != nil {
		return mailstore.Result{}, errors.New("invalid mail cluster response; operation outcome may be unknown")
	}
	if result.Missing {
		return mailstore.Result{}, os.ErrNotExist
	}
	if resp.StatusCode != 200 || result.Error != "" {
		return mailstore.Result{}, fmt.Errorf("mail cluster operation failed (%d)", resp.StatusCode)
	}
	return result.Result, nil
}

func (b *Backend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	write := func(status int, result response) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(result)
	}
	if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 || len(r.TLS.VerifiedChains[0]) == 0 || !b.Peers[r.TLS.VerifiedChains[0][0].Subject.CommonName] {
		write(403, response{Error: "backend certificate required"})
		return
	}
	if r.Method != "POST" || r.URL.Path != Prefix+"fs" {
		write(404, response{Error: "unknown operation"})
		return
	}
	var packet request
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, b.limit()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&packet); err != nil {
		write(400, response{Error: "invalid operation"})
		return
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		write(400, response{Error: "invalid operation"})
		return
	}
	if packet.Route.NodeID != b.Node.ID || packet.Route.Incarnation != b.Node.Incarnation || !strings.HasPrefix(packet.Route.Account, "mail:") {
		write(409, response{Error: "wrong owner"})
		return
	}
	if err := b.Directory.Check(r.Context(), packet.Route); err != nil {
		write(503, response{Error: "stale route"})
		return
	}
	u, err := b.Store.GetUserByID(r.Context(), strings.TrimPrefix(packet.Route.Account, "mail:"))
	if err != nil {
		write(404, response{Error: "unknown account"})
		return
	}
	if err = b.Mailstore.ValidateScope(packet.Operation, u.Email); err != nil {
		write(403, response{Error: "account scope mismatch"})
		return
	}
	if b.Before != nil {
		if err = b.Before(); err != nil {
			write(503, response{Error: "shared volume unavailable"})
			return
		}
	}
	result, err := b.Mailstore.Local().Execute(packet.Operation)
	if err != nil {
		write(500, response{Error: "mailstore operation failed", Missing: errors.Is(err, os.ErrNotExist)})
		return
	}
	write(200, response{Result: result})
}
