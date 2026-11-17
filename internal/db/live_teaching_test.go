package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestLiveTeachingInputBoundary(t *testing.T) {
	s := &LiveStore{}
	for _, r := range []live.TeachingRequest{{}, {ExpectedRevision: 1, Action: "join", Reason: "synthetic"}, {ExpectedRevision: 1, Action: "start", Reason: "no"}, {ExpectedRevision: 1, Action: "start", Reason: "bad\x00reason"}, {ExpectedRevision: 9007199254740992, Action: "start", Reason: "synthetic"}} {
		if _, err := s.ChangeTeaching(context.Background(), identity.Session{}, uuid.NewString(), uuid.NewString(), r); err != live.ErrValidation {
			t.Fatalf("invalid request: %v", err)
		}
	}
	if err := s.CheckRecording(nil, uuid.NewString()); err != live.ErrValidation {
		t.Fatal("nil context", err)
	}
	if err := s.CheckRecording(context.Background(), "bad"); err != live.ErrValidation {
		t.Fatal("invalid class", err)
	}
}

func TestDisposableLiveTeachingTransitions(t *testing.T) {
	f, class, start := eventScheduleFixture(t)
	inbox := eventInbox(t, f.liveTestFixture)
	service := NewLiveEventService(f.store, inbox)
	request := live.TeachingRequest{ExpectedRevision: 1, Action: "start", Reason: "Begin approved teaching"}
	if _, err := f.store.ChangeTeaching(f.ctx, f.session, uuid.NewString(), class, request); !errors.Is(err, live.ErrJoinUnavailable) {
		t.Fatal("preparation cannot teach", err)
	}
	id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
	if err := service.Process(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	f.journal.fail = "applied"
	if _, err := f.store.ChangeTeaching(f.ctx, f.session, key, class, request); !errors.Is(err, checkout.ErrPending) {
		t.Fatal("pending teaching receipt", err)
	}
	f.journal.fail = ""
	if op, err := f.store.ChangeTeaching(f.ctx, f.session, key, class, request); err != nil || op.Status != "confirmed" {
		t.Fatal("start recovery", op, err)
	}
	first, _, err := eventActivity(t, f, class)
	if err != nil || first.TeachingState != "teaching" || len(first.Boundaries) != 1 {
		t.Fatal("teaching start", first, err)
	}
	if _, err = f.store.ChangeTeaching(f.ctx, f.session, key, class, request); err != nil {
		t.Fatal("same key", err)
	}
	again, _, err := eventActivity(t, f, class)
	if err != nil || !again.Boundaries[0].OccurredAt.Equal(first.Boundaries[0].OccurredAt) {
		t.Fatal("replay shifted boundary", err)
	}
	if _, err = f.store.ChangeTeaching(f.ctx, f.session, uuid.NewString(), class, request); !errors.Is(err, live.ErrConflict) {
		t.Fatal("second start", err)
	}
	for _, action := range []string{"pause", "resume", "end"} {
		request.Action = action
		if _, err = f.store.ChangeTeaching(f.ctx, f.session, uuid.NewString(), class, request); err != nil {
			t.Fatal(action, err)
		}
	}
	again, _, err = eventActivity(t, f, class)
	if err != nil || again.TeachingState != "ended" || len(again.Boundaries) != 4 {
		t.Fatal("teaching lifecycle", again, err)
	}
	request.Action = "resume"
	if _, err = f.store.ChangeTeaching(f.ctx, f.session, uuid.NewString(), class, request); !errors.Is(err, live.ErrConflict) {
		t.Fatal("resume after end", err)
	}
}

func TestDisposableLiveTeachingAuthority(t *testing.T) {
	f, class, start := eventScheduleFixture(t)
	inbox := eventInbox(t, f.liveTestFixture)
	id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
	if err := NewLiveEventService(f.store, inbox).Process(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	request := live.TeachingRequest{ExpectedRevision: 1, Action: "start", Reason: "Current staff only"}
	for _, role := range []string{"admin", "student", "instructor", "super_admin"} {
		session := scheduleSession(t, f, role)
		if _, err := f.store.ChangeTeaching(f.ctx, session, uuid.NewString(), class, request); !errors.Is(err, identity.ErrForbidden) {
			t.Fatal("foreign teaching actor", role, err)
		}
	}
	instructor := eventSession(t, f, f.instructor)
	if _, err := f.store.ChangeTeaching(f.ctx, instructor, uuid.NewString(), class, request); err != nil {
		t.Fatal("assigned instructor", err)
	}
	end := eventObject(start)
	at := scheduleNow(t, f.liveTestFixture).Add(-time.Second).Truncate(time.Millisecond)
	end["end_time"] = at.Format(time.RFC3339Nano)
	id, _, _ = eventIngest(t, f.liveTestFixture, inbox, "meeting.ended", at, end)
	if err := NewLiveEventService(f.store, inbox).Process(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	activity, _, err := eventActivity(t, f, class)
	if err != nil || activity.TeachingState != "ended" || len(activity.Boundaries) != 1 {
		t.Fatal("provider end", activity, err)
	}
	request.Action = "pause"
	if _, err = f.store.ChangeTeaching(f.ctx, instructor, uuid.NewString(), class, request); !errors.Is(err, live.ErrJoinUnavailable) {
		t.Fatal("ended occurrence teach", err)
	}
}

func eventSession(t *testing.T, f scheduleFixture, id string) identity.Session {
	t.Helper()
	session := f.session
	session.ID, session.Account.ID = uuid.NewString(), id
	session.AccessHash = sha256.Sum256([]byte(uuid.NewString()))
	session.Key.Subject = "local|" + id
	if _, err := f.owner.Exec(f.ctx, "INSERT INTO app.identity_sessions(id,account_id,access_hash,refresh_ciphertext,csrf_token,access_expires_at,absolute_expires_at,idle_expires_at) VALUES($1,$2,$3,$4,'local',$5,$5,$5)", session.ID, id, session.AccessHash[:], []byte("synthetic"), session.AccessExpiresAt); err != nil {
		t.Fatal(err)
	}
	return session
}

func eventBackdateTeaching(t *testing.T, f scheduleFixture, id string, at time.Time) {
	t.Helper()
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	o, err := scanLive(tx.QueryRow(f.ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", id))
	if err != nil {
		t.Fatal(err)
	}
	var intent liveIntent
	var body liveTeachingChange
	if json.Unmarshal(o.Intent, &intent) != nil || json.Unmarshal(intent.Request, &body) != nil {
		t.Fatal("teaching fixture body")
	}
	body.Boundary.OccurredAt = at
	intent.Request = scheduleJSON(body)
	o.Hash = hashBytes(append([]byte(o.Kind+"|"+o.ActorID+"|"+o.ResourceKind+"|"+o.ResourceID+"|"), intent.Request...))
	intent.RequestHash = hex.EncodeToString(o.Hash)
	o.Intent = scheduleJSON(intent)
	o.Result = scheduleJSON(liveResult{Data: scheduleJSON(body)})
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.live_operations DISABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "UPDATE app.live_operations SET request_hash=$2,intent_body=$3,result_body=$4 WHERE id=$1", id, o.Hash, o.Intent, o.Result); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app.live_operations ENABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.journal.mu.Lock()
	f.journal.records[id+"intent"], f.journal.records[id+"applied"] = string(o.Intent), string(liveReceipt(o))
	f.journal.mu.Unlock()
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("historical teaching proof", err)
	}
}

func TestDisposableLiveRecordingAlerts(t *testing.T) {
	for _, code := range []string{"recording_missing", "recording_interrupted", "recording_stale", "completed_after_stop"} {
		t.Run(code, func(t *testing.T) {
			f, class, start := eventScheduleFixture(t)
			inbox := eventInbox(t, f.liveTestFixture)
			service := NewLiveEventService(f.store, inbox)
			id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
			if err := service.Process(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			key := uuid.NewString()
			if _, err := f.store.ChangeTeaching(f.ctx, f.session, key, class, live.TeachingRequest{ExpectedRevision: 1, Action: "start", Reason: "Start synthetic teaching"}); err != nil {
				t.Fatal(err)
			}
			now := scheduleNow(t, f.liveTestFixture)
			eventBackdateTeaching(t, f, key, now.Add(-20*time.Minute))
			wantCode := code
			if code == "completed_after_stop" {
				wantCode = "recording_interrupted"
				for i, kind := range []string{"recording.started", "recording.stopped", "recording.completed"} {
					object := eventObject(start)
					if kind == "recording.completed" {
						object["recording_files"] = []any{map[string]any{"id": "synthetic-file"}}
					}
					id, _, _ = eventIngest(t, f.liveTestFixture, inbox, kind, now.Add(time.Duration(i-3)*time.Minute), object)
					if err := service.Process(f.ctx, id); err != nil {
						t.Fatal(err)
					}
				}
			} else if code != "recording_missing" {
				kind, at := "recording.paused", now.Add(-time.Minute)
				if code == "recording_stale" {
					kind, at = "recording.started", now.Add(-16*time.Minute)
				}
				id, _, _ = eventIngest(t, f.liveTestFixture, inbox, kind, at, eventObject(start))
				if err := service.Process(f.ctx, id); err != nil {
					t.Fatal(err)
				}
			}
			f.journal.fail = "applied"
			for range 2 {
				if err := f.store.CheckRecording(f.ctx, class); !errors.Is(err, checkout.ErrPending) {
					t.Fatal("pending alert", err)
				}
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='recording_alert' AND resource_id=$1", class).Scan(&count); err != nil || count != 1 {
				t.Fatal("applied alert forked", count, err)
			}
			f.journal.fail = ""
			for range 2 {
				if err := f.store.CheckRecording(f.ctx, class); err != nil {
					t.Fatal("alert recovery/retry", err)
				}
			}
			activity, _, err := eventActivity(t, f, class)
			if err != nil || len(activity.Incidents) != 1 || activity.Incidents[0].Code != wantCode || activity.Incidents[0].Status != "open" {
				t.Fatal("open incident", activity, err)
			}
			original := activity.Incidents[0]
			at := scheduleNow(t, f.liveTestFixture)
			id, _, _ = eventIngest(t, f.liveTestFixture, inbox, "recording.resumed", at, eventObject(start))
			if err = service.Process(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			if err = f.store.CheckRecording(f.ctx, class); err != nil {
				t.Fatal("healthy recording", err)
			}
			activity, _, err = eventActivity(t, f, class)
			if err != nil || len(activity.Incidents) != 1 || activity.Incidents[0].Status != "resolved" || activity.Incidents[0].ID != original.ID || !activity.Incidents[0].OccurredAt.Equal(original.OccurredAt) || activity.RecordingStatus != "recording" {
				t.Fatal("recording recovery", activity, err)
			}
		})
	}
}

func TestDisposableLiveTeachingReplayWait(t *testing.T) {
	for _, expiry := range []string{"current", "session", "security", "assignment"} {
		t.Run(expiry, func(t *testing.T) {
			f, class, start := eventScheduleFixture(t)
			inbox := eventInbox(t, f.liveTestFixture)
			id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
			if err := NewLiveEventService(f.store, inbox).Process(f.ctx, id); err != nil {
				t.Fatal(err)
			}
			key := uuid.NewString()
			request := live.TeachingRequest{ExpectedRevision: 1, Action: "start", Reason: "Replay requires current authority"}
			actor := f.session
			if expiry == "assignment" {
				actor = eventSession(t, f, f.instructor)
			}
			if _, err := f.store.ChangeTeaching(f.ctx, actor, key, class, request); err != nil {
				t.Fatal(err)
			}
			boundary := scheduleNow(t, f.liveTestFixture).Add(time.Second)
			if expiry == "assignment" {
				course, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, f.course, false)
				if err != nil {
					t.Fatal(err)
				}
				for _, assignment := range course.Assignments {
					if assignment.AccountID != f.instructor {
						continue
					}
					current, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, f.course, false)
					if err != nil {
						t.Fatal(err)
					}
					if _, err = f.store.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_revoke", CourseID: f.course, AssignmentID: assignment.ID, ExpectedRevision: current.Revision, Reason: "Replace with bounded current coverage"}); err != nil {
						t.Fatal(err)
					}
				}
				boundary = scheduleNow(t, f.liveTestFixture).Add(2 * time.Second)
				f.assign(t, f.instructor, boundary.Add(-time.Minute), boundary)
			}
			if expiry == "session" {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET access_expires_at=$2 WHERE id=$1", f.session.ID, boundary); err != nil {
					t.Fatal(err)
				}
			}
			if expiry == "security" {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=$3 WHERE issuer=$1 AND subject=$2", f.session.Key.Issuer, f.session.Key.Subject, boundary.Add(-5*time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			locker, err := pgx.Connect(f.ctx, f.owner.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			defer locker.Close(f.ctx)
			tx, err := locker.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(f.ctx)
			if err = scheduleLocks(f.ctx, tx, "class:"+class); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(f.ctx)
			done := make(chan error, 1)
			joined := false
			defer func() {
				cancel()
				_ = tx.Rollback(f.ctx)
				if !joined {
					<-done
				}
			}()
			go func() { _, err := f.store.ChangeTeaching(ctx, actor, key, class, request); done <- err }()
			deadline := time.Now().Add(time.Second)
			for {
				var waiting bool
				if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted AND $1=ANY(pg_blocking_pids(pid)))", locker.PgConn().PID()).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("teaching replay did not reach class lock")
				}
				time.Sleep(5 * time.Millisecond)
			}
			if expiry != "current" {
				for scheduleNow(t, f.liveTestFixture).Before(boundary.Add(10 * time.Millisecond)) {
					time.Sleep(5 * time.Millisecond)
				}
			}
			if err = tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			err, joined = <-done, true
			switch expiry {
			case "current":
				if err != nil {
					t.Fatal("current replay", err)
				}
			case "session":
				if !errors.Is(err, identity.ErrSessionStale) {
					t.Fatal("expired session", err)
				}
			case "security":
				if !errors.Is(err, identity.ErrSecurityUnavailable) {
					t.Fatal("expired security", err)
				}
			case "assignment":
				if !errors.Is(err, identity.ErrForbidden) {
					t.Fatal("expired assignment", err)
				}
			}
			var count int
			if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE kind='teaching_change'").Scan(&count); err != nil || count != 1 {
				t.Fatal("replay mutated boundary", count, err)
			}
		})
	}
}

