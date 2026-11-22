package db

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func eventScheduleFixture(t *testing.T) (scheduleFixture, string, time.Time) {
	return eventScheduleFixtureAfter(t, nil)
}

func eventScheduleFixtureAfter(t *testing.T, after func(scheduleFixture, string), initial ...func(scheduleFixture, *scheduling.Change)) (scheduleFixture, string, time.Time) {
	t.Helper()
	f := newScheduleFixture(t)
	f.store.payments = NewPaymentStore(f.store.pool, f.store.accounts, &liveTestJournal{records: map[string]string{}}, PaymentOptions{MerchantContext: "local"})
	f.assign(t, f.instructor, scheduleNow(t, f.liveTestFixture).Add(-2*time.Hour), f.start.Add(24*time.Hour))
	c := f.change(f.start)
	for _, prepare := range initial {
		prepare(f, &c)
	}
	scheduleConfirm(t, f, c)
	if after != nil {
		after(f, c.OperationID)
	}
	start := scheduleNow(t, f.liveTestFixture).Truncate(time.Minute).Add(-30 * time.Minute)
	oldStart, oldEnd := f.start.Format(time.RFC3339Nano), f.start.Add(time.Hour).Format(time.RFC3339Nano)
	newStart, newEnd := start.Format(time.RFC3339Nano), start.Add(time.Hour).Format(time.RFC3339Nano)
	shift := func(raw []byte) []byte {
		return bytes.ReplaceAll(bytes.ReplaceAll(raw, []byte(oldEnd), []byte(newEnd)), []byte(oldStart), []byte(newStart))
	}
	// Owner-only synthetic history keeps every frozen association and independent receipt exact.
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	tables := []string{"live_operations", "schedule_requests", "class_revisions", "schedule_dispatches", "schedule_results", "schedule_reservations", "schedule_result_heads", "classes"}
	for _, table := range tables {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" DISABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := tx.Query(f.ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE resource_kind='class' AND resource_id=$1 ORDER BY id", c.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	operations := []liveOperation{}
	for rows.Next() {
		op, e := scanLive(rows)
		if e != nil {
			t.Fatal(e)
		}
		operations = append(operations, op)
	}
	rows.Close()
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	for _, op := range operations {
		var intent liveIntent
		if json.Unmarshal(op.Intent, &intent) != nil {
			t.Fatal("synthetic intent")
		}
		intent.Request = shift(intent.Request)
		oldID := op.ID
		if op.Kind == "schedule_result" {
			var result scheduleResult
			if err = json.Unmarshal(intent.Request, &result); err != nil {
				t.Fatal(err)
			}
			op.ID = scheduleKey("result", result.RequestID, result)
			intent.OperationID = op.ID
		}
		op.Hash = hashBytes(append([]byte(op.Kind+"|"+op.ActorID+"|"+op.ResourceKind+"|"+op.ResourceID+"|"), intent.Request...))
		intent.RequestHash = hex.EncodeToString(op.Hash)
		op.Intent, op.Result = scheduleJSON(intent), shift(op.Result)
		if oldID == op.ID {
			if _, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET request_hash=$2,intent_body=$3,result_body=$4 WHERE id=$1", op.ID, op.Hash, op.Intent, op.Result); err != nil {
				t.Fatal(err)
			}
		} else {
			if _, err = tx.Exec(f.ctx, "INSERT INTO app.live_operations(id,kind,actor_id,resource_kind,resource_id,epoch,request_hash,intent_body,result_body,state,confirmed_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'confirmed',clock_timestamp())", op.ID, op.Kind, op.ActorID, op.ResourceKind, op.ResourceID, op.Epoch, op.Hash, op.Intent, op.Result); err != nil {
				t.Fatal(err)
			}
			for _, statement := range []struct {
				sql  string
				args []any
			}{
				{"UPDATE app.classes SET result_id=NULL WHERE result_id=$1", []any{oldID}},
				{"UPDATE app.schedule_results SET operation_id=$1 WHERE operation_id=$2", []any{op.ID, oldID}},
				{"UPDATE app.schedule_result_heads SET operation_id=$1 WHERE operation_id=$2", []any{op.ID, oldID}},
				{"UPDATE app.classes SET result_id=$1 WHERE id=$2 AND request_id=$2", []any{op.ID, c.OperationID}},
				{"DELETE FROM app.live_operations WHERE id=$1", []any{oldID}},
			} {
				if _, err = tx.Exec(f.ctx, statement.sql, statement.args...); err != nil {
					t.Fatal(err)
				}
			}
			delete(f.journal.records, oldID+"intent")
			delete(f.journal.records, oldID+"applied")
		}
		f.journal.records[op.ID+"intent"], f.journal.records[op.ID+"applied"] = string(op.Intent), string(liveReceipt(op))
	}
	for _, table := range []string{"schedule_requests", "class_revisions", "schedule_dispatches", "schedule_results"} {
		if _, err = tx.Exec(f.ctx, "UPDATE app."+table+" SET body=convert_to(replace(replace(convert_from(body,'UTF8'),$1,$2),$3,$4),'UTF8')", oldEnd, newEnd, oldStart, newStart); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.schedule_reservations SET starts_at=starts_at+($2::timestamptz-$3::timestamptz),ends_at=ends_at+($2::timestamptz-$3::timestamptz) WHERE request_id=$1", c.OperationID, start, f.start); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" ENABLE TRIGGER USER"); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("synthetic history", err)
	}
	return f, c.OperationID, start
}

