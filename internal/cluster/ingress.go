package cluster

import (
	"context"
	"math/rand/v2"
	"net/http"
	"strings"
)

// MailIngressAccount is a transport route, not ownership of an account or
// workspace. SMTP routes recipients only after their identities are known.
const MailIngressAccount = "service:mail-ingress"

// AuthIngressAccount is restricted to authentication HTTP routes. Its state
// lives in SQL, so an ingress restart never transfers an exclusive writer.
const AuthIngressAccount = "service:auth-ingress"

func AuthIngressRequest(r *http.Request) bool {
	switch r.URL.Path {
	case "/api/v1/android/enroll", "/api/v1/android/check-in":
		return r.Method == http.MethodPost
	case "/api/v1/android/module-bootstrap":
		return r.Method == http.MethodGet
	default:
		return r.Method != http.MethodConnect && strings.HasPrefix(r.URL.Path, "/api/v1/auth/")
	}
}

func (d *Directory) AuthIngress(ctx context.Context) (Route, error) {
	return d.ingress(ctx, AuthIngressAccount)
}
func (d *Directory) CheckAuthIngress(ctx context.Context, r Route) error {
	return d.checkIngress(ctx, r, AuthIngressAccount)
}

func MailIngressRequest(r *http.Request) bool {
	if r.Method != http.MethodConnect {
		return false
	}
	switch r.URL.Path {
	case TunnelPrefix + "smtp", TunnelPrefix + "submission", TunnelPrefix + "smtps", TunnelPrefix + "sieve":
		return true
	}
	return false
}

// Ingress selects a live ready backend without creating a persistent account
// assignment. Loss of an ingress is not a transfer of mailbox ownership.
func (d *Directory) Ingress(ctx context.Context) (Route, error) {
	return d.ingress(ctx, MailIngressAccount)
}

func (d *Directory) ingress(ctx context.Context, account string) (Route, error) {
	if d == nil || d.DB == nil {
		return Route{}, ErrUnavailable
	}
	rows, err := d.DB.QueryContext(ctx, `SELECT node_id,incarnation,endpoint,capacity FROM dynamic_cluster_nodes WHERE state='ready' AND heartbeat>clock_timestamp()-$1::interval ORDER BY node_id`, d.timeout().String())
	if err != nil {
		return Route{}, err
	}
	defer rows.Close()
	var chosen Route
	var total int64
	for rows.Next() {
		candidate := Route{Account: account, Generation: 1}
		var capacity int64
		if err = rows.Scan(&candidate.NodeID, &candidate.Incarnation, &candidate.URL, &capacity); err != nil {
			return Route{}, err
		}
		total += capacity
		if rand.Int64N(total) < capacity {
			chosen = candidate
		}
	}
	if err = rows.Err(); err != nil {
		return Route{}, err
	}
	if total == 0 {
		return Route{}, ErrUnavailable
	}
	return chosen, nil
}

func (d *Directory) CheckIngress(ctx context.Context, r Route) error {
	return d.checkIngress(ctx, r, MailIngressAccount)
}

func (d *Directory) checkIngress(ctx context.Context, r Route, account string) error {
	if d == nil || d.DB == nil {
		return ErrUnavailable
	}
	if r.Account != account || r.Generation != 1 {
		return ErrStale
	}
	var ready bool
	if err := d.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM dynamic_cluster_nodes WHERE node_id=$1 AND incarnation=$2 AND state='ready' AND heartbeat>clock_timestamp()-$3::interval)`, r.NodeID, r.Incarnation, d.timeout().String()).Scan(&ready); err != nil {
		return err
	}
	if !ready {
		return ErrStale
	}
	return nil
}
