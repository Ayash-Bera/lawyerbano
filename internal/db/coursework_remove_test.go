package db_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestDisposableCourseworkRemoveMaterial(t *testing.T) {
	f, files, receipt, revision := newDownloadFixture(t)
	store := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	staff := f.actor(t, "super_admin")
	var material, before, after string
	if err := f.owner.QueryRow(f.ctx, "SELECT material_id,to_jsonb(r)::text FROM app.attachment_receipts r WHERE id=$1", receipt).Scan(&material, &before); err != nil {
		t.Fatal(err)
	}
	for _, actor := range []identity.Session{f.session, f.actor(t, "instructor"), f.actor(t, "admin")} {
		if _, err := store.RemoveMaterial(f.ctx, actor, material, uuid.NewString(), revision); !errors.Is(err, identity.ErrForbidden) {
			t.Fatal("ungranted actor removed material", err)
		}
	}
	if _, err := store.RemoveMaterial(f.ctx, staff, material, uuid.NewString(), revision-1); !errors.Is(err, coursework.ErrConflict) {
		t.Fatal("stale removal accepted", err)
	}
	hash := sha256.Sum256([]byte("remove-material-grant"))
	if _, err := files.IssueDownload(f.ctx, f.session, receipt, uuid.NewString(), revision, hash, time.Minute); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	removed, err := store.RemoveMaterial(f.ctx, staff, material, key, revision)
	if err != nil || removed.Revision != revision+1 {
		t.Fatal("current removal", removed, err)
	}
	again, err := store.RemoveMaterial(f.ctx, staff, material, key, revision)
	if err != nil || again != removed {
		t.Fatal("removal retry changed original", again, err)
	}
	if _, err := store.RemoveMaterial(f.ctx, staff, material, key, revision+1); !errors.Is(err, coursework.ErrConflict) {
		t.Fatal("removal intent was replaced", err)
	}
	for _, actor := range []identity.Session{staff, f.session} {
		page, err := store.Materials(f.ctx, actor, f.request.BatchID, "", 20)
		if err != nil || len(page.Materials) != 0 {
			t.Fatal("removed material still listed", page, err)
		}
		if _, err := store.Material(f.ctx, actor, material); !errors.Is(err, coursework.ErrNotFound) {
			t.Fatal("removed material still readable", err)
		}
	}
	if _, err := files.RedeemDownload(f.ctx, hash); !errors.Is(err, attachments.ErrNotFound) {
		t.Fatal("removed material grant redeemed", err)
	}
	if _, err := store.EditMaterial(f.ctx, staff, material, uuid.NewString(), coursework.MaterialInput{ExpectedRevision: removed.Revision, Title: "Resurrected"}); !errors.Is(err, coursework.ErrNotFound) {
		t.Fatal("removed material edited", err)
	}
	if _, err := store.PublishMaterial(f.ctx, staff, material, uuid.NewString(), coursework.PublishInput{ExpectedRevision: removed.Revision, ReceiptIDs: []string{receipt}}); !errors.Is(err, coursework.ErrNotFound) {
		t.Fatal("removed material republished", err)
	}
	if _, err := files.CreateUpload(f.ctx, staff, material, uuid.NewString(), attachments.UploadInput{ExpectedRevision: removed.Revision, Filename: "new.txt", Bytes: 3}, attachments.UploadLimits{TTL: time.Hour, WorkTimeout: 20 * time.Second, AccountBytes: 1 << 30, BatchBytes: 1 << 30}); !errors.Is(err, coursework.ErrNotFound) {
		t.Fatal("removed material accepted upload", err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT to_jsonb(r)::text FROM app.attachment_receipts r WHERE id=$1", receipt).Scan(&after); err != nil || after != before {
		t.Fatal("removal changed retained receipt", err)
	}
	var history, references int
	var hidden bool
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.coursework_material_revisions WHERE material_id=$1", material).Scan(&history); err != nil || history != 3 {
		t.Fatal("revision history lost", history, err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.coursework_material_files WHERE receipt_id=$1", receipt).Scan(&references); err != nil || references != 1 {
		t.Fatal("historical object reference lost", references, err)
	}
	if err := f.owner.QueryRow(f.ctx, "SELECT removed AND NOT published FROM app.coursework_material_revisions WHERE material_id=$1 AND revision=$2", material, removed.Revision).Scan(&hidden); err != nil || !hidden {
		t.Fatal("removal revision missing", err)
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", staff.Account.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RemoveMaterial(f.ctx, staff, material, key, revision); err == nil {
		t.Fatal("removed replay bypassed revoked authority")
	}
}

func TestDisposableCourseworkMaterialMutationExpiryAfterWait(t *testing.T) {
	for _, kind := range []string{"remove", "edit", "publish"} {
		t.Run(kind, func(t *testing.T) {
			f, _, receipt, revision := newDownloadFixture(t)
			store := db.NewCourseworkStore(f.pool, f.accounts, f.store)
			staff := f.actor(t, "super_admin")
			var material, before, after string
			if err := f.owner.QueryRow(f.ctx, "SELECT m.id,to_jsonb(m)::text FROM app.coursework_materials m JOIN app.attachment_receipts r ON r.material_id=m.id WHERE r.id=$1", receipt).Scan(&material, &before); err != nil {
				t.Fatal(err)
			}
			conn, err := pgx.Connect(f.ctx, f.owner.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			lock, err := conn.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Rollback(context.Background())
			if _, err := lock.Exec(f.ctx, "SELECT id FROM app.coursework_materials WHERE id=$1 FOR UPDATE", material); err != nil {
				t.Fatal(err)
			}
			var expires time.Time
			if err := f.owner.QueryRow(f.ctx, "UPDATE app.identity_sessions SET idle_expires_at=clock_timestamp()+interval '1 second' WHERE id=$1 RETURNING idle_expires_at", staff.ID).Scan(&expires); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(f.ctx, 4*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				var err error
				switch kind {
				case "remove":
					_, err = store.RemoveMaterial(ctx, staff, material, uuid.NewString(), revision)
				case "edit":
					_, err = store.EditMaterial(ctx, staff, material, uuid.NewString(), coursework.MaterialInput{ExpectedRevision: revision, Title: "Changed after expiry"})
				case "publish":
					_, err = store.PublishMaterial(ctx, staff, material, uuid.NewString(), coursework.PublishInput{ExpectedRevision: revision, ReceiptIDs: []string{receipt}})
				}
				done <- err
			}()
			blocked := false
			for until := time.Now().Add(700 * time.Millisecond); time.Now().Before(until); {
				if err := lock.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if !blocked || !time.Now().Before(expires) {
				t.Fatal("mutation did not reach material lock before session expiry")
			}
			time.Sleep(time.Until(expires) + 10*time.Millisecond)
			if err := lock.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if !errors.Is(err, identity.ErrSessionStale) {
					t.Errorf("expired session mutated material after reached lock wait: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("material wait exceeded original bound", ctx.Err())
			}
			if err := f.owner.QueryRow(f.ctx, "SELECT to_jsonb(m)::text FROM app.coursework_materials m WHERE id=$1", material).Scan(&after); err != nil || before != after {
				t.Fatal("expired mutation changed material", err)
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.coursework_material_revisions WHERE material_id=$1", material).Scan(&count); err != nil || count != 2 {
				t.Fatal("expired mutation left a revision", count, err)
			}
		})
	}
}