func eventObject(start time.Time) map[string]any {
	return map[string]any{"id": "123456789", "uuid": "synthetic-occurrence", "host_id": "owner-main", "type": 2, "start_time": start.Format(time.RFC3339Nano)}
}

func eventActivity(t *testing.T, f scheduleFixture, id string) (live.ClassActivity, map[string]liveParticipantFact, error) {
	t.Helper()
	p, err := f.store.proof(f.ctx, "", "")
	if err != nil {
		return live.ClassActivity{}, nil, err
	}
	type result struct {
		activity live.ClassActivity
		facts    map[string]liveParticipantFact
	}
	v, err := withTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (result, error) {
		if err := f.store.checkProof(ctx, tx, p); err != nil {
			return result{}, err
		}
		a, err := f.store.scheduleClass(ctx, tx, id, false)
		if err != nil {
			return result{}, err
		}
		out, facts, err := f.store.liveActivityAt(ctx, tx, a)
		return result{out, facts}, err
	})
	return v.activity, v.facts, err
}

func TestDisposableLiveEventApplication(t *testing.T) {
	f, class, start := eventScheduleFixture(t)
	inbox := eventInbox(t, f.liveTestFixture)
	service := NewLiveEventService(f.store, inbox)
	id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
	for range 2 {
		if err := service.Process(f.ctx, id); err != nil {
			t.Fatal("signed application", err)
		}
	}
	activity, _, err := eventActivity(t, f, class)
	if err != nil || activity.TeachingState != "not_started" {
		t.Fatalf("activity: %+v %v", activity, err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='webhook_apply' AND resource_id=$1", id).Scan(&count); err != nil || count != 1 {
		t.Fatal("duplicate apply", count, err)
	}
	for _, stage := range []string{"intent", "applied"} {
		object := eventObject(start)
		object["participant"] = map[string]any{"participant_uuid": stage, "user_id": "opaque-connection", "user_name": "never-in-journal", "email": "private@example.test"}
		next, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.participant_joined", start.Add(time.Minute), object)
		f.journal.fail = stage
		for range 2 {
			if err = service.Process(f.ctx, next); !errors.Is(err, checkout.ErrPending) {
				t.Fatal("pending event", stage, err)
			}
		}
		if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='webhook_apply' AND resource_id=$1", next).Scan(&count); err != nil || count != 1 {
			t.Fatal("unresolved event forked", stage, count, err)
		}
		f.journal.fail = ""
		if err = service.Process(f.ctx, next); err != nil {
			t.Fatal("event recovery", stage, err)
		}
	}
	activity, facts, err := eventActivity(t, f, class)
	if err != nil || len(activity.Participants) != 2 || len(facts) != 2 {
		t.Fatal("unresolved participants", activity, err)
	}
	for _, p := range activity.Participants {
		if p.AccountID != nil || p.BindingStatus != "pending_review" || !p.Connected {
			t.Fatal("invented identity", p)
		}
	}
	for _, body := range f.journal.records {
		if bytes.Contains([]byte(body), []byte("never-in-journal")) || bytes.Contains([]byte(body), []byte("private@example.test")) {
			t.Fatal("private payload escaped")
		}
	}
}

