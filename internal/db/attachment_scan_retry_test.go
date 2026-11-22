package db_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/google/uuid"
)

type retryObjects struct {
	attachments.ObjectStore
	fail  bool
	reads []attachments.ObjectRef
}

func (o *retryObjects) Read(_ context.Context, ref attachments.ObjectRef) (io.ReadCloser, error) {
	o.reads = append(o.reads, ref)
	if o.fail {
		return nil, attachments.ErrUnavailable
	}
	return io.NopCloser(strings.NewReader("The deed is recorded.\n")), nil
}

type retryScanner struct{ fail bool }

func (s *retryScanner) Scan(_ context.Context, object attachments.FrozenObject, body io.ReadCloser) (attachments.ScanEvidence, error) {
	defer body.Close()
	if s.fail {
		return attachments.ScanEvidence{}, attachments.ErrUnavailable
	}
	bytes, err := io.ReadAll(body)
	digest := sha256.Sum256(bytes)
	if err != nil || hex.EncodeToString(digest[:]) != object.SHA256 || int64(len(bytes)) != object.Bytes {
		return attachments.ScanEvidence{}, attachments.ErrIntegrity
	}
	now := time.Now().UTC()
	return attachments.ScanEvidence{SHA256: object.SHA256, Bytes: object.Bytes, Malware: "clean", Coverage: "complete", Format: "text/plain", EngineVersion: "protocol-only", SignatureVersion: "local", SignatureUpdatedAt: now.Add(-time.Hour), ParserPolicyVersion: "text-prose-v3", FinishedAt: now, Reason: "runtime_configuration_unverified"}, nil
}

