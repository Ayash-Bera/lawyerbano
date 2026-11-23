package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func TestDisposableAttendanceCurrentAuthorityAfterAnchorWait(t *testing.T) {
	for _, change := range []string{"current", "security_expired", "blocked"} {
		t.Run(change, func(t *testing.T) {
			f := newLiveTestFixture(t)
			ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
			defer cancel()
			lock, err := f.owner.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback(context.Background())
			if _, err = lock.Exec(ctx, "SELECT account_id FROM app.authorization_anchors WHERE account_id=$1 FOR UPDATE", f.session.Account.ID); err != nil {
				t.Fatal(err)
			}
			command := f.command()
			command.Kind = "attendance_review"
			done := make(chan error, 1)
			applied := false
			go func() {
				_, err := f.store.critical(withLiveAuthorityAnchors(ctx, f.session.Account.ID), command, f.auth, nil, func(context.Context, pgx.Tx) (any, error) {
					applied = true
					return true, nil
				})
				done <- err
			}()
			joined := false
			defer func() {
				cancel()
				_ = lock.Rollback(context.Background())
				if !joined {
					<-done
				}
			}()
			until := time.Now().Add(3 * time.Second)
			for {
				var waiting bool
				if err = lock.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(until) {
					t.Fatal("operation did not reach held account anchor")
				}
				time.Sleep(5 * time.Millisecond)
			}
			switch change {
			case "security_expired":
				_, err = lock.Exec(ctx, "UPDATE app.identity_security SET checked_at=clock_timestamp()-interval '6 minutes' WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject)
			case "blocked":
				_, err = lock.Exec(ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = lock.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			err, joined = <-done, true
			if change == "current" {
				if err != nil || !applied {
					t.Fatal("current authority did not apply", err)
				}
			} else {
				if err == nil || applied || !errors.Is(err, identity.ErrSecurityUnavailable) && !errors.Is(err, identity.ErrForbidden) && !errors.Is(err, identity.ErrSessionStale) {
					t.Fatal("changed authority reached effect", applied, err)
				}
				var operations int
				if err = f.owner.QueryRow(ctx, "SELECT count(*) FROM app.live_operations WHERE id=$1", command.ID).Scan(&operations); err != nil || operations != 0 {
					t.Fatal("unauthorized command retained effect", operations, err)
				}
			}
		})
	}
}