func TestDisposableLiveEventBinding(t *testing.T) {
	f, _, start := eventScheduleFixture(t)
	inbox := eventInbox(t, f.liveTestFixture)
	service := NewLiveEventService(f.store, inbox)
	for _, tc := range []struct {
		name string
		edit func(map[string]any)
		kind string
	}{
		{"foreign owner", func(v map[string]any) { v["host_id"] = "foreign-owner" }, "meeting.started"},
		{"foreign meeting", func(v map[string]any) { v["id"] = "999999999" }, "meeting.started"},
		{"outside interval", func(v map[string]any) { v["start_time"] = start.Add(-time.Hour).Format(time.RFC3339Nano) }, "meeting.started"},
		{"unknown participant occurrence", func(v map[string]any) {
			delete(v, "start_time")
			v["participant"] = map[string]any{"user_id": "opaque"}
		}, "meeting.participant_joined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			object := eventObject(start)
			tc.edit(object)
			id, _, _ := eventIngest(t, f.liveTestFixture, inbox, tc.kind, start.Add(time.Minute), object)
			if err := service.Process(f.ctx, id); !errors.Is(err, live.ErrRecovery) {
				t.Fatal("unsafe binding", err)
			}
		})
	}
}

func TestDisposableLiveEventHistoryAndDelayedLifecycle(t *testing.T) {
	f, class, start := eventScheduleFixture(t)
	inbox := eventInbox(t, f.liveTestFixture)
	service := NewLiveEventService(f.store, inbox)
	id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
	f.journal.mu.Lock()
	saved := f.journal.records[class+"applied"]
	delete(f.journal.records, class+"applied")
	f.journal.mu.Unlock()
	if err := service.Process(f.ctx, id); !errors.Is(err, live.ErrRecovery) {
		t.Fatal("missing original evidence", err)
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='webhook_apply'").Scan(&count); err != nil || count != 0 {
		t.Fatal("unproved application", count, err)
	}
	f.journal.mu.Lock()
	f.journal.records[class+"applied"] = saved
	f.journal.mu.Unlock()
	if err := service.Process(f.ctx, id); err != nil {
		t.Fatal("healthy application", err)
	}
	change := scheduling.Change{OperationID: uuid.NewString(), ClassID: class, Kind: "reconcile", ExpectedRevision: 1, Reason: "Confirm same provider schedule"}
	if _, err := f.store.ScheduleChange(f.ctx, f.session, change); err != nil {
		t.Fatal("new local revision", err)
	}
	w, err := f.store.LoadScheduleWork(f.ctx, change.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, change.OperationID, scheduleMeeting(t, f, w)); err != nil {
		t.Fatal(err)
	}
	end := eventObject(start)
	at := start.Add(20 * time.Minute)
	end["end_time"] = at.Format(time.RFC3339Nano)
	ended, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.ended", at, end)
	if _, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET absolute_expires_at=clock_timestamp()-interval '1 second' WHERE id=$1", f.session.ID); err != nil {
		t.Fatal(err)
	}
	if err = service.Process(f.ctx, ended); err != nil {
		t.Fatal("delayed evidence without browser lifetime", err)
	}
	var revision uint64
	if err = f.owner.QueryRow(f.ctx, "SELECT (convert_from(result_body,'UTF8')::jsonb->'data'->>'ClassRevision')::bigint FROM app.live_operations WHERE id=$1", liveEventKey(ended)).Scan(&revision); err != nil || revision != 1 {
		t.Fatal("late event relabeled", revision, err)
	}
	activity, _, err := eventActivity(t, f, class)
	if err != nil || activity.ClassRevision != 2 || activity.TeachingState != "ended" {
		t.Fatal("historical end projection", activity, err)
	}
	contradiction := eventObject(start.Add(time.Minute))
	bad, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start.Add(time.Minute), contradiction)
	if err = service.Process(f.ctx, bad); !errors.Is(err, live.ErrRecovery) {
		t.Fatal("occurrence start changed", err)
	}
}

