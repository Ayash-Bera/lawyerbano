package db_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestPasswordChangeFloorMigration(t *testing.T) {
	if os.Getenv("T02_PASSWORD_FLOOR_TEST") != "1" {
		t.Skip("requires explicitly owned disposable floor lane")
	}
	ownerURL, runtimeURL := os.Getenv("TEST_MIGRATION_DATABASE_URL"), os.Getenv("TEST_DATABASE_URL")
	var port string
	for _, entry := range []struct{ raw, user string }{{ownerURL, "lawyerbano_owner"}, {runtimeURL, "lawyerbano_app"}} {
		parsed, err := url.Parse(entry.raw)
		if err != nil || parsed.Scheme != "postgres" || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "" || parsed.Path != "/lawyerbano_test" || parsed.User == nil || parsed.User.Username() != entry.user || parsed.RawQuery != "sslmode=disable" || parsed.Fragment != "" {
			t.Fatal("requires owned disposable loopback lane")
		}
		if port != "" && port != parsed.Port() {
			t.Fatal("fixture ports differ")
		}
		port = parsed.Port()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := db.Migrate(ctx, ownerURL); err != nil {
		t.Fatal(err)
	}
	config, err := pgx.ParseConfig(ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	owner, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close(context.Background())
	pool, err := db.Open(ctx, runtimeURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var columns int
	if err := owner.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema='app' AND table_name='identity_security' AND column_name LIKE 'password_reset_floor_%'`).Scan(&columns); err != nil || columns != 4 {
		t.Fatalf("floor columns=%d error=%v", columns, err)
	}
	up, err := os.ReadFile("migrations/000042_password_change_floor.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	down, err := os.ReadFile("migrations/000042_password_change_floor.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	must := func(query string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(query, code string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, query, args...)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != code {
			t.Fatalf("wanted SQLSTATE%s, got %v", code, err)
		}
	}
	downRefused := func() {
		t.Helper()
		_, err := owner.Exec(ctx, string(down))
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "55000" {
			t.Fatalf("unsafe rollback accepted: %v", err)
		}
	}
	must(string(down))
	subject := "auth0|floor-" + uuid.NewString()
	legacy := "auth0|legacy-" + uuid.NewString()
	issuer := "https://floor.example/"
	operations := []string{uuid.NewString(), uuid.NewString(), uuid.NewString()}
	legacyState := sha256.Sum256([]byte(uuid.NewString()))
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := owner.Exec(cleanup, "DELETE FROM app.login_transactions WHERE state_hash=$1", legacyState[:]); err != nil {
			t.Error(err)
		}
		if _, err := owner.Exec(cleanup, "DELETE FROM app.identity_security WHERE issuer=$1 AND subject=ANY($2)", issuer, []string{subject, legacy}); err != nil {
			t.Error(err)
		}
		if _, err := owner.Exec(cleanup, "DELETE FROM app.security_operations WHERE id=ANY($1::uuid[])", operations); err != nil {
			t.Error(err)
		}
	}()
	must(`INSERT INTO app.identity_security(issuer,subject,password_reset,blocked,revision) VALUES($1,$2,'original-provider-value',true,7),($1,$3,'',false,1)`, issuer, legacy, subject)
	must(`INSERT INTO app.login_transactions(state_hash,browser_hash,nonce,verifier,return_path,expires_at) VALUES($1,$1,'legacy-nonce','legacy-verifier','/account',$2)`, legacyState[:], time.Now().Add(10*time.Minute))
	must(string(up))
	var oldTransactionUnbound bool
	if err := owner.QueryRow(ctx, `SELECT reauthentication_session_id IS NULL AND reauthentication_generation IS NULL AND reauthentication_issuer IS NULL AND reauthentication_subject IS NULL AND nonce='legacy-nonce' AND verifier='legacy-verifier' AND return_path='/account' FROM app.login_transactions WHERE state_hash=$1`, legacyState[:]).Scan(&oldTransactionUnbound); err != nil || !oldTransactionUnbound {
		t.Fatal("migration invented or rewrote old transaction binding", err)
	}
	var empty bool
	var snapshot string
	var blocked bool
	var revision uint64
	if err := owner.QueryRow(ctx, `SELECT password_reset_floor_at IS NULL AND password_reset_floor_operation_id IS NULL AND password_reset_floor_semantic_hash IS NULL AND password_reset_floor_revision=0,password_reset,blocked,revision FROM app.identity_security WHERE issuer=$1 AND subject=$2`, issuer, legacy).Scan(&empty, &snapshot, &blocked, &revision); err != nil || !empty || snapshot != "original-provider-value" || !blocked || revision != 7 {
		t.Fatal("migration invented or rewrote old authority", err)
	}
	hash := sha256.Sum256([]byte("schema-fixture-original-command"))
	nextHash := sha256.Sum256([]byte("schema-fixture-next-command"))
	for _, operation := range operations {
		must(`INSERT INTO app.security_operations(id,kind,request_hash,intent_body) VALUES($1,'password_changed',$2,$3)`, operation, hash[:], []byte("schema fixture only"))
	}
	update := `UPDATE app.identity_security SET password_reset_floor_at=$3,password_reset_floor_operation_id=$4,password_reset_floor_semantic_hash=$5,password_reset_floor_revision=$6 WHERE issuer=$1 AND subject=$2`
	r1 := time.Date(2026, 11, 22, 12, 0, 0, 123000000, time.UTC)
	r2 := r1.Add(time.Minute)
	apply := func(at time.Time, operation string, hash []byte, revision int) {
		t.Helper()
		if _, err := pool.Exec(ctx, update, issuer, subject, at, operation, hash, revision); err != nil {
			t.Fatal(err)
		}
	}
	refused(update, "23514", issuer, subject, r1, operations[0], hash[:], 2)
	refused(update, "23514", issuer, subject, r1, operations[0], hash[:31], 1)
	refused(update, "23514", issuer, subject, r1.Add(time.Microsecond), operations[0], hash[:], 1)
	refused(update, "23503", issuer, subject, r1, uuid.NewString(), hash[:], 1)
	apply(r1, operations[0], hash[:], 1)
	apply(r1, operations[0], hash[:], 1)
	refused(update, "23514", issuer, subject, r1.Add(-time.Second), operations[1], nextHash[:], 2)
	refused(update, "23514", issuer, subject, r1, operations[1], nextHash[:], 1)
	refused(update, "23514", issuer, subject, r1, operations[0], nextHash[:], 1)
	refused(update, "23514", issuer, subject, r1, operations[0], hash[:], 2)
	refused(update, "23514", issuer, subject, r2, operations[0], hash[:], 2)
	refused(update, "23514", issuer, subject, r2, operations[1], nextHash[:], 1)
	refused(update, "23514", issuer, subject, r2, operations[1], nextHash[:], 3)
	refused(`UPDATE app.identity_security SET password_reset_floor_at=NULL,password_reset_floor_operation_id=NULL,password_reset_floor_semantic_hash=NULL,password_reset_floor_revision=0 WHERE issuer=$1 AND subject=$2`, "23514", issuer, subject)
	refused(`UPDATE app.identity_security SET password_reset_floor_at='infinity',password_reset_floor_operation_id=$3,password_reset_floor_revision=2 WHERE issuer=$1 AND subject=$2`, "23514", issuer, subject, operations[1])
	apply(r2, operations[1], nextHash[:], 2)
	var at time.Time
	var operation string
	var savedHash []byte
	var floorRevision int
	var checked *time.Time
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT password_reset_floor_at,password_reset_floor_operation_id,password_reset_floor_semantic_hash,password_reset_floor_revision,checked_at,exists_at_provider,password_reset FROM app.identity_security WHERE issuer=$1 AND subject=$2`, issuer, subject).Scan(&at, &operation, &savedHash, &floorRevision, &checked, &exists, &snapshot); err != nil || !at.Equal(r2) || operation != operations[1] || string(savedHash) != string(nextHash[:]) || floorRevision != 2 || checked != nil || exists || snapshot != "" {
		t.Fatal("incorrect floor projection", err)
	}
	var rls, canDelete, canExecute bool
	if err := pool.QueryRow(ctx, `SELECT relrowsecurity,has_table_privilege(current_user,'app.identity_security','DELETE'),has_function_privilege(current_user,'app.guard_password_reset_floor()','EXECUTE') FROM pg_class WHERE oid='app.identity_security'::regclass`).Scan(&rls, &canDelete, &canExecute); err != nil || !rls || canDelete || canExecute {
		t.Fatal("runtime privileges expanded", err)
	}
	refused("DELETE FROM app.identity_security WHERE issuer=$1 AND subject=$2", "42501", issuer, subject)
	downRefused()
	must("DELETE FROM app.identity_security WHERE issuer=$1 AND subject=$2", issuer, subject)
	testReauthenticationBindingSchema(t, ctx, owner, pool, downRefused)
	must("UPDATE app.recovery_barrier SET held=false WHERE singleton")
	downRefused()
	must("UPDATE app.recovery_barrier SET held=true WHERE singleton")
	must(string(down))
	must("UPDATE app.recovery_barrier SET held=false WHERE singleton")
	if _, err := owner.Exec(ctx, string(up)); err == nil {
		t.Fatal("migration accepted without recovery hold")
	} else {
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "55000" {
			t.Fatal("migration did not reach recovery hold refusal", err)
		}
	}
	must("UPDATE app.recovery_barrier SET held=true WHERE singleton")
	must(string(up))
	t.Log("password floor migration assertions passed")
}

func testReauthenticationBindingSchema(t *testing.T, ctx context.Context, owner *pgx.Conn, runtime *pgxpool.Pool, downRefused func()) {
	t.Helper()
	state := sha256.Sum256([]byte(uuid.NewString()))
	browser := sha256.Sum256([]byte(uuid.NewString()))
	expires := time.Now().Add(10 * time.Minute)
	session := uuid.NewString()
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := owner.Exec(cleanup, `DELETE FROM app.login_transactions WHERE state_hash=$1`, state[:]); err != nil {
			t.Error(err)
		}
	}()
	insert := `INSERT INTO app.login_transactions(state_hash,browser_hash,nonce,verifier,return_path,expires_at,reauthentication_session_id,reauthentication_generation,reauthentication_issuer,reauthentication_subject) VALUES($1,$2,'nonce','verifier','/account/security',$3,$4,$5,$6,$7)`
	for _, binding := range [][]any{
		{nil, 1, "https://issuer.example/", "auth0|original"},
		{session, nil, "https://issuer.example/", "auth0|original"},
		{session, 1, nil, "auth0|original"},
		{session, 1, "https://issuer.example/", nil},
		{session, nil, nil, nil},
		{session, 0, "https://issuer.example/", "auth0|original"},
		{session, -1, "https://issuer.example/", "auth0|original"},
		{uuid.Nil.String(), 1, "https://issuer.example/", "auth0|original"},
		{session, 1, "", "auth0|original"},
		{session, 1, strings.Repeat("a", 513), "auth0|original"},
		{session, 1, "https://issuer.example/", ""},
		{session, 1, "https://issuer.example/", strings.Repeat("a", 256)},
	} {
		args := append([]any{state[:], browser[:], expires}, binding...)
		_, err := runtime.Exec(ctx, insert, args...)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) || pg.Code != "23514" {
			t.Fatalf("invalid reauthentication binding accepted: %v", err)
		}
	}
	if _, err := runtime.Exec(ctx, insert, state[:], browser[:], expires, nil, nil, nil, nil); err != nil {
		t.Fatal("signed-out transaction refused", err)
	}
	var unbound bool
	if err := runtime.QueryRow(ctx, `DELETE FROM app.login_transactions WHERE state_hash=$1 RETURNING reauthentication_session_id IS NULL AND reauthentication_generation IS NULL AND reauthentication_issuer IS NULL AND reauthentication_subject IS NULL`, state[:]).Scan(&unbound); err != nil || !unbound {
		t.Fatal("signed-out transaction acquired binding", err)
	}
	if _, err := runtime.Exec(ctx, insert, state[:], browser[:], expires, session, 7, "https://issuer.example/", "auth0|original"); err != nil {
		t.Fatal("original binding requires no live session foreign key", err)
	}
	downRefused()
	var gotSession, issuer, subject string
	var generation uint64
	if err := runtime.QueryRow(ctx, `DELETE FROM app.login_transactions WHERE state_hash=$1 RETURNING reauthentication_session_id,reauthentication_generation,reauthentication_issuer,reauthentication_subject`, state[:]).Scan(&gotSession, &generation, &issuer, &subject); err != nil || gotSession != session || generation != 7 || issuer != "https://issuer.example/" || subject != "auth0|original" {
		t.Fatal("original binding changed on consumption", err)
	}
	var rls, canUpdate bool
	if err := runtime.QueryRow(ctx, `SELECT relrowsecurity,has_table_privilege(current_user,'app.login_transactions','UPDATE') FROM pg_class WHERE oid='app.login_transactions'::regclass`).Scan(&rls, &canUpdate); err != nil || !rls || canUpdate {
		t.Fatal("transaction runtime privileges expanded", err)
	}
}
