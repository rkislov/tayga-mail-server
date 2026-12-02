// Package postgresfixture provides isolated, opt-in integration databases.
package postgresfixture

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

func Open(t testing.TB) (storage.Driver, string) {
	t.Helper()
	raw := os.Getenv("TAYGA_TEST_CLUSTER_POSTGRES_DSN")
	if raw == "" {
		t.Skip("set TAYGA_TEST_CLUSTER_POSTGRES_DSN for PostgreSQL integration tests")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		t.Fatal("test DSN must be a PostgreSQL URL")
	}
	admin, err := sql.Open("postgres", raw)
	if err != nil {
		t.Fatal(err)
	}
	schema := "dynamic_data_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer admin.Close()
		if _, err := admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); err != nil {
			t.Error(err)
		}
	})
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	st, err := storage.Open(context.Background(), config.StorageConfig{Driver: "postgres", Postgres: config.PostgresConfig{DSN: u.String()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st, u.String()
}