func TestDisposableLiveEventOutOfOrder(t *testing.T) {
	f, class, start := eventScheduleFixture(t)
	inbox := eventInbox(t, f.liveTestFixture)
	service := NewLiveEventService(f.store, inbox)
	object := eventObject(start)
	at := start.Add(10 * time.Minute)
	object["end_time"] = at.Format(time.RFC3339Nano)
	ended, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.ended", at, object)
	if err := service.Process(f.ctx, ended); err != nil {
		t.Fatal("end before start delivery", err)
	}
	started, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
	if err := service.Process(f.ctx, started); err != nil {
		t.Fatal("delayed start", err)
	}
	activity, _, err := eventActivity(t, f, class)
	if err != nil || activity.TeachingState != "ended" {
		t.Fatal("reordered lifecycle", activity, err)
	}
}

func TestDisposableLiveEventAmbiguousRevision(t *testing.T) {
	f, class, start := eventScheduleFixture(t)
	change := scheduling.Change{OperationID: uuid.NewString(), ClassID: class, Kind: "reconcile", ExpectedRevision: 1, Reason: "Create second confirmed matching revision"}
	if _, err := f.store.ScheduleChange(f.ctx, f.session, change); err != nil {
		t.Fatal(err)
	}
	w, err := f.store.LoadScheduleWork(f.ctx, change.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, change.OperationID, scheduleMeeting(t, f, w)); err != nil {
		t.Fatal(err)
	}
	inbox := eventInbox(t, f.liveTestFixture)
	id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
	if err = NewLiveEventService(f.store, inbox).Process(f.ctx, id); !errors.Is(err, live.ErrRecovery) {
		t.Fatal("ambiguous historical revision", err)
	}
	var count int
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='webhook_apply'").Scan(&count); err != nil || count != 0 {
		t.Fatal("ambiguity guessed current revision", count, err)
	}
}

func TestDisposableLiveEventProofChanges(t *testing.T) {
	for _, stage := range []string{"intent evidence loss", "guard stamp"} {
		t.Run(stage, func(t *testing.T) {
			f, class, start := eventScheduleFixture(t)
			inbox := eventInbox(t, f.liveTestFixture)
			service := NewLiveEventService(f.store, inbox)
			id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
			saved := f.journal.records[class+"applied"]
			if stage == "intent evidence loss" {
				f.journal.record = func(e recovery.Evidence) {
					if e.Kind == "webhook_apply" && e.Stage == "intent" {
						f.journal.mu.Lock()
						delete(f.journal.records, class+"applied")
						f.journal.mu.Unlock()
					}
				}
			} else {
				f.journal.verify = func() {
					if _, err := f.owner.Exec(f.ctx, "UPDATE app.live_guard SET revision=revision+1 WHERE singleton"); err != nil {
						t.Error(err)
					}
				}
			}
			if err := service.Process(f.ctx, id); !errors.Is(err, live.ErrRecovery) {
				t.Fatal("changed proof advanced application", err)
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='webhook_apply' AND state<>'prepared'").Scan(&count); err != nil || count != 0 {
				t.Fatal("unproved result", count, err)
			}
			f.journal.record = nil
			f.journal.verify = nil
			f.journal.mu.Lock()
			f.journal.records[class+"applied"] = saved
			f.journal.mu.Unlock()
			if err := service.Process(f.ctx, id); err != nil {
				t.Fatal("healthy exact recovery", err)
			}
		})
	}
}

