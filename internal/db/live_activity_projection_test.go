package db

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
)

func activityFixture() (scheduling.ClassAccess, time.Time, liveAppliedEvent) {
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	start := now.Add(-30 * time.Minute)
	a := scheduling.ClassAccess{Class: scheduling.Class{ID: uuid.NewString(), Revision: 1, State: scheduling.Scheduled, StartsAt: start, EndsAt: now.Add(time.Hour), OperationStatus: "confirmed"}, ProviderMeetingID: "12345678901", ProviderOwnerID: "owner"}
	e := liveAppliedEvent{ClassID: a.Class.ID, ClassRevision: 1, Event: live.ProviderEvent{ReceiptID: uuid.NewString(), Event: "meeting.started", Supported: true, AccountID: "synthetic", MeetingID: a.ProviderMeetingID, OwnerID: a.ProviderOwnerID, OccurrenceID: "occurrence", StartedAt: &start, EventAt: start}}
	return a, now, e
}

func activityBoundary(a scheduling.ClassAccess, occurrence, previous, action string, at time.Time) liveTeachingChange {
	return liveTeachingChange{Boundary: live.TeachingBoundary{ID: uuid.NewString(), ClassID: a.Class.ID, ClassRevision: a.Class.Revision, ActorID: uuid.NewString(), Action: action, OccurredAt: at, Reason: "Synthetic teaching boundary"}, OccurrenceID: occurrence, PreviousID: previous, RequestOperationID: uuid.NewString(), Request: live.TeachingRequest{ExpectedRevision: a.Class.Revision, Action: action, Reason: "Synthetic teaching boundary"}}
}

func TestLiveActivityTeachingTransitions(t *testing.T) {
	a, now, event := activityFixture()
	start := activityBoundary(a, event.Event.OccurrenceID, "", "start", now.Add(-5*time.Minute))
	pause := activityBoundary(a, start.OccurrenceID, start.Boundary.ID, "pause", now.Add(-4*time.Minute))
	resume := activityBoundary(a, start.OccurrenceID, pause.Boundary.ID, "resume", now.Add(-3*time.Minute))
	end := activityBoundary(a, start.OccurrenceID, resume.Boundary.ID, "end", now.Add(-2*time.Minute))
	for _, tc := range []struct {
		name, state string
		boundaries  []liveTeachingChange
		bad         bool
	}{
		{"start", "teaching", []liveTeachingChange{start}, false},
		{"pause", "paused", []liveTeachingChange{pause, start}, false},
		{"resume", "teaching", []liveTeachingChange{resume, start, pause}, false},
		{"end", "ended", []liveTeachingChange{end, pause, start, resume}, false},
		{"missing predecessor", "", []liveTeachingChange{resume}, true},
		{"fork", "", []liveTeachingChange{start, pause, activityBoundary(a, start.OccurrenceID, start.Boundary.ID, "end", now.Add(-time.Minute))}, true},
		{"invalid first action", "", []liveTeachingChange{activityBoundary(a, start.OccurrenceID, "", "pause", now.Add(-time.Minute))}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := liveActivityProjection(a, now, []liveAppliedEvent{event}, tc.boundaries, nil)
			if tc.bad {
				if !errors.Is(err, live.ErrRecovery) {
					t.Fatalf("invalid teaching chain: %v", err)
				}
				return
			}
			if err != nil || got.TeachingState != tc.state || len(got.Boundaries) != len(tc.boundaries) {
				t.Fatalf("teaching: %+v %v", got, err)
			}
		})
	}
	ended := event
	ended.Event.Event, ended.Event.EventAt = "meeting.ended", now.Add(-time.Minute)
	ended.Event.EndedAt = &ended.Event.EventAt
	got, _, err := liveActivityProjection(a, now, []liveAppliedEvent{event, ended}, []liveTeachingChange{start}, nil)
	if err != nil || got.TeachingState != "ended" || len(got.Boundaries) != 1 {
		t.Fatalf("provider end fabricated boundary: %+v %v", got, err)
	}
}

func TestLiveActivityTeachingRevisionAssociations(t *testing.T) {
	a, now, event := activityFixture()
	b := activityBoundary(a, event.Event.OccurrenceID, "", "start", now.Add(-time.Minute))
	a.Class.Revision = 2
	b.Request.ExpectedRevision = 2
	got, _, err := liveTeachingProjection(a, now, []liveAppliedEvent{event}, []liveTeachingChange{b})
	if err != nil || len(got) != 1 || got[0].Boundary.ClassRevision != 1 || got[0].Request.ExpectedRevision != 2 {
		t.Fatal("current authorization relabeled occurrence", got, err)
	}
	for _, revision := range []uint64{0, 3} {
		b.Request.ExpectedRevision = revision
		if _, _, err = liveTeachingProjection(a, now, []liveAppliedEvent{event}, []liveTeachingChange{b}); err != live.ErrRecovery {
			t.Fatal("unproved request revision", revision, err)
		}
	}
}

