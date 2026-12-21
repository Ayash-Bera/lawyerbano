package db_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	policy := attachments.ScanPolicy{ConfigVersion: "download-fixture", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 24 * time.Hour, Formats: []string{"text/plain"}}
	store := db.NewAttachmentStore(f.pool, course, policy)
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
	now := time.Now().UTC().Truncate(time.Microsecond)
	evidence, _ := json.Marshal(attachments.ScanEvidence{SHA256: hex.EncodeToString(digest[:]), Bytes: 22, Malware: "clean", Coverage: "complete", Format: "text/plain", EngineVersion: "fixture-engine", SignatureVersion: "fixture-signatures", SignatureUpdatedAt: now.Add(-time.Hour), ConfigVersion: policy.ConfigVersion, ParserPolicyVersion: policy.ParserPolicyVersion, FinishedAt: now})
	if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_scan_attempts(id,work_id,upload_id,lease_generation,receipt_id,sha256,byte_length,state,evidence,finished_at,released_at) VALUES($1,$1,$2,1,$3,$4,22,'released',$5,$6,$6)`, work, upload, receipt, digest[:], string(evidence), now); err != nil {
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
	for _, policy := range []attachments.ScanPolicy{
		{},
		{ConfigVersion: "different-scanner", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 24 * time.Hour, Formats: []string{"text/plain"}},
		{ConfigVersion: "download-fixture", ParserPolicyVersion: "untrusted-parser", MaxSignatureAge: 24 * time.Hour, Formats: []string{"text/plain"}},
	} {
		untrusted := db.NewAttachmentStore(f.pool, db.NewCourseworkStore(f.pool, f.accounts, f.store), policy)
		if _, err := untrusted.IssueDownload(f.ctx, f.session, receipt, operation, revision, token, time.Minute); err == nil {
			t.Fatal("released row without trusted scan policy issued a grant")
		}
	}
	var originalScan string
	var originalEvidence []byte
	if err := f.owner.QueryRow(f.ctx, `SELECT h.scan_id,a.evidence FROM app.attachment_scan_heads h JOIN app.attachment_scan_attempts a ON a.id=h.scan_id WHERE h.receipt_id=$1`, receipt).Scan(&originalScan, &originalEvidence); err != nil {
		t.Fatal(err)
	}
	for n, mutate := range []func(*attachments.ScanEvidence){
		func(v *attachments.ScanEvidence) { *v = attachments.ScanEvidence{} },
		func(v *attachments.ScanEvidence) { v.SHA256 = hex.EncodeToString(make([]byte, 32)) },
		func(v *attachments.ScanEvidence) { v.Malware = "infected" },
		func(v *attachments.ScanEvidence) { v.FinishedAt = time.Now().Add(time.Hour) },
	} {
		var evidence attachments.ScanEvidence
		if err := json.Unmarshal(originalEvidence, &evidence); err != nil {
			t.Fatal(err)
		}
		mutate(&evidence)
		raw, err := json.Marshal(evidence)
		if err != nil {
			t.Fatal(err)
		}
		changedScan := uuid.NewString()
		if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_scan_attempts(id,work_id,upload_id,lease_generation,receipt_id,sha256,byte_length,state,evidence,finished_at,released_at)
 SELECT $1,work_id,upload_id,$2,receipt_id,sha256,byte_length,state,$3,finished_at,released_at FROM app.attachment_scan_attempts WHERE id=$4`, changedScan, n+2, string(raw), originalScan); err != nil {
			t.Fatal(err)
		}
		if _, err = f.owner.Exec(f.ctx, "UPDATE app.attachment_scan_heads SET scan_id=$2 WHERE receipt_id=$1", receipt, changedScan); err != nil {
			t.Fatal(err)
		}
		if _, err = store.IssueDownload(f.ctx, f.session, receipt, operation, revision, token, time.Minute); !errors.Is(err, attachments.ErrIntegrity) {
			t.Fatal("missing or altered scan proof accepted", n, err)
		}
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.attachment_scan_heads SET scan_id=$2 WHERE receipt_id=$1", receipt, originalScan); err != nil {
		t.Fatal(err)
	}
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