func TestDisposableLiveTeachingSecurityBaseline(t *testing.T) {
	f, class, start := eventScheduleFixture(t)
	inbox := eventInbox(t, f.liveTestFixture)
	service := NewLiveEventService(f.store, inbox)
	id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
	if err := service.Process(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	refresh := func(reset string) {
		t.Helper()
		if _, err := f.store.accounts.EnsureSecurity(f.ctx, f.session.Key, scheduleNow(t, f.liveTestFixture), 0, func(context.Context) (identity.SecurityState, error) {
			return identity.SecurityState{Exists: true, PasswordReset: reset}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	refresh("")
	request := live.TeachingRequest{ExpectedRevision: 1, Action: "start", Reason: "Harmless refresh preserves authority"}
	if _, err := f.store.ChangeTeaching(f.ctx, f.session, uuid.NewString(), class, request); err != nil {
		t.Fatal("same security state", err)
	}
	refresh("synthetic-reset")
	request.Action = "pause"
	if _, err := f.store.ChangeTeaching(f.ctx, f.session, uuid.NewString(), class, request); err == nil {
		t.Fatal("reset preserved teaching authority")
	}
	id, _, _ = eventIngest(t, f.liveTestFixture, inbox, "recording.started", scheduleNow(t, f.liveTestFixture), eventObject(start))
	if err := service.Process(f.ctx, id); err != nil {
		t.Fatal("signed evidence needs no renewed browser authority", err)
	}
	if _, err := f.store.ChangeTeaching(f.ctx, f.session, uuid.NewString(), class, request); err == nil {
		t.Fatal("webhook renewed teaching authority")
	}
}

func TestDisposableLiveTeachingActiveReconcile(t *testing.T) {
	f, class, start := eventScheduleFixture(t)
	inbox := eventInbox(t, f.liveTestFixture)
	service := NewLiveEventService(f.store, inbox)
	id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, eventObject(start))
	if err := service.Process(f.ctx, id); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	request := live.TeachingRequest{ExpectedRevision: 1, Action: "start", Reason: "Start before local reconciliation"}
	if _, err := f.store.ChangeTeaching(f.ctx, f.session, key, class, request); err != nil {
		t.Fatal(err)
	}
	eventBackdateTeaching(t, f, key, scheduleNow(t, f.liveTestFixture).Add(-20*time.Minute))
	change := scheduling.Change{OperationID: uuid.NewString(), ClassID: class, Kind: "reconcile", ExpectedRevision: 1, Reason: "Confirm unchanged active provider meeting"}
	observer := scheduleSession(t, f, "super_admin")
	if _, err := f.store.ScheduleChange(f.ctx, observer, change); err != nil {
		t.Fatal(err)
	}
	w, err := f.store.LoadScheduleWork(f.ctx, change.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, change.OperationID, scheduleMeeting(t, f, w)); err != nil {
		t.Fatal(err)
	}
	if err = f.store.CheckRecording(f.ctx, class); err != nil {
		t.Fatal("historical active boundary alert", err)
	}
	activity, _, err := eventActivity(t, f, class)
	if err != nil || activity.ClassRevision != 2 || activity.TeachingState != "teaching" || len(activity.Incidents) != 1 || activity.Incidents[0].ClassRevision != 1 {
		t.Fatal("reconciled occurrence relabeled", activity, err)
	}
	first := activity.Incidents[0]
	if err = f.store.CheckRecording(f.ctx, class); err != nil {
		t.Fatal("alert replay after reconciliation", err)
	}
	if _, err = f.store.ChangeTeaching(f.ctx, f.session, key, class, request); err != live.ErrConflict {
		t.Fatal("stale request revision", err)
	}
	request.ExpectedRevision, request.Action = 2, "pause"
	key = uuid.NewString()
	if _, err = f.store.ChangeTeaching(f.ctx, f.session, key, class, request); err != nil {
		t.Fatal("current authorized historical occurrence", err)
	}
	if _, err = f.store.ChangeTeaching(f.ctx, f.session, key, class, request); err != nil {
		t.Fatal("dual association replay", err)
	}
	activity, _, err = eventActivity(t, f, class)
	if err != nil || activity.TeachingState != "paused" || len(activity.Boundaries) != 2 || activity.Boundaries[1].ClassRevision != 1 || len(activity.Incidents) != 1 || activity.Incidents[0] != first {
		t.Fatal("dual association projection", activity, err)
	}
	var raw []byte
	if err = f.owner.QueryRow(f.ctx, "SELECT result_body FROM app.live_operations WHERE id=$1", key).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var result struct{ Data liveTeachingChange }
	if json.Unmarshal(raw, &result) != nil || result.Data.RequestOperationID != change.OperationID || result.Data.Request.ExpectedRevision != 2 || result.Data.Boundary.ClassRevision != 1 || result.Data.OccurrenceID != "synthetic-occurrence" {
		t.Fatal("frozen dual association", string(raw))
	}
	for _, field := range []string{"id", "host_id", "uuid"} {
		object := eventObject(start)
		object[field] = "987654321"
		id, _, _ := eventIngest(t, f.liveTestFixture, inbox, "meeting.started", start, object)
		if err = service.Process(f.ctx, id); err != live.ErrRecovery {
			t.Fatal("reconciliation accepted changed identity", field, err)
		}
	}
}
