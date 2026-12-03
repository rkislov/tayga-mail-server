package storage

import (
	"context"
	"database/sql"
	"encoding/binary"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDatabaseReleasesAbandonedBackgroundTransaction(t *testing.T) {
	dsn := os.Getenv("TAYGA_TEST_CLUSTER_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set TAYGA_TEST_CLUSTER_POSTGRES_DSN")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	store := NewSQLStore(db, DialectPostgres)
	if err = store.boundBackgroundTx(ctx, tx); err != nil {
		t.Fatal(err)
	}
	var limit string
	if err = tx.QueryRowContext(ctx, `SHOW idle_in_transaction_session_timeout`).Scan(&limit); err != nil || limit != "100s" {
		t.Fatalf("missing server-side lifetime bound: %s %v", limit, err)
	}
	if err = setBackgroundTxTimeout(ctx, tx, 150*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	key := int64(binary.BigEndian.Uint64(id[:8]))
	if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, key); err != nil {
		t.Fatal(err)
	}
	// The original client context remains live. Only the database timeout can
	// terminate this abandoned session and free its transactional writer lock.
	for {
		check, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var released bool
		err = check.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock($1)`, key).Scan(&released)
		check.Rollback()
		if err != nil {
			t.Fatal(err)
		}
		if released {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("database retained abandoned writer lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err = tx.ExecContext(ctx, `SELECT 1`); err == nil {
		t.Fatal("expired transaction still writes")
	}
}