func eventInbox(t *testing.T, f liveTestFixture) *LiveInbox {
	t.Helper()
	cipher, err := identity.NewTokenCipher(bytes.Repeat([]byte{17}, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.owner.Exec(context.Background(), "TRUNCATE app.live_webhook_receipts CASCADE"); err != nil {
			t.Error(err)
		}
	})
	return NewLiveInbox(f.store.pool, cipher, f.store.options.ProviderAccountID)
}

func eventIngest(t *testing.T, f liveTestFixture, inbox *LiveInbox, kind string, at time.Time, object map[string]any) (string, []byte, live.VerifiedWebhook) {
	t.Helper()
	payload := map[string]any{"account_id": inbox.accountID, "object": object}
	if kind == "endpoint.url_validation" {
		payload = map[string]any{"plainToken": "synthetic-private-challenge"}
	}
	raw, err := json.Marshal(map[string]any{"event": kind, "event_ts": at.UnixMilli(), "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := live.NewWebhookVerifier("synthetic-event-secret", inbox.accountID)
	if err != nil {
		t.Fatal(err)
	}
	now := scheduleNow(t, f)
	header := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte("synthetic-event-secret"))
	mac.Write(append([]byte("v0:"+header+":"), raw...))
	event, err := verifier.Verify(raw, header, "v0="+hex.EncodeToString(mac.Sum(nil)), now)
	if err != nil {
		t.Fatal(err)
	}
	if err = inbox.IngestLiveWebhook(f.ctx, raw, event); err != nil {
		t.Fatal(err)
	}
	var id string
	if err = f.owner.QueryRow(f.ctx, "SELECT id FROM app.live_webhook_receipts WHERE account_id=$1 AND body_hash=$2", inbox.accountID, event.Digest[:]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id, raw, event
}

func TestLiveEventInputBoundary(t *testing.T) {
	s := NewLiveEventService(nil, nil)
	if err := s.Process(nil, uuid.NewString()); !errors.Is(err, live.ErrValidation) {
		t.Fatalf("nil context: %v", err)
	}
	if err := s.Process(context.Background(), "bad"); !errors.Is(err, live.ErrValidation) {
		t.Fatalf("invalid receipt: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Process(ctx, uuid.NewString()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	if err := s.Process(context.Background(), uuid.NewString()); !errors.Is(err, live.ErrUnavailable) {
		t.Fatalf("missing dependencies: %v", err)
	}
}

func TestDisposableLiveEventQuarantine(t *testing.T) {
	f := newLiveTestFixture(t)
	inbox := eventInbox(t, f)
	s := NewLiveEventService(f.store, inbox)
	for _, kind := range []string{"meeting.unknown", "endpoint.url_validation"} {
		id, raw, verified := eventIngest(t, f, inbox, kind, scheduleNow(t, f).Add(-time.Minute), map[string]any{"private": "retained-only-in-ciphertext"})
		for range 2 {
			if err := s.Process(f.ctx, id); err != nil {
				t.Fatalf("quarantine %s: %v", kind, err)
			}
		}
		verified.SignatureAt = verified.SignatureAt.Add(time.Second)
		if err := inbox.IngestLiveWebhook(f.ctx, raw, verified); err != nil {
			t.Fatal(err)
		}
		stored, err := inbox.LoadLiveWebhook(f.ctx, id)
		if err != nil || !bytes.Equal(stored.Raw, raw) {
			t.Fatalf("quarantine receipt lost: %v", err)
		}
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='webhook_apply'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("quarantine authorized application: %d %v", count, err)
	}
}

func TestDisposableLiveEventMalformed(t *testing.T) {
	f := newLiveTestFixture(t)
	inbox := eventInbox(t, f)
	id, _, _ := eventIngest(t, f, inbox, "meeting.started", scheduleNow(t, f).Add(-time.Minute), map[string]any{"id": "invalid", "private": "discard-this-diagnostic"})
	if err := NewLiveEventService(f.store, inbox).Process(f.ctx, id); err != live.ErrValidation {
		t.Fatalf("malformed error: %v", err)
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='webhook_apply'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("malformed application: %d %v", count, err)
	}
}

func TestDisposableLiveEventInheritedDelivery(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f, class, start := eventScheduleFixture(t)
			inbox := eventInbox(t, f.liveTestFixture)
			id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
			msg := jobs.Message{Kind: "live_webhook", OperationKey: id, ReadCount: 1}
			if err := f.owner.QueryRow(f.ctx, "SELECT message_id FROM app.live_webhook_queue WHERE receipt_id=$1", id).Scan(&msg.ID); err != nil {
				t.Fatal(err)
			}
			// Root owns live queue claim wiring. This fixture supplies its inherited lease facts.
			if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=1,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", msg.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.job_attempts(operation_key,revision,lease_until) VALUES($1,1,clock_timestamp()+interval '30 seconds')", "payment-delivery:"+strconv.FormatInt(msg.ID, 10)); err != nil {
				t.Fatal(err)
			}
			ctx := context.WithValue(f.ctx, paymentDeliveryKey{}, msg)
			f.journal.record = func(e recovery.Evidence) {
				if e.OperationID == liveEventKey(id) && e.Stage == stage {
					if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", msg.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			service := NewLiveEventService(f.store, inbox)
			if err := service.Process(ctx, id); err != live.ErrRecovery {
				t.Fatal("expired delivery advanced", err)
			}
			var state string
			if err := f.owner.QueryRow(f.ctx, "SELECT state FROM app.live_operations WHERE id=$1", liveEventKey(id)).Scan(&state); err != nil {
				t.Fatal(err)
			}
			want := "prepared"
			if stage == "applied" {
				want = "applied"
			}
			if state != want {
				t.Fatalf("expired %s delivery state: %s", stage, state)
			}
			f.journal.record = nil
			if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=2,vt=clock_timestamp()+interval '30 seconds' WHERE msg_id=$1", msg.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.job_attempts SET revision=2,lease_until=clock_timestamp()+interval '30 seconds' WHERE operation_key=$1", "payment-delivery:"+strconv.FormatInt(msg.ID, 10)); err != nil {
				t.Fatal(err)
			}
			if err := service.Process(ctx, id); err != ErrStaleAttempt {
				t.Fatal("old delivery reused replacement lease", err)
			}
			msg.ReadCount = 2
			if err := service.Process(context.WithValue(f.ctx, paymentDeliveryKey{}, msg), id); err != nil {
				t.Fatal("current delivery recovery", err)
			}
			activity, _, err := eventActivity(t, f, class)
			if err != nil || activity.TeachingState != "not_started" {
				t.Fatal("evidence recovery granted teaching", activity, err)
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='webhook_apply' AND state='confirmed'").Scan(&count); err != nil || count != 1 {
				t.Fatal("reapplied delivery", count, err)
			}
		})
	}
}

