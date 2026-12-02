package mattermost

import (
	"net/url"
	"sync"
	"testing"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
	"github.com/tayga/tms/internal/testutil/postgresfixture"
)

func TestSocketScratchIsolationAndReset(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres", "postgres-binary"} {
		t.Run(driver, func(t *testing.T) {
			var f *fixture
			if driver != "sqlite" {
				st, dsn := postgresfixture.Open(t)
				if driver == "postgres-binary" {
					u, err := url.Parse(dsn)
					if err != nil {
						t.Fatal(err)
					}
					q := u.Query()
					q.Set("binary_parameters", "yes")
					u.RawQuery = q.Encode()
					st, err = storage.OpenExisting(t.Context(), config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: u.String()}})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { st.Close() })
				}
				f = setupStore(t, st)
			} else {
				f = setup(t)
			}
			for _, token := range f.tokens {
				if _, err := f.api.authenticate(t.Context(), token); err != nil {
					t.Fatal(err)
				}
			}
			var wg sync.WaitGroup
			failures := make(chan string, 16)
			for n := 0; n < 16; n++ {
				wg.Add(1)
				go func(n int) {
					defer wg.Done()
					var scratch storage.User
					for i := 0; i < 32; i++ {
						j := (i + n) % len(f.users)
						scratch.DisplayName = "must not survive"
						scratch.Roles = "system_admin"
						u, _, err := f.api.socketDeliveryInto(t.Context(), f.tokens[j], "", &scratch)
						if err != nil || u != &scratch || u.ID != f.users[j].ID || u.TenantID != f.users[j].TenantID || u.DomainID != f.users[j].DomainID || !u.Enabled || u.DisplayName != "" || u.Roles != "" {
							failures <- "stale/shared scratch or identity"
							return
						}
					}
					if u, _, err := f.api.socketDeliveryInto(t.Context(), "invalid-token", "", &scratch); err == nil || u != nil {
						failures <- "invalid token exposed previous user"
					}
				}(n)
			}
			wg.Wait()
			close(failures)
			for err := range failures {
				t.Error(err)
			}
		})
	}
}