func TestDisposableAttachmentScanRecovery(t *testing.T) {
	for _, failure := range []string{"object", "scanner", "exhausted", "read_crash", "deferred_expiry", "read_limit", "unclaimed_limit"} {
		t.Run(failure, func(t *testing.T) {
			f := exportFixture(t)
			course := db.NewCourseworkStore(f.pool, f.accounts, f.store)
			store := db.NewAttachmentStore(f.pool, course)
			material, err := course.CreateMaterial(f.ctx, f.session, f.request.BatchID, uuid.NewString(), coursework.MaterialInput{Title: "Scan recovery"})
			if err != nil {
				t.Fatal(err)
			}
			upload, receipt, work := uuid.NewString(), uuid.NewString(), uuid.NewString()
			content := "The deed is recorded.\n"
			digest := sha256.Sum256([]byte(content))
			key := "frozen/" + upload + "/" + receipt
			if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_uploads(id,owner_id,session_id,batch_id,material_id,purpose,filename,expected_bytes,state,expires_at) VALUES($1,$2,$3,$4,$5,'material','notes.txt',$6,'quarantined',clock_timestamp()+interval '1 hour')`, upload, f.session.Account.ID, f.session.ID, f.request.BatchID, material.MaterialID, len(content)); err != nil {
				t.Fatal(err)
			}
			if _, err = f.owner.Exec(f.ctx, `INSERT INTO app.attachment_receipts(id,upload_id,owner_id,batch_id,material_id,purpose,object_key,object_version,object_etag,sha256,byte_length) VALUES($1,$2,$3,$4,$5,'material',$6,'version-1','etag-1',$7,$8)`, receipt, upload, f.session.Account.ID, f.request.BatchID, material.MaterialID, key, digest[:], len(content)); err != nil {
				t.Fatal(err)
			}
			budget := 20000
			if failure == "exhausted" {
				budget = 200
			}
			if failure == "deferred_expiry" {
				budget = 400
			}
			if _, err = f.pool.Exec(f.ctx, `INSERT INTO app.attachment_work(id,upload_id,kind,phase,expected_revision,budget_ms) VALUES($1,$2,'attachment_scan','scan',1,$3)`, work, upload, budget); err != nil {
				t.Fatal(err)
			}
			var message int64
			if err = f.pool.QueryRow(f.ctx, "SELECT app.enqueue_attachment_work($1)", work).Scan(&message); err != nil {
				t.Fatal(err)
			}
			if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=1,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message); err != nil {
				t.Fatal(err)
			}
			objects := &retryObjects{fail: failure == "object"}
			scanner := &retryScanner{fail: failure != "object"}
			dir := t.TempDir()
			if err = os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			service, err := attachments.NewService(store, objects, scanner, attachments.Options{TempDir: dir, UploadTTL: time.Hour, WorkTimeout: 20 * time.Second, MaxConcurrentJobs: 1, MaxReservedBytesPerAccount: 1 << 30, MaxReservedBytesPerBatch: 1 << 30, ScanPolicy: attachments.ScanPolicy{ConfigVersion: "desired", ParserPolicyVersion: "text-prose-v3", MaxSignatureAge: 48 * time.Hour, Formats: []string{"text/plain"}}})
			if err != nil {
				t.Fatal(err)
			}
			msg := jobs.Message{ID: message, ReadCount: 1, Kind: "attachment_scan", OperationKey: work}
			ctx, cancel := context.WithTimeout(f.ctx, 20*time.Second)
			defer cancel()
			if failure == "unclaimed_limit" {
				if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=5,vt=clock_timestamp() WHERE msg_id=$1", message); err != nil {
					t.Fatal(err)
				}
				if err = f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.read('lawyerbano_jobs',30,1000) WHERE msg_id=$1", message).Scan(&msg.ReadCount); err != nil || msg.ReadCount != 6 {
					t.Fatal("unclaimed read limit boundary", msg.ReadCount, err)
				}
				if err = service.HandleWork(f.ctx, msg); err != nil {
					t.Fatal("unclaimed scan not durably exhausted", err)
				}
				status, err := store.Upload(f.ctx, f.session, upload)
				if err != nil || status.State != attachments.ScanError || status.Reason != "scan_retry_exhausted" || status.Receipt == nil || status.Receipt.ID != receipt || len(objects.reads) != 0 {
					t.Fatal("unclaimed exhaustion performed I/O or lost receipt", status, len(objects.reads), err)
				}
				var untouched, safe bool
				if err = f.pool.QueryRow(f.ctx, "SELECT first_started_at IS NULL AND deadline_at IS NULL AND lease_generation=0 AND read_count=0 AND lease_until IS NULL FROM app.attachment_work WHERE id=$1", work).Scan(&untouched); err != nil || !untouched {
					t.Fatal("unclaimed exhaustion created a processing lease", untouched, err)
				}
				if err = f.pool.QueryRow(f.ctx, "SELECT app.attachment_delivery_completed($1,6,'attachment_scan',$2)", message, work).Scan(&safe); err != nil || !safe {
					t.Fatal("unclaimed exhaustion acknowledgment", safe, err)
				}
				return
			}
			old, err := store.ClaimWork(ctx, msg)
			if err != nil {
				t.Fatal(err)
			}
			err = service.HandleWork(f.ctx, msg)
			if failure == "exhausted" {
				if err != nil {
					t.Fatal("exhausted failure not durably held", err)
				}
			} else if !errors.Is(err, attachments.ErrScanRetry) {
				t.Fatal("technical failure did not schedule durable retry", err)
			}
			var retryAt *time.Time
			var deadline time.Time
			var completed bool
			if err = f.owner.QueryRow(f.ctx, `SELECT a.retry_at,w.deadline_at,w.completed_at IS NOT NULL FROM app.attachment_scan_attempts a JOIN app.attachment_work w ON w.id=a.work_id WHERE a.work_id=$1 AND a.lease_generation=1`, work).Scan(&retryAt, &deadline, &completed); err != nil {
				t.Fatal(err)
			}
			if completed != (failure == "exhausted") || (retryAt == nil) != (failure == "exhausted") {
				t.Fatal("retry bound or completion", retryAt, completed)
			}
			status, err := store.Upload(f.ctx, f.session, upload)
			if err != nil || status.State != attachments.ScanError || status.Receipt == nil || status.Receipt.ID != receipt {
				t.Fatal("failure lost original receipt", status, err)
			}
			if failure == "exhausted" {
				return
			}
			if failure == "deferred_expiry" || failure == "read_limit" {
				wait := time.Until(deadline)
				if failure == "read_limit" {
					wait = 0
				}
				if wait > 3*time.Second {
					t.Fatal("unexpected original deadline", wait)
				}
				if wait > 0 {
					time.Sleep(wait + 10*time.Millisecond)
				}
				if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=2,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message); err != nil {
					t.Fatal(err)
				}
				msg.ReadCount = 2
				if failure == "read_limit" {
					if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=4,vt=clock_timestamp() WHERE msg_id=$1", message); err != nil {
						t.Fatal(err)
					}
					var read int
					if err = f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.read('lawyerbano_jobs',0,1000) WHERE msg_id=$1", message).Scan(&read); err != nil || read != 5 {
						t.Fatal("fifth read crash boundary", read, err)
					}
					if err = f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.read('lawyerbano_jobs',30,1000) WHERE msg_id=$1", message).Scan(&msg.ReadCount); err != nil || msg.ReadCount != 6 {
						t.Fatal("sixth read recovery boundary", msg.ReadCount, err)
					}
				}
				var oldLease time.Time
				var oldGeneration int64
				if err = f.pool.QueryRow(f.ctx, "SELECT lease_until,lease_generation FROM app.attachment_work WHERE id=$1", work).Scan(&oldLease, &oldGeneration); err != nil {
					t.Fatal(err)
				}
				if err = service.HandleWork(f.ctx, msg); err != nil {
					t.Fatal("elapsed retry did not finalize held", err)
				}
				if err = service.HandleWork(f.ctx, msg); err != nil {
					t.Fatal("terminal replay", err)
				}
				status, err = store.Upload(f.ctx, f.session, upload)
				if err != nil || status.State != attachments.ScanError || status.Reason != "scan_retry_exhausted" || status.Receipt.ID != receipt || len(objects.reads) != 1 {
					t.Fatal("exhaustion performed provider read or lost held receipt", status, len(objects.reads), err)
				}
				var safe bool
				var preserved time.Time
				if err = f.pool.QueryRow(f.ctx, "SELECT app.attachment_delivery_completed($1,$3,'attachment_scan',$2)", message, work, msg.ReadCount).Scan(&safe); err != nil || !safe {
					t.Fatal("exhaustion not safely acknowledged", safe, err)
				}
				if err = f.pool.QueryRow(f.ctx, "SELECT app.attachment_delivery_completed($1,1,'attachment_scan',$2)", message, work).Scan(&safe); err != nil || safe {
					t.Fatal("old delivery acknowledged exhaustion", safe, err)
				}
				if err = store.CommitScan(ctx, old, attachments.ScanEvidence{}, attachments.ScanPolicy{}); !errors.Is(err, attachments.ErrLeaseLost) {
					t.Fatal("expired scan committed", err)
				}
				if err = f.pool.QueryRow(f.ctx, "SELECT deadline_at FROM app.attachment_work WHERE id=$1", work).Scan(&preserved); err != nil || !deadline.Equal(preserved) {
					t.Fatal("exhaustion reset deadline", preserved, err)
				}
				terminal, err := store.ClaimWork(ctx, msg)
				if err != nil {
					t.Fatal("terminal outcome read", err)
				}
				var completedAt time.Time
				if err = f.pool.QueryRow(f.ctx, "SELECT completed_at FROM app.attachment_work WHERE id=$1", work).Scan(&completedAt); err != nil {
					t.Fatal(err)
				}
				if failure == "deferred_expiry" {
					assertTerminalWaitExpiry(t, f, store, terminal)
				}
				msg.ReadCount++
				if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=$2,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message, msg.ReadCount); err != nil {
					t.Fatal(err)
				}
				if err = store.FinishWork(ctx, terminal); !errors.Is(err, attachments.ErrLeaseLost) {
					t.Fatal("stale terminal acknowledgment", err)
				}
				if err = service.HandleWork(f.ctx, msg); err != nil {
					t.Fatal("terminal redelivery reconciliation", err)
				}
				var unchanged bool
				if err = f.pool.QueryRow(f.ctx, "SELECT lease_until=$2 AND lease_generation=$3 AND completed_at=$4 AND deadline_at=$5 AND read_count=1 FROM app.attachment_work WHERE id=$1", work, oldLease, oldGeneration, completedAt, deadline).Scan(&unchanged); err != nil || !unchanged || len(objects.reads) != 1 {
					t.Fatal("terminal replay renewed processing or read bytes", unchanged, len(objects.reads), err)
				}
				if err = f.pool.QueryRow(f.ctx, "SELECT app.attachment_delivery_completed($1,$3,'attachment_scan',$2)", message, work, msg.ReadCount).Scan(&safe); err != nil || !safe {
					t.Fatal("reconciled terminal outcome not current", safe, err)
				}
				return
			}
			var acknowledged bool
			if err = f.pool.QueryRow(f.ctx, "SELECT app.attachment_delivery_completed($1,1,'attachment_scan',$2)", message, work).Scan(&acknowledged); err != nil || acknowledged {
				t.Fatal("pending retry acknowledged", acknowledged, err)
			}
			if _, err = store.ClaimWork(ctx, msg); !errors.Is(err, attachments.ErrLeaseLost) {
				t.Fatal("same delivery repeated scan", err)
			}
			var visibleAt time.Time
			if err = f.owner.QueryRow(f.ctx, "SELECT vt FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", message).Scan(&visibleAt); err != nil || !visibleAt.Equal(*retryAt) {
				t.Fatal("queue lost durable retry time", visibleAt, retryAt, err)
			}
			tx, err := f.owner.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=2,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message); err != nil {
				t.Fatal(err)
			}
			var early int
			if err = tx.QueryRow(f.ctx, "SELECT count(*) FROM app.claim_attachment_delivery($1,2,'attachment_scan',$2)", message, work).Scan(&early); err != nil || early != 0 {
				t.Fatal("backoff bypassed", early, err)
			}
			if err = tx.Rollback(f.ctx); err != nil {
				t.Fatal(err)
			}
			wait := time.Until(*retryAt)
			if wait > 2*time.Second {
				t.Fatal("unexpected retry delay", wait)
			}
			if wait > 0 {
				time.Sleep(wait + 10*time.Millisecond)
			}
			delivery := 2
			if failure == "read_crash" {
				// The queue read commits, then its process dies before ClaimWork.
				var read int
				if err = f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.read('lawyerbano_jobs',0,1000) WHERE msg_id=$1", message).Scan(&read); err != nil || read != 2 {
					t.Fatal("queue crash boundary not reached", read, err)
				}
				if err = f.owner.QueryRow(f.ctx, "SELECT read_ct FROM pgmq.read('lawyerbano_jobs',30,1000) WHERE msg_id=$1", message).Scan(&read); err != nil || read != 3 {
					t.Fatal("queue redelivery not reached", read, err)
				}
				delivery = read
			} else {
				if _, err = f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=$2,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", message, delivery); err != nil {
					t.Fatal(err)
				}
			}
			if err = store.CommitScan(ctx, old, attachments.ScanEvidence{}, attachments.ScanPolicy{}); !errors.Is(err, attachments.ErrLeaseLost) {
				t.Fatal("stale lease committed", err)
			}
			objects.fail = false
			scanner.fail = false
			msg.ReadCount = delivery
			if err = service.HandleWork(f.ctx, msg); err != nil {
				t.Fatal("restored inspection", err)
			}
			if err = service.HandleWork(f.ctx, msg); err != nil {
				t.Fatal("completed held inspection replay", err)
			}
			status, err = store.Upload(f.ctx, f.session, upload)
			if err != nil || status.State != attachments.InspectionRequired || status.Receipt.ID != receipt || status.Receipt.Object.Key != key {
				t.Fatal("retry changed receipt or released unproved config", status, err)
			}
			if len(objects.reads) != 2 || objects.reads[0] != objects.reads[1] {
				t.Fatal("retry read a different frozen object", objects.reads)
			}
			var attempts int
			var sameDeadline bool
			if err = f.owner.QueryRow(f.ctx, `SELECT count(*),bool_and(a.receipt_id=$2 AND a.sha256=$3 AND a.byte_length=$4 AND a.released_at IS NULL),bool_and(w.deadline_at=$5) FROM app.attachment_scan_attempts a JOIN app.attachment_work w ON w.id=a.work_id WHERE a.work_id=$1`, work, receipt, digest[:], len(content), deadline).Scan(&attempts, &completed, &sameDeadline); err != nil || attempts != 2 || !completed || !sameDeadline {
				t.Fatal("attempt provenance/deadline", attempts, completed, sameDeadline, err)
			}
			if err = f.pool.QueryRow(f.ctx, "SELECT app.attachment_delivery_completed($1,1,'attachment_scan',$2)", message, work).Scan(&acknowledged); err != nil || acknowledged {
				t.Fatal("stale delivery acknowledged", acknowledged, err)
			}
			if err = f.pool.QueryRow(f.ctx, "SELECT app.attachment_delivery_completed($1,$3,'attachment_scan',$2)", message, work, delivery).Scan(&acknowledged); err != nil || !acknowledged {
				t.Fatal("stable held result not completed", acknowledged, err)
			}
			var generation int64
			if err = f.pool.QueryRow(f.ctx, "SELECT lease_generation FROM app.attachment_work WHERE id=$1", work).Scan(&generation); err != nil || generation != 2 {
				t.Fatal("lease generation followed skipped queue reads", generation, err)
			}
		})
	}
}

func assertTerminalWaitExpiry(t *testing.T, f financeFixture, store *db.AttachmentStore, terminal attachments.Work) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 4*time.Second)
	defer cancel()
	if _, err := f.owner.Exec(ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()+interval '1 second' WHERE msg_id=$1", terminal.Message.ID); err != nil {
		t.Fatal(err)
	}
	guard, err := f.owner.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer guard.Rollback(context.Background())
	var original string
	if err = guard.QueryRow(ctx, "SELECT to_jsonb(w)::text FROM app.attachment_work w WHERE id=$1 FOR UPDATE", terminal.Message.OperationKey).Scan(&original); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- store.FinishWork(ctx, terminal) }()
	waiting := false
	for until := time.Now().Add(750 * time.Millisecond); time.Now().Before(until); {
		select {
		case err := <-done:
			t.Fatal("completion returned before blocked target", err)
		default:
		}
		var count int
		if err = guard.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND pg_backend_pid()=ANY(pg_blocking_pids(pid))").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			waiting = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !waiting {
		t.Fatal("completion guard did not reach work-row wait")
	}
	var current bool
	if err = guard.QueryRow(ctx, "SELECT vt>clock_timestamp() FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", terminal.Message.ID).Scan(&current); err != nil || !current {
		t.Fatal("visibility expired before target wait observed", current, err)
	}
	expired := false
	for until := time.Now().Add(1500 * time.Millisecond); time.Now().Before(until); {
		if err = guard.QueryRow(ctx, "SELECT vt<=clock_timestamp() FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", terminal.Message.ID).Scan(&expired); err != nil {
			t.Fatal(err)
		}
		if expired {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !expired {
		t.Fatal("queue visibility did not expire within test bound")
	}
	if err = guard.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if !errors.Is(err, attachments.ErrLeaseLost) {
			t.Fatal("terminal completion crossed expired visibility after work wait", err)
		}
	case <-ctx.Done():
		t.Fatal("completion did not return inside original transaction budget", ctx.Err())
	}
	var after string
	if err = f.owner.QueryRow(ctx, "SELECT to_jsonb(w)::text FROM app.attachment_work w WHERE id=$1", terminal.Message.OperationKey).Scan(&after); err != nil || after != original {
		t.Fatal("visibility refusal changed original terminal work", err)
	}
}
