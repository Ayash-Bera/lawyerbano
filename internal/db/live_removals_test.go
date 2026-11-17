package db

import (
	"context"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"testing"
	"time"
)

type removalFixture struct {
	scheduleFixture
	class, participant string
	start              time.Time
	inbox              *LiveInbox
}

func TestDisposableLiveRemovalCanonicalAbort(t *testing.T) {
	f := newRemovalFixture(t)
	old := uuid.NewString()
	f.journal.fail = "intent"
	if _, err := f.store.RequestRemoval(f.ctx, f.session, old, f.class, f.request()); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	f.journal.fail = ""
	if _, err := f.store.RequestRemoval(f.ctx, f.session, uuid.NewString(), f.class, f.request()); err == nil {
		t.Fatal("unresolved predecessor fork")
	}
	scheduleAbort(t, f.scheduleFixture, old)
	abort := f.journal.records[old+"applied"]
	if _, err := f.store.RequestRemoval(f.ctx, f.session, old, f.class, f.request()); !errors.Is(err, live.ErrConflict) {
		t.Fatal("old key revived", err)
	}
	type outcome struct {
		id  string
		err error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	for range 2 {
		go func() {
			<-start
			id := uuid.NewString()
			_, err := f.store.RequestRemoval(f.ctx, f.session, id, f.class, f.request())
			results <- outcome{id, err}
		}()
	}
	close(start)
	key := ""
	winners := 0
	for range 2 {
		v := <-results
		if v.err == nil {
			winners++
			key = v.id
		}
	}
	if winners != 1 {
		t.Fatal("concurrent explicit successor", winners)
	}
	if f.journal.records[old+"applied"] != abort {
		t.Fatal("abort rewritten")
	}
	in := live.RemovalEvidence{ExpectedRevision: 1, ParticipantID: f.participant, Outcome: "sdk_acknowledged"}
	rejected := uuid.NewString()
	f.journal.fail = "intent"
	if _, err := f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, rejected, in); !errors.Is(err, checkout.ErrPending) {
		t.Fatal(err)
	}
	f.journal.fail = ""
	if _, err := f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, uuid.NewString(), in); err == nil {
		t.Fatal("pending evidence fork")
	}
	scheduleAbort(t, f.scheduleFixture, rejected)
	if _, err := f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, rejected, in); !errors.Is(err, live.ErrConflict) {
		t.Fatal("old evidence revived", err)
	}
	if _, err := f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, uuid.NewString(), in); err != nil {
		t.Fatal("explicit evidence successor", err)
	}
	a, err := f.store.Activity(f.ctx, f.session, f.class)
	if err != nil || a.Participants[0].RemovalStatus != "reported" {
		t.Fatal("successor projection", a, err)
	}
}

func TestDisposableLiveRemovalAuthorityAndTargets(t *testing.T) {
	f := newRemovalFixture(t)
	for _, role := range []string{"admin", "student", "instructor", "super_admin"} {
		if _, err := f.store.RequestRemoval(f.ctx, scheduleSession(t, f.scheduleFixture, role), uuid.NewString(), f.class, f.request()); !errors.Is(err, identity.ErrForbidden) {
			t.Fatal("foreign actor", role, err)
		}
	}
	instructor := eventSession(t, f.scheduleFixture, f.instructor)
	key := uuid.NewString()
	if _, err := f.store.RequestRemoval(f.ctx, instructor, key, f.class, f.request()); err != nil {
		t.Fatal("assigned instructor", err)
	}
	if _, err := f.store.AuthorizeRemoval(f.ctx, f.session, f.class, key); err != nil {
		t.Fatal("eligible actor recovery", err)
	}
	for _, connection := range []string{"0", "01", "opaque", "9007199254740992"} {
		participant := f.join(t, connection, connection, f.start.Add(2*time.Minute))
		in := f.request()
		in.ParticipantID = participant
		if _, err := f.store.RequestRemoval(f.ctx, f.session, uuid.NewString(), f.class, in); !errors.Is(err, live.ErrValidation) {
			t.Fatal("invalid signed SDK ID", connection, err)
		}
	}
	f.join(t, "ambiguous", "42", f.start.Add(3*time.Minute))
	if _, err := f.store.AuthorizeRemoval(f.ctx, f.session, f.class, key); !errors.Is(err, live.ErrConflict) {
		t.Fatal("ambiguous connection", err)
	}
	object := eventObject(f.start)
	object["participant"] = map[string]any{"participant_uuid": "known-owner", "user_id": "70", "participant_user_id": "owner-main"}
	f.ingest(t, "meeting.participant_joined", f.start.Add(4*time.Minute), object)
	_, facts, err := eventActivity(t, f.scheduleFixture, f.class)
	if err != nil {
		t.Fatal(err)
	}
	for id, fact := range facts {
		if fact.UUID == "known-owner" {
			in := f.request()
			in.ParticipantID = id
			if _, err := f.store.RequestRemoval(f.ctx, f.session, uuid.NewString(), f.class, in); !errors.Is(err, identity.ErrForbidden) {
				t.Fatal("known staff target", err)
			}
		}
	}
}