func TestLiveActivityOccurrenceBinding(t *testing.T) {
	a, _, event := activityFixture()
	a.Class.Revision = 2
	got, err := liveOccurrenceBinding([]liveAppliedEvent{event}, a, event.Event.OccurrenceID)
	if err != nil || got.ClassRevision != 1 {
		t.Fatal("historical occurrence", got, err)
	}
	for _, field := range []string{"meeting", "owner", "occurrence", "revision"} {
		bad := event
		switch field {
		case "meeting":
			bad.Event.MeetingID = "12345678902"
		case "owner":
			bad.Event.OwnerID = "other-owner"
		case "occurrence":
			bad.Event.OccurrenceID = "other-occurrence"
		case "revision":
			bad.ClassRevision = 3
		}
		if _, err = liveOccurrenceBinding([]liveAppliedEvent{bad}, a, event.Event.OccurrenceID); err != live.ErrRecovery {
			t.Fatal("foreign occurrence binding", field, err)
		}
	}
}

func TestLiveActivityRecordingAlerts(t *testing.T) {
	a, now, event := activityFixture()
	start := activityBoundary(a, event.Event.OccurrenceID, "", "start", now.Add(-5*time.Minute))
	alert := liveRecordingAlert{Incident: live.Incident{ID: uuid.NewString(), ClassID: a.Class.ID, ClassRevision: 1, Code: "recording_missing", Status: "open", OccurredAt: now.Add(-3 * time.Minute)}, OccurrenceID: start.OccurrenceID, BoundaryID: start.Boundary.ID, EvidenceAt: start.Boundary.OccurredAt}
	positive := event
	positive.Event.Event, positive.Event.EventAt = "recording.started", now.Add(-2*time.Minute)
	contradiction := positive
	contradiction.Event.Event = "recording.paused"
	late := positive
	late.Event.EventAt = alert.Incident.OccurredAt.Add(-time.Second)
	for _, tc := range []struct {
		name, status, recording string
		events                  []liveAppliedEvent
	}{
		{"missing", "open", "missing", []liveAppliedEvent{event}},
		{"observed recovery", "resolved", "recording", []liveAppliedEvent{positive, event}},
		{"contradictory recovery", "open", "missing", []liveAppliedEvent{positive, contradiction, event}},
		{"late delivered positive", "resolved", "recording", []liveAppliedEvent{late, event}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := liveActivityProjection(a, now, tc.events, []liveTeachingChange{start}, []liveRecordingAlert{alert})
			if err != nil || len(got.Incidents) != 1 || got.Incidents[0].Status != tc.status || got.RecordingStatus != tc.recording || !got.Incidents[0].OccurredAt.Equal(alert.Incident.OccurredAt) {
				t.Fatalf("recording alert: %+v %v", got, err)
			}
			if (got.Incidents[0].ResolvedAt != nil) != (tc.status == "resolved") {
				t.Fatal("resolution timestamp")
			}
		})
	}
}

func TestLiveActivityRecordingGapClock(t *testing.T) {
	_, now, _ := activityFixture()
	for _, tc := range []struct {
		name      string
		boundary  time.Time
		recording liveRecordingState
		code      string
	}{
		{"grace", now.Add(-59 * time.Second), liveRecordingState{}, ""},
		{"exclusive grace end", now.Add(-time.Minute), liveRecordingState{}, "recording_missing"},
		{"positive before teaching", now.Add(-time.Minute), liveRecordingState{Status: "recording", PositiveAt: now.Add(-2 * time.Minute)}, "recording_missing"},
		{"fresh positive", now.Add(-time.Minute), liveRecordingState{Status: "recording", PositiveAt: now.Add(-30 * time.Second)}, ""},
		{"paused", now.Add(-time.Minute), liveRecordingState{LifecycleStatus: "paused", LifecycleAt: now.Add(-time.Second)}, "recording_interrupted"},
		{"stopped", now.Add(-time.Minute), liveRecordingState{LifecycleStatus: "stopped", LifecycleAt: now.Add(-time.Second)}, "recording_interrupted"},
		{"exact freshness", now.Add(-20 * time.Minute), liveRecordingState{Status: "recording", PositiveAt: now.Add(-15 * time.Minute)}, ""},
		{"stale", now.Add(-20 * time.Minute), liveRecordingState{Status: "unknown", PositiveAt: now.Add(-15*time.Minute - time.Nanosecond)}, "recording_stale"},
		{"completed does not prove continuity", now.Add(-20 * time.Minute), liveRecordingState{Status: "completed", At: now.Add(-time.Second), PositiveAt: now.Add(-16 * time.Minute)}, "recording_stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _, _ := liveRecordingGap(live.TeachingBoundary{ID: "boundary", OccurredAt: tc.boundary}, tc.recording, now)
			if code != tc.code {
				t.Fatalf("gap %q expected %q", code, tc.code)
			}
		})
	}
}

