package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestLiveSessionProjectionAndWindow(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	start, end := now.Add(-2*time.Hour), now.Add(-time.Hour)
	a := scheduling.ClassAccess{Class: scheduling.Class{ID: uuid.NewString(), Revision: 2, State: scheduling.Scheduled, StartsAt: start, EndsAt: end, OperationStatus: "confirmed"}, ProviderMeetingID: "12345678901", ProviderOwnerID: "owner"}
	event := func(kind, occurrence string, revision uint64) liveAppliedEvent {
		e := live.ProviderEvent{ReceiptID: uuid.NewString(), Event: kind, Supported: true, AccountID: "local", MeetingID: a.ProviderMeetingID, OwnerID: a.ProviderOwnerID, OccurrenceID: occurrence, StartedAt: &start, EventAt: now.Add(-time.Minute)}
		if kind == "meeting.ended" {
			e.EndedAt = &end
		}
		return liveAppliedEvent{a.Class.ID, revision, e}
	}
	for _, tc := range []struct {
		name         string
		events       []liveAppliedEvent
		allowed, bad bool
	}{
		{"no evidence after schedule", nil, false, false},
		{"active beyond scheduled end", []liveAppliedEvent{event("meeting.started", "one", 2)}, true, false},
		{"ended", []liveAppliedEvent{event("meeting.started", "one", 2), event("meeting.ended", "one", 2)}, false, false},
		{"end before start delivery", []liveAppliedEvent{event("meeting.ended", "one", 2), event("meeting.started", "one", 2)}, false, false},
		{"old active revision", []liveAppliedEvent{event("meeting.started", "one", 1)}, false, true},
		{"two active occurrences", []liveAppliedEvent{event("meeting.started", "one", 2), event("meeting.started", "two", 2)}, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := liveSessionProjection(tc.events, a, now)
			if tc.bad {
				if !errors.Is(err, live.ErrRecovery) || s != (liveSessionState{}) {
					t.Fatalf("unsafe projection: %+v %v", s, err)
				}
				return
			}
			if err != nil || liveWindowAllows(a, s, "join", now) != tc.allowed {
				t.Fatalf("window: %+v %v", s, err)
			}
		})
	}
	a.Class.StartsAt, a.Class.EndsAt = now.Add(15*time.Minute), now.Add(time.Hour)
	if !liveWindowAllows(a, liveSessionState{}, "join", now) || liveWindowAllows(a, liveSessionState{}, "join", now.Add(-time.Nanosecond)) {
		t.Fatal("student entry boundary")
	}
	if !liveWindowAllows(a, liveSessionState{}, "start", now.Add(-15*time.Minute)) || liveWindowAllows(a, liveSessionState{}, "start", now.Add(-15*time.Minute-time.Nanosecond)) {
		t.Fatal("staff preparation boundary")
	}
	if liveWindowAllows(a, liveSessionState{}, "unknown", now) {
		t.Fatal("unknown purpose")
	}
}

func TestDisposableLiveSessionVerifiedProjection(t *testing.T) {
	f := newScheduleFixture(t)
	c := f.change(f.start)
	w := scheduleConfirm(t, f, c)
	read := func() (liveSessionState, error) {
		p, e := f.store.proof(f.ctx, "", "")
		if e != nil {
			return liveSessionState{}, e
		}
		return withTx(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) (liveSessionState, error) {
			if e := f.store.checkProof(ctx, tx, p); e != nil {
				return liveSessionState{}, e
			}
			a, e := f.store.scheduleClass(ctx, tx, c.OperationID, false)
			if e != nil {
				return liveSessionState{}, e
			}
			return f.store.liveSessionAt(ctx, tx, a)
		})
	}
	if s, e := read(); e != nil || s != (liveSessionState{}) {
		t.Fatalf("no occurrence: %+v %v", s, e)
	}
	now := scheduleNow(t, f.liveTestFixture).Truncate(time.Second)
	start, end := now.Add(-time.Minute), now.Add(-time.Second)
	for _, kind := range []string{"meeting.started", "meeting.ended"} {
		e := live.ProviderEvent{ReceiptID: uuid.NewString(), Event: kind, AccountID: f.store.options.ProviderAccountID, MeetingID: "12345678901", OwnerID: w.ProviderOwnerID, OccurrenceID: "local-occurrence", Supported: true, EventAt: now, StartedAt: &start}
		// The fixture's confirmed meeting number is authoritative.
		var access scheduling.ClassAccess
		if err := withTxErr(f.ctx, f.store.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			access, err = f.store.scheduleClass(ctx, tx, c.OperationID, false)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		e.MeetingID = access.ProviderMeetingID
		if kind == "meeting.ended" {
			e.EndedAt = &end
		}
		body := liveAppliedEvent{c.OperationID, 1, e}
		opID := uuid.NewString()
		if _, err := f.store.critical(f.ctx, liveCommand{ID: opID, Kind: "webhook_apply", ActorID: f.session.Account.ID, ResourceKind: "webhook", ResourceID: e.ReceiptID, Payload: body}, f.auth, nil, func(context.Context, pgx.Tx) (any, error) { return body, nil }); err != nil {
			t.Fatal(err)
		}
		s, err := read()
		if err != nil || s.OccurrenceID != "local-occurrence" || s.StartedAt == nil || !s.StartedAt.Equal(start) || (kind == "meeting.ended") != (s.EndedAt != nil) {
			t.Fatalf("applied occurrence: %+v %v", s, err)
		}
	}
}