func TestDisposableLiveRemovalHistoricalReport(t *testing.T) {
	f := newRemovalFixture(t)
	key := uuid.NewString()
	if _, err := f.store.RequestRemoval(f.ctx, f.session, key, f.class, f.request()); err != nil {
		t.Fatal(err)
	}
	change := scheduling.Change{OperationID: uuid.NewString(), Kind: "reconcile", ClassID: f.class, ExpectedRevision: 1, Reason: "Current revision retains active occurrence"}
	if _, err := f.store.ScheduleChange(f.ctx, f.session, change); err != nil {
		t.Fatal(err)
	}
	work, err := f.store.LoadScheduleWork(f.ctx, change.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.store.RecordScheduleResult(f.ctx, change.OperationID, scheduleMeeting(t, f.scheduleFixture, work)); err != nil {
		t.Fatal("reconcile same meeting", err)
	}
	authorization, err := f.store.AuthorizeRemoval(f.ctx, f.session, f.class, key)
	if err != nil || authorization.ClassRevision != 2 {
		t.Fatal("current revision/historical occurrence", authorization, err)
	}
	end := eventObject(f.start)
	endAt := f.start.Add(10 * time.Minute)
	end["end_time"] = endAt.Format(time.RFC3339Nano)
	f.ingest(t, "meeting.ended", endAt, end)
	if _, err = f.store.AuthorizeRemoval(f.ctx, f.session, f.class, key); err == nil {
		t.Fatal("ended command authorization")
	}
	in := live.RemovalEvidence{ExpectedRevision: 2, ParticipantID: f.participant, Outcome: "sdk_acknowledged"}
	if _, err = f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, uuid.NewString(), in); err != nil {
		t.Fatal("report after actual end", err)
	}
	a, err := f.store.Activity(f.ctx, f.session, f.class)
	if err != nil || a.Participants[0].Connected || a.Participants[0].RemovalStatus != "reported" {
		t.Fatal("historical report", a, err)
	}
}

func TestDisposableLiveRemovalOriginalProof(t *testing.T) {
	for _, stage := range []string{"before", "during intent"} {
		t.Run(stage, func(t *testing.T) {
			f := newRemovalFixture(t)
			key := uuid.NewString()
			if _, err := f.store.RequestRemoval(f.ctx, f.session, key, f.class, f.request()); err != nil {
				t.Fatal(err)
			}
			saved := f.journal.records[key+"applied"]
			remove := func() { f.journal.mu.Lock(); delete(f.journal.records, key+"applied"); f.journal.mu.Unlock() }
			if stage == "before" {
				remove()
			} else {
				f.journal.record = func(e recovery.Evidence) {
					if e.Kind == "removal_evidence" && e.Stage == "intent" {
						remove()
					}
				}
			}
			evidence := uuid.NewString()
			in := live.RemovalEvidence{ExpectedRevision: 1, ParticipantID: f.participant, Outcome: "sdk_acknowledged"}
			if _, err := f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, evidence, in); !errors.Is(err, live.ErrRecovery) {
				t.Fatal("unproved original", err)
			}
			var count int
			if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_operations WHERE id=$1 AND state<>'prepared'", evidence).Scan(&count); err != nil || count != 0 {
				t.Fatal("unproved report advanced", count, err)
			}
			f.journal.record = nil
			f.journal.mu.Lock()
			f.journal.records[key+"applied"] = saved
			f.journal.mu.Unlock()
			if _, err := f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, evidence, in); err != nil {
				t.Fatal("healthy same evidence recovery", err)
			}
		})
	}
}