func TestDisposableLiveEventCanonicalAbortRecovery(t *testing.T) {
	for _, kind := range []string{"webhook_apply", "recording_alert"} {
		t.Run(kind, func(t *testing.T) {
			f, class, start := eventScheduleFixture(t)
			inbox := eventInbox(t, f.liveTestFixture)
			service := NewLiveEventService(f.store, inbox)
			id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
			if err := service.Process(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			resource := class
			var apply func() error
			if kind == "webhook_apply" {
				at := start.Add(20 * time.Minute)
				object := eventObject(start)
				object["end_time"] = at.Format(time.RFC3339Nano)
				id, _, _ = eventIngest(t, f.liveTestFixture, inbox, "meeting.ended", at, object)
				resource = id
				apply = func() error { return service.Process(f.ctx, id) }
			} else {
				key := uuid.NewString()
				if _, err := f.store.ChangeTeaching(f.ctx, f.session, key, class, live.TeachingRequest{ExpectedRevision: 1, Action: "start", Reason: "Detect interrupted evidence work"}); err != nil {
					t.Fatal(err)
				}
				eventBackdateTeaching(t, f, key, scheduleNow(t, f.liveTestFixture).Add(-20*time.Minute))
				apply = func() error { return f.store.CheckRecording(f.ctx, class) }
			}
			f.journal.fail = "intent"
			for range 2 {
				if err := apply(); err != checkout.ErrPending {
					t.Fatal("unresolved intent", err)
				}
			}
			var originalID string
			if err := f.owner.QueryRow(f.ctx, "SELECT id FROM app.live_operations WHERE kind=$1 AND resource_id=$2", kind, resource).Scan(&originalID); err != nil {
				t.Fatal("prepared work forked", err)
			}
			scheduleAbort(t, f, originalID)
			original, err := scanLive(f.owner.QueryRow(f.ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", originalID))
			if err != nil || original.State != "confirmed" || string(original.Result) != `{"error":"operation_aborted"}` {
				t.Fatal("canonical abort", original, err)
			}
			f.journal.mu.Lock()
			proof := f.journal.records[originalID+"applied"]
			delete(f.journal.records, originalID+"applied")
			f.journal.mu.Unlock()
			if err = apply(); err != live.ErrRecovery {
				t.Fatal("successor without predecessor proof", err)
			}
			var count int
			if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind=$1 AND resource_id=$2", kind, resource).Scan(&count); err != nil || count != 1 {
				t.Fatal("unproved predecessor forked", count, err)
			}
			f.journal.mu.Lock()
			f.journal.records[originalID+"applied"] = proof
			f.journal.mu.Unlock()
			results := make(chan error, 2)
			for range 2 {
				go func() { results <- apply() }()
			}
			outcomes := []error{<-results, <-results}
			for _, err = range outcomes {
				if err != nil && err != live.ErrRecovery && err != checkout.ErrPending {
					t.Fatal("concurrent successor", err)
				}
			}
			for range 2 {
				if err = apply(); err != nil {
					t.Fatal("confirmed-abort successor", err)
				}
			}
			var total, applied int
			if err = f.owner.QueryRow(f.ctx, "SELECT count(*),count(*) FILTER(WHERE state='confirmed' AND result_body<>convert_to('{\"error\":\"operation_aborted\"}','UTF8')) FROM app.live_operations WHERE kind=$1 AND resource_id=$2", kind, resource).Scan(&total, &applied); err != nil || total != 2 || applied != 1 {
				t.Fatal("successor multiplicity", total, applied, err)
			}
			old, err := scanLive(f.owner.QueryRow(f.ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", originalID))
			if err != nil || !bytes.Equal(old.Intent, original.Intent) || !bytes.Equal(liveReceipt(old), liveReceipt(original)) || old.State != original.State {
				t.Fatal("abort changed", err)
			}
			activity, _, err := eventActivity(t, f, class)
			if err != nil || kind == "webhook_apply" && activity.TeachingState != "ended" || kind == "recording_alert" && (len(activity.Incidents) != 1 || activity.Incidents[0].Code != "recording_missing") {
				t.Fatal("recovered evidence projection", activity, err)
			}
			if kind == "recording_alert" {
				var in liveIntent
				var first liveRecordingAlert
				if json.Unmarshal(original.Intent, &in) != nil || json.Unmarshal(in.Request, &first) != nil || !activity.Incidents[0].OccurredAt.Equal(first.Incident.OccurredAt) {
					t.Fatal("successor changed detection time")
				}
			}
			f.journal.mu.Lock()
			delete(f.journal.records, originalID+"applied")
			f.journal.mu.Unlock()
			if _, _, err = eventActivity(t, f, class); err != live.ErrRecovery {
				t.Fatal("projection without predecessor proof", err)
			}
			f.journal.mu.Lock()
			f.journal.records[originalID+"applied"] = proof
			f.journal.mu.Unlock()
		})
	}
}