func TestLiveActivityCompletionPreservesInterruption(t *testing.T) {
	a, now, event := activityFixture()
	boundary := activityBoundary(a, event.Event.OccurrenceID, "", "start", now.Add(-5*time.Minute))
	events := []liveAppliedEvent{event}
	for i, kind := range []string{"recording.started", "recording.stopped", "recording.completed"} {
		next := event
		next.Event.ReceiptID, next.Event.Event = uuid.NewString(), kind
		next.Event.EventAt = now.Add(time.Duration(i-3) * time.Minute)
		events = append(events, next)
	}
	recording := liveRecordingProjection(events, event.Event.OccurrenceID, now)
	code, evidence, at := liveRecordingGap(boundary.Boundary, recording, now)
	if code != "recording_interrupted" || evidence != events[2].Event.ReceiptID || !at.Equal(events[2].Event.EventAt) {
		t.Fatal("file completion erased interruption", code, evidence, at)
	}
	if recording.Status != "completed" {
		t.Fatal("file discovery status lost", recording.Status)
	}
}

func TestLiveActivityParticipantOrder(t *testing.T) {
	a, now, started := activityFixture()
	participant := func(kind, connection string, at time.Time) liveAppliedEvent {
		e := started
		e.Event.ReceiptID, e.Event.Event, e.Event.EventAt = uuid.NewString(), kind, at
		e.Event.Participant = &live.EventParticipant{UUID: "participant", ConnectionID: connection, RegistrantID: "registrant", ProviderUserID: "provider-user"}
		return e
	}
	join := participant("meeting.participant_joined", "first", now.Add(-2*time.Minute))
	left := participant("meeting.participant_left", "first", now.Add(-time.Minute))
	for _, tc := range []struct {
		name       string
		events     []liveAppliedEvent
		connected  bool
		connection string
	}{
		{"late join", []liveAppliedEvent{started, left, join}, false, "first"},
		{"ordered", []liveAppliedEvent{started, join, left}, false, "first"},
		{"rejoin", []liveAppliedEvent{started, left, participant("meeting.participant_joined", "second", now.Add(-time.Second)), join}, true, "second"},
		{"contradictory tie", []liveAppliedEvent{started, left, participant("meeting.participant_joined", "second", left.Event.EventAt)}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, facts, err := liveActivityProjection(a, now, tc.events, nil, nil)
			if err != nil || len(got.Participants) != 1 || len(facts) != 1 {
				t.Fatalf("participants: %+v %v", got, err)
			}
			p := got.Participants[0]
			fact := facts[p.ID]
			if p.Connected != tc.connected || p.AccountID != nil || p.BindingStatus != "pending_review" || p.RemovalStatus != "none" || fact.ConnectionID != tc.connection || fact.Connected != tc.connected || fact.UUID != "participant" {
				t.Fatalf("unsafe participant binding: %+v %+v", p, fact)
			}
		})
	}
}

func TestLiveActivityRecordingOrder(t *testing.T) {
	a, now, started := activityFixture()
	recording := func(kind string, at time.Time) liveAppliedEvent {
		e := started
		e.Event.ReceiptID, e.Event.Event, e.Event.EventAt = uuid.NewString(), kind, at
		return e
	}
	positive := recording("recording.started", now.Add(-2*time.Minute))
	for _, tc := range []struct {
		name   string
		events []liveAppliedEvent
		status string
	}{
		{"unknown", []liveAppliedEvent{started}, "unknown"},
		{"recording", []liveAppliedEvent{started, positive}, "recording"},
		{"paused", []liveAppliedEvent{started, recording("recording.paused", now.Add(-time.Minute)), positive}, "paused"},
		{"resumed", []liveAppliedEvent{started, recording("recording.resumed", now.Add(-time.Second)), recording("recording.paused", now.Add(-time.Minute)), positive}, "recording"},
		{"stopped", []liveAppliedEvent{started, positive, recording("recording.stopped", now.Add(-time.Minute))}, "stopped"},
		{"completed", []liveAppliedEvent{started, positive, recording("recording.completed", now.Add(-time.Minute))}, "completed"},
		{"contradictory tie", []liveAppliedEvent{started, positive, recording("recording.paused", positive.Event.EventAt)}, "unknown"},
		{"stale positive", []liveAppliedEvent{started, recording("recording.started", now.Add(-16*time.Minute))}, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, facts, err := liveActivityProjection(a, now, tc.events, nil, nil)
			if err != nil || got.RecordingStatus != tc.status || got.TeachingState != "not_started" || got.Boundaries == nil || got.Participants == nil || got.Incidents == nil || facts == nil {
				t.Fatalf("activity: %+v %v", got, err)
			}
		})
	}
}