func newRemovalFixture(t *testing.T) removalFixture {
	t.Helper()
	f, class, start := eventScheduleFixture(t)
	out := removalFixture{scheduleFixture: f, class: class, start: start, inbox: eventInbox(t, f.liveTestFixture)}
	out.ingest(t, "meeting.started", start, eventObject(start))
	out.participant = out.join(t, "learner", "42", start.Add(time.Minute))
	return out
}
func (f removalFixture) ingest(t *testing.T, kind string, at time.Time, object map[string]any) {
	t.Helper()
	id, _, _ := eventIngest(t, f.liveTestFixture, f.inbox, kind, at, object)
	if err := NewLiveEventService(f.store, f.inbox).Process(f.ctx, id); err != nil {
		t.Fatal("signed event", err)
	}
}
func (f removalFixture) join(t *testing.T, name, connection string, at time.Time) string {
	t.Helper()
	object := eventObject(f.start)
	object["participant"] = map[string]any{"participant_uuid": name, "user_id": connection}
	f.ingest(t, "meeting.participant_joined", at, object)
	_, facts, err := eventActivity(t, f.scheduleFixture, f.class)
	if err != nil {
		t.Fatal(err)
	}
	for id, v := range facts {
		if v.UUID == name {
			return id
		}
	}
	t.Fatal("missing participant")
	return ""
}
func (f removalFixture) request() live.RemovalRequest {
	return live.RemovalRequest{ExpectedRevision: 1, ParticipantID: f.participant, Reason: "Disruptive connection"}
}

func TestLiveRemovalInput(t *testing.T) {
	s := &LiveStore{}
	key, class, participant := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, in := range []live.RemovalRequest{{}, {ExpectedRevision: 1, ParticipantID: "bad", Reason: "reason"}, {ExpectedRevision: 1, ParticipantID: participant, Reason: "no"}, {ExpectedRevision: 9007199254740992, ParticipantID: participant, Reason: "reason"}} {
		if _, err := s.RequestRemoval(context.Background(), identity.Session{}, key, class, in); err != live.ErrValidation {
			t.Fatal("invalid request", err)
		}
	}
	for _, in := range []live.RemovalEvidence{{}, {ExpectedRevision: 1, ParticipantID: participant, Outcome: "confirmed"}, {ExpectedRevision: 1, ParticipantID: participant, Outcome: "left"}} {
		if _, err := s.RecordRemovalEvidence(context.Background(), identity.Session{}, class, key, uuid.NewString(), in); err != live.ErrValidation {
			t.Fatal("invalid evidence", err)
		}
	}
	if _, err := s.Activity(nil, identity.Session{}, class); err != live.ErrValidation {
		t.Fatal("nil context", err)
	}
	if _, err := s.AuthorizeRemoval(context.Background(), identity.Session{}, class, class); err != live.ErrValidation {
		t.Fatal("distinct IDs", err)
	}
}

