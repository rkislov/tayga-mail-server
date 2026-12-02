package chat

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestSocketBatchPolicyPlanUsesDistinctScopes(t *testing.T) {
	st, _ := postgresfixture.Open(t)
	ctx := t.Context()
	tenant, err := st.CreateTenant(ctx, "socket-plan")
	if err != nil {
		t.Fatal(err)
	}
	domain, err := st.CreateDomain(ctx, tenant.ID, "socket-plan.test")
	if err != nil {
		t.Fatal(err)
	}
	user, err := st.CreateUser(ctx, &storage.User{TenantID: tenant.ID, DomainID: domain.ID, Email: "user@socket-plan.test", LocalPart: "user", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	token, err := st.CreateOAuthToken(ctx, &storage.OAuthToken{UserID: user.ID, AccessToken: "socket-plan-access", RefreshToken: "socket-plan-refresh", ExpiresAt: time.Now().Add(time.Hour), RefreshExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	s := New(st)
	if err = s.RegisterSession(ctx, token.ID, tenant.ID, domain.ID, time.Now().Add(time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"server", "tenant:" + tenant.ID, "domain:" + tenant.ID + ":" + domain.ID} {
		if err = st.PutSetting(ctx, "mattermost.policy:"+key, `{"enabled":true}`); err != nil {
			t.Fatal(err)
		}
	}
	// The maintenance lease holds one connection; keep one query connection.
	st.DB().SetMaxOpenConns(2)
	if a, err := s.ReadSocketAuthorization(ctx, token.AccessToken, ""); err != nil || a.UserID != user.ID {
		t.Fatal("fixture did not authorize", err)
	}
	for i := 0; i < 12; i++ {
		if _, err = s.ReadSocketAuthorization(ctx, token.AccessToken, ""); err != nil {
			t.Fatal(err)
		}
	}
	var generic, custom int64
	if err = st.DB().QueryRowContext(ctx, `SELECT COALESCE(sum(generic_plans),0)::bigint,COALESCE(sum(custom_plans),0)::bigint FROM pg_prepared_statements WHERE statement LIKE 'WITH requested AS%'`).Scan(&generic, &custom); err != nil {
		t.Fatal(err)
	}
	t.Logf("prepared authorization plan reuse: generic=%d custom=%d", generic, custom)
	requests := make([]map[string]any, 256)
	for i := range requests {
		requests[i] = map[string]any{"i": i, "token": token.AccessToken, "channel": "", "scope": ""}
	}
	raw, err := json.Marshal(requests)
	if err != nil {
		t.Fatal(err)
	}
	queries := map[string]string{"distinct-scopes": socketAuthorizationBatchSQL(), "previous": `SELECT requested.i,authorized.* FROM json_to_recordset($1::json) AS requested(i int,token text,channel text,scope text) CROSS JOIN LATERAL (` + socketAuthorizationSQL("requested.channel", "requested.scope", "requested.token", "$2") + ` LIMIT 1) authorized`}
	for name, q := range queries {
		var plan []byte
		if err = st.DB().QueryRowContext(ctx, "EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON) "+q, string(raw), time.Now().UnixMilli()).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		var tree any
		if err = json.Unmarshal(plan, &tree); err != nil {
			t.Fatal(err)
		}
		scans, maxLoops := 0, float64(0)
		var visit func(any)
		visit = func(v any) {
			switch n := v.(type) {
			case map[string]any:
				if n["Relation Name"] == "settings" {
					scans++
					loops, _ := n["Actual Loops"].(float64)
					if loops > maxLoops {
						maxLoops = loops
					}
				}
				for _, child := range n {
					visit(child)
				}
			case []any:
				for _, child := range n {
					visit(child)
				}
			}
		}
		visit(tree)
		t.Logf("%s: settings scan nodes=%d, max loops=%g for 256 recipients/one scope", name, scans, maxLoops)
		if name == "distinct-scopes" && (scans == 0 || maxLoops > 1) {
			t.Fatalf("policy lookup repeated per recipient: scans=%d loops=%g", scans, maxLoops)
		}
		if dir := os.Getenv("TAYGA_POLICY_PLAN_DIR"); dir != "" {
			if err = os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(dir, fmt.Sprintf("policy-%s-plan.json", name)), plan, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
