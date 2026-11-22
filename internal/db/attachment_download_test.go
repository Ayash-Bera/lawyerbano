package db_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

func newDownloadFixture(t *testing.T) (financeFixture, *db.AttachmentStore, string, uint64) {
	t.Helper()
	f := newFinanceFixture(t)
	f.captured(t)
	staff := f.actor(t, "super_admin")
	course := db.NewCourseworkStore(f.pool, f.accounts, f.store)
	store := db.NewAttachmentStore(f.pool, course)
	material, err := course.CreateMaterial(f.ctx, staff, f.request.BatchID, uuid.NewString(), coursework.MaterialInput{Title: "Download fixture"})
	if err != nil {
		t.Fatal(err)
	}
	upload, receipt, work := uuid.NewString(), uuid.NewString(), uuid.NewString()
	digest := sha256.Sum256([]byte("The deed is recorded.\n"))
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_uploads(id,owner_id,session_id,batch_id,material_id,purpose,filename,expected_bytes,state,expires_at) VALUES($1,$2,$3,$4,$5,'material','notes.txt',22,'released',clock_timestamp()+interval '1 hour')`, upload, staff.Account.ID, staff.ID, f.request.BatchID, material.MaterialID); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_receipts(id,upload_id,owner_id,batch_id,material_id,purpose,object_key,object_etag,sha256,byte_length) VALUES($1,$2,$3,$4,$5,'material',$6,'frozen-etag',$7,22)`, receipt, upload, staff.Account.ID, f.request.BatchID, material.MaterialID, "frozen/"+upload+"/"+work, digest[:]); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_work(id,upload_id,kind,phase,expected_revision,budget_ms) VALUES($1,$2,'attachment_scan','scan',1,20000)`, work, upload); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_scan_attempts(id,work_id,upload_id,lease_generation,receipt_id,sha256,byte_length,state,evidence,released_at) VALUES($1,$1,$2,1,$3,$4,22,'released','{"fixture":"grant_authorization_only"}',clock_timestamp()+interval '1 millisecond')`, work, upload, receipt, digest[:]); err != nil {
		t.Fatal(err)
	}
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_scan_heads(receipt_id,scan_id,state) VALUES($1,$2,'released')`, receipt, work); err != nil {
		t.Fatal(err)
	}
	published, err := course.PublishMaterial(f.ctx, staff, material.MaterialID, uuid.NewString(), coursework.PublishInput{ExpectedRevision: 1, ReceiptIDs: []string{receipt}})
	if err != nil {
		t.Fatal(err)
	}
	return f, store, receipt, published.Revision
}

func TestDisposableAttachmentDownloadGrant(t *testing.T) {
	f, store, receipt, revision := newDownloadFixture(t)
	digest := sha256.Sum256([]byte("The deed is recorded.\n"))
	operation := uuid.NewString()
	token := sha256.Sum256([]byte("local-opaque-grant"))
	grant, err := store.IssueDownload(f.ctx, f.session, receipt, operation, revision, token, time.Minute)
	if err != nil || grant.ReceiptID != receipt || grant.ExpiresAt.IsZero() || grant.URL != "" {
		t.Fatal("current entitled issue", grant, err)
	}
	again, err := store.IssueDownload(f.ctx, f.session, receipt, operation, revision, token, time.Minute)
	if err != nil || again != grant {
		t.Fatal("grant retry changed original", again, err)
	}
	if _, err = store.IssueDownload(f.ctx, f.session, receipt, operation, revision, sha256.Sum256([]byte("replacement")), time.Minute); !errors.Is(err, attachments.ErrConflict) {
		t.Fatal("grant intent changed", err)
	}
	foreign := f.actor(t, "student")
	if _, err = store.IssueDownload(f.ctx, foreign, receipt, uuid.NewString(), revision, sha256.Sum256([]byte("foreign")), time.Minute); err == nil {
		t.Fatal("foreign learner issued grant")
	}
	var wait sync.WaitGroup
	results := make(chan error, 2)
	sources := make(chan attachments.DownloadSource, 1)
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			source, err := store.RedeemDownload(f.ctx, token)
			if err == nil && (source.Receipt.ID != receipt || source.Receipt.Object.SHA256 != hex.EncodeToString(digest[:]) || source.Filename != "notes.txt") {
				err = errors.New("wrong download bytes")
			}
			if err == nil {
				sources <- source
			}
			results <- err
		}()
	}
	wait.Wait()
	success := 0
	for range 2 {
		if err := <-results; err == nil {
			success++
		} else if !errors.Is(err, attachments.ErrNotFound) {
			t.Fatal("unexpected redemption error", err)
		}
	}
	if success != 1 {
		t.Fatal("grant was not single use", success)
	}
	original := <-sources
	if err := store.RevalidateDownload(f.ctx, original); err != nil {
		t.Fatal("original consumed redemption refused", err)
	}
	for _, change := range []func(*attachments.DownloadSource){
		func(s *attachments.DownloadSource) { s.Redemption.Hash[0] ^= 1 },
		func(s *attachments.DownloadSource) {
			s.Redemption.ConsumedAt = s.Redemption.ConsumedAt.Add(time.Microsecond)
		},
		func(s *attachments.DownloadSource) { s.Receipt.Object.ETag = "substituted-object" },
		func(s *attachments.DownloadSource) { s.Receipt.Binding.BatchID = uuid.NewString() },
		func(s *attachments.DownloadSource) { s.Filename = "substituted-name" },
	} {
		changed := original
		change(&changed)
		if err := store.RevalidateDownload(f.ctx, changed); err == nil {
			t.Fatal("altered original redemption accepted")
		}
	}
	if _, err = store.IssueDownload(f.ctx, f.session, receipt, operation, revision, token, time.Minute); !errors.Is(err, attachments.ErrConflict) {
		t.Fatal("consumed retry minted grant", err)
	}
	expiring := sha256.Sum256([]byte("expiring"))
	short, err := store.IssueDownload(f.ctx, f.session, receipt, uuid.NewString(), revision, expiring, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if delay := time.Until(short.ExpiresAt); delay > 0 {
		if delay > 2*time.Second {
			t.Fatal("unbounded grant TTL", delay)
		}
		time.Sleep(delay + 10*time.Millisecond)
	}
	if _, err = store.RedeemDownload(f.ctx, expiring); !errors.Is(err, attachments.ErrNotFound) {
		t.Fatal("expired grant redeemed", err)
	}
	t.Run("session expires during grant lock wait", func(t *testing.T) {
		hash := sha256.Sum256([]byte("session-expiry"))
		if _, err := store.IssueDownload(f.ctx, f.session, receipt, uuid.NewString(), revision, hash, time.Minute); err != nil {
			t.Fatal(err)
		}
		var original, expires time.Time
		if err := f.owner.QueryRow(f.ctx, "SELECT idle_expires_at FROM app.identity_sessions WHERE id=$1", f.session.ID).Scan(&original); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET idle_expires_at=$2 WHERE id=$1", f.session.ID, original); err != nil {
				t.Error(err)
			}
		}()
		lock, err := f.owner.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Rollback(context.Background())
		if _, err = lock.Exec(f.ctx, "SELECT token_hash FROM app.attachment_download_grants WHERE token_hash=$1 FOR UPDATE", hash[:]); err != nil {
			t.Fatal(err)
		}
		if err = f.owner.QueryRow(f.ctx, "UPDATE app.identity_sessions SET idle_expires_at=clock_timestamp()+interval '1 second' WHERE id=$1 RETURNING idle_expires_at", f.session.ID).Scan(&expires); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(f.ctx, 4*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { _, err := store.RedeemDownload(ctx, hash); done <- err }()
		blocked := false
		for until := time.Now().Add(700 * time.Millisecond); time.Now().Before(until); {
			if err = lock.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))").Scan(&blocked); err != nil {
				t.Fatal(err)
			}
			if blocked {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !blocked || !time.Now().Before(expires) {
			t.Fatal("redemption did not reach grant row before session expiry")
		}
		time.Sleep(time.Until(expires) + 10*time.Millisecond)
		if err = lock.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case err = <-done:
			if !errors.Is(err, identity.ErrSessionStale) {
				t.Fatal("expired session redeemed after grant row wait", err)
			}
		case <-ctx.Done():
			t.Fatal("grant row wait exceeded test bound", ctx.Err())
		}
		var consumed bool
		if err = f.owner.QueryRow(f.ctx, "SELECT consumed_at IS NOT NULL FROM app.attachment_download_grants WHERE token_hash=$1", hash[:]).Scan(&consumed); err != nil || consumed {
			t.Fatal("expired session consumed grant", consumed, err)
		}
	})
	revoked := sha256.Sum256([]byte("revoked"))
	if _, err = store.IssueDownload(f.ctx, f.session, receipt, uuid.NewString(), revision, revoked, time.Minute); err != nil {
		t.Fatal(err)
	}

	guard, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Rollback(context.Background())
	if _, err = guard.Exec(f.ctx, "SELECT singleton FROM app.security_guard WHERE singleton FOR UPDATE"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := store.RedeemDownload(ctx, revoked); done <- err }()
	blocked := false
	for until := time.Now().Add(time.Second); time.Now().Before(until); {
		var count int
		if err = guard.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND pg_backend_pid()=ANY(pg_blocking_pids(pid))").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			blocked = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !blocked {
		t.Fatal("redemption did not reach current authorization guard")
	}
	if _, err = guard.Exec(ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID); err != nil {
		t.Fatal(err)
	}
	if err = guard.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if !errors.Is(err, identity.ErrSessionStale) {
			t.Fatal("revocation during wait did not refuse current session", err)
		}
	case <-ctx.Done():
		t.Fatal("redemption exceeded bounded guard wait", ctx.Err())
	}
	var consumed bool
	if err = f.owner.QueryRow(f.ctx, "SELECT consumed_at IS NOT NULL FROM app.attachment_download_grants WHERE token_hash=$1", revoked[:]).Scan(&consumed); err != nil || consumed {
		t.Fatal("denied redemption consumed grant", consumed, err)
	}
}