func TestDisposableLiveRemovalReport(t *testing.T) {
	f := newRemovalFixture(t)
	key := uuid.NewString()
	op, err := f.store.RequestRemoval(f.ctx, f.session, key, f.class, f.request())
	if err != nil || op.OperationID != key || op.Kind != "removal_request" {
		t.Fatal("request", op, err)
	}
	first, err := f.store.AuthorizeRemoval(f.ctx, f.session, f.class, key)
	if err != nil || first.SDKUserID != 42 || first.OperationID != key || first.ParticipantID != f.participant || first.OccurrenceID != "synthetic-occurrence" || first.ExpiresAt.Before(time.Now().Add(10*time.Second)) {
		t.Fatal("authorization", first, err)
	}
	activity, err := f.store.Activity(f.ctx, f.session, f.class)
	if err != nil || len(activity.Participants) != 1 || activity.Participants[0].RemovalStatus != "pending" {
		t.Fatal("pending projection", activity, err)
	}
	evidence := uuid.NewString()
	in := live.RemovalEvidence{ExpectedRevision: 1, ParticipantID: f.participant, Outcome: "sdk_acknowledged"}
	for range 2 {
		op, err = f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, evidence, in)
		if err != nil || op.OperationID != evidence {
			t.Fatal("three ID report/replay", op, err)
		}
	}
	activity, err = f.store.Activity(f.ctx, f.session, f.class)
	if err != nil || !activity.Participants[0].Connected || activity.Participants[0].RemovalStatus != "reported" {
		t.Fatal("SDK acknowledgment cannot prove departure", activity, err)
	}
	if _, err = f.store.AuthorizeRemoval(f.ctx, f.session, f.class, key); !errors.Is(err, live.ErrConflict) {
		t.Fatal("report closes authorization", err)
	}
	if _, err = f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, uuid.NewString(), in); !errors.Is(err, live.ErrConflict) {
		t.Fatal("second evidence key", err)
	}
	in.Outcome = "sdk_failed"
	if _, err = f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, evidence, in); !errors.Is(err, live.ErrConflict) {
		t.Fatal("changed outcome", err)
	}
	f.join(t, "learner", "43", f.start.Add(3*time.Minute))
	left := eventObject(f.start)
	left["participant"] = map[string]any{"participant_uuid": "learner", "user_id": "42", "leave_time": f.start.Add(2 * time.Minute).Format(time.RFC3339Nano)}
	f.ingest(t, "meeting.participant_left", f.start.Add(2*time.Minute), left)
	activity, err = f.store.Activity(f.ctx, f.session, f.class)
	if err != nil || activity.Participants[0].RemovalStatus != "none" || !activity.Participants[0].Connected {
		t.Fatal("rejoin inherited removal", activity, err)
	}
	if _, err = f.store.AuthorizeRemoval(f.ctx, f.session, f.class, key); err == nil {
		t.Fatal("old connection authorization")
	}
}

func TestDisposableLiveRemovalSecurityChanges(t *testing.T) {
	for _, change := range []string{"refresh", "reset", "role"} {
		t.Run(change, func(t *testing.T) {
			f := newRemovalFixture(t)
			key := uuid.NewString()
			if _, err := f.store.RequestRemoval(f.ctx, f.session, key, f.class, f.request()); err != nil {
				t.Fatal(err)
			}
			if change == "role" {
				if _, err := f.owner.Exec(f.ctx, "UPDATE app.accounts SET role='admin' WHERE id=$1", f.session.Account.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				marker := ""
				if change == "reset" {
					marker = "new-reset"
				}
				if _, err := f.store.accounts.EnsureSecurity(f.ctx, f.session.Key, scheduleNow(t, f.liveTestFixture), 0, func(context.Context) (identity.SecurityState, error) {
					return identity.SecurityState{Exists: true, PasswordReset: marker}, nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			_, err := f.store.AuthorizeRemoval(f.ctx, f.session, f.class, key)
			if change == "refresh" && err != nil {
				t.Fatal("harmless refresh", err)
			}
			if change != "refresh" && err == nil {
				t.Fatal("changed authority", change)
			}
		})
	}
}

func TestDisposableLiveRemovalReceiptRecovery(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := newRemovalFixture(t)
			key := uuid.NewString()
			f.journal.fail = stage
			if _, err := f.store.RequestRemoval(f.ctx, f.session, key, f.class, f.request()); !errors.Is(err, checkout.ErrPending) {
				t.Fatal("pending", err)
			}
			if _, err := f.store.RequestRemoval(f.ctx, f.session, uuid.NewString(), f.class, f.request()); err == nil {
				t.Fatal("pending fork")
			}
			f.journal.fail = ""
			if _, err := f.store.RequestRemoval(f.ctx, f.session, key, f.class, f.request()); err != nil {
				t.Fatal("request recovery", err)
			}
			evidence := uuid.NewString()
			in := live.RemovalEvidence{ExpectedRevision: 1, ParticipantID: f.participant, Outcome: "sdk_failed"}
			f.journal.fail = stage
			if _, err := f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, evidence, in); !errors.Is(err, checkout.ErrPending) {
				t.Fatal("pending evidence", err)
			}
			f.journal.fail = ""
			if _, err := f.store.RecordRemovalEvidence(f.ctx, f.session, f.class, key, evidence, in); err != nil {
				t.Fatal("evidence recovery", err)
			}
			a, err := f.store.Activity(f.ctx, f.session, f.class)
			if err != nil || a.Participants[0].RemovalStatus != "unresolved" || !a.Participants[0].Connected {
				t.Fatal("failed report", a, err)
			}
		})
	}
}
