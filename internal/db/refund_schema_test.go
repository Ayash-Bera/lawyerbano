package db_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/jackc/pgx/v5"
)

func TestDisposableRefundSchemaPrivileges(t *testing.T) {
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	if ownerURL == "" || runtimeURL == "" {
		t.Skip("disposable database variables are not set")
	}
	if !strings.Contains(ownerURL, "127.0.0.1:") || !strings.Contains(ownerURL, "/lawyerbano_test?") {
		t.Fatal("requires disposable database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := db.Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	pool, err := db.Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	owner, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(ctx)
	for _, table := range []string{"refund_cases", "refund_current_requests", "refund_decisions", "refund_dispatches", "refund_observations"} {
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM app."+table).Scan(&count); err != nil {
			t.Fatal("required backend read", table, err)
		}
		var rls bool
		if err := owner.QueryRow(ctx, "SELECT relrowsecurity FROM pg_class WHERE oid=$1::regclass", "app."+table).Scan(&rls); err != nil || !rls {
			t.Fatal("private RLS", table, err)
		}
		if _, err := pool.Exec(ctx, "DELETE FROM app."+table); err == nil {
			t.Fatal("runtime delete", table)
		}
	}
	for _, table := range []string{"refund_decisions", "refund_dispatches", "refund_observations"} {
		if _, err := pool.Exec(ctx, "UPDATE app."+table+" SET created_at=created_at"); err == nil {
			t.Fatal("runtime immutable update", table)
		}
	}
}
