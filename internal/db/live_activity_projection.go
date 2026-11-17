package db

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type liveParticipantFact struct {
	ID, ClassID, OccurrenceID, UUID, ConnectionID, RegistrantID, ProviderUserID string
	Connected                                                                   bool
	EventAt                                                                     time.Time
}

type liveTeachingChange struct {
	Boundary                                     live.TeachingBoundary
	OccurrenceID, PreviousID, RequestOperationID string
	Request                                      live.TeachingRequest
}

type liveRecordingAlert struct {
	Incident                             live.Incident
	OccurrenceID, BoundaryID, EvidenceID string
	EvidenceAt                           time.Time
}

func liveActivityProjection(access scheduling.ClassAccess, now time.Time, events []liveAppliedEvent, boundaries []liveTeachingChange, alerts []liveRecordingAlert) (live.ClassActivity, map[string]liveParticipantFact, error) {
	out := live.ClassActivity{ClassID: access.Class.ID, ClassRevision: access.Class.Revision, TeachingState: "not_started", RecordingStatus: "unknown", Boundaries: []live.TeachingBoundary{}, Participants: []live.Participant{}, Incidents: []live.Incident{}}
	facts := map[string]liveParticipantFact{}
	state, err := liveSessionProjection(events, access, now)
	if err != nil {
		return live.ClassActivity{}, nil, err
	}
	scoped := []liveAppliedEvent{}
	for _, e := range events {
		if e.ClassID == access.Class.ID {
			scoped = append(scoped, e)
		}
	}
	events = scoped
	ordered, states, err := liveTeachingProjection(access, now, events, boundaries)
	if err != nil {
		return live.ClassActivity{}, nil, err
	}
	for _, b := range ordered {
		out.Boundaries = append(out.Boundaries, b.Boundary)
	}
	if v, ok := states[state.OccurrenceID]; ok {
		out.TeachingState = v
	}
	if state.EndedAt != nil {
		out.TeachingState = "ended"
	}
	recording := liveRecordingProjection(events, state.OccurrenceID, now)
	out.RecordingStatus = recording.Status
	for _, alert := range alerts {
		i := alert.Incident
		if i.ClassID != access.Class.ID {
			continue
		}
		found := false
		for _, b := range ordered {
			if b.Boundary.ID == alert.BoundaryID && b.OccurrenceID == alert.OccurrenceID && (b.Request.Action == "start" || b.Request.Action == "resume") && b.Boundary.ClassRevision == i.ClassRevision && !i.OccurredAt.Before(b.Boundary.OccurredAt) {
				found = true
			}
		}
		if !found || !canonicalID(i.ID) || i.Status != "open" || i.ResolvedAt != nil || i.OccurredAt.After(now) || i.OccurredAt.IsZero() || (i.Code != "recording_missing" && i.Code != "recording_interrupted" && i.Code != "recording_stale") {
			return live.ClassActivity{}, nil, live.ErrRecovery
		}
		for _, e := range events {
			v := e.Event
			if v.OccurrenceID != alert.OccurrenceID {
				continue
			}
			var resolved *time.Time
			if (v.Event == "recording.started" || v.Event == "recording.resumed") && liveRecordingPositive(events, v.OccurrenceID, v.EventAt) && v.EventAt.After(alert.EvidenceAt) {
				at := v.EventAt
				resolved = &at
			}
			if v.Event == "meeting.ended" {
				resolved = v.EndedAt
			}
			if resolved != nil && (i.ResolvedAt == nil || resolved.Before(*i.ResolvedAt)) {
				i.Status, i.ResolvedAt = "resolved", resolved
			}
		}
		if i.Status == "open" && alert.OccurrenceID == state.OccurrenceID && i.Code == "recording_missing" && out.RecordingStatus == "unknown" {
			out.RecordingStatus = "missing"
		}
		out.Incidents = append(out.Incidents, i)
	}
	sort.Slice(out.Incidents, func(i, j int) bool {
		if out.Incidents[i].OccurredAt.Equal(out.Incidents[j].OccurredAt) {
			return out.Incidents[i].ID < out.Incidents[j].ID
		}
		return out.Incidents[i].OccurredAt.Before(out.Incidents[j].OccurredAt)
	})
	ended := map[string]bool{}
	unknown := map[string]bool{}
	for _, application := range events {
		if application.ClassID == access.Class.ID && application.Event.Event == "meeting.ended" {
			ended[application.Event.OccurrenceID] = true
		}
	}
	for _, application := range events {
		e := application.Event
		if application.ClassID != access.Class.ID || e.Participant == nil {
			continue
		}
		p := e.Participant
		at := e.EventAt
		connected := e.Event == "meeting.participant_joined"
		if connected && p.JoinedAt != nil {
			at = *p.JoinedAt
		}
		if !connected && p.LeftAt != nil {
			at = *p.LeftAt
		}
		if at.IsZero() || at.After(e.EventAt) {
			return live.ClassActivity{}, nil, live.ErrRecovery
		}
		key := "receipt:" + e.ReceiptID
		if p.UUID != "" {
			key = "uuid:" + p.UUID
		} else if p.ConnectionID != "" {
			key = "connection:" + p.ConnectionID
		}
		id := uuid.NewSHA1(uuid.NameSpaceOID, []byte("live-participant:v1|"+access.Class.ID+"|"+e.OccurrenceID+"|"+key)).String()
		value := liveParticipantFact{ID: id, ClassID: access.Class.ID, OccurrenceID: e.OccurrenceID, UUID: p.UUID, ConnectionID: p.ConnectionID, RegistrantID: p.RegistrantID, ProviderUserID: p.ProviderUserID, Connected: connected, EventAt: at}
		old, found := facts[id]
		if !found || at.After(old.EventAt) {
			facts[id], unknown[id] = value, false
		} else if at.Equal(old.EventAt) && old != value {
			unknown[id] = true
		}
	}
	ids := make([]string, 0, len(facts))
	for id := range facts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		fact := facts[id]
		if unknown[id] {
			fact.Connected, fact.ConnectionID, fact.RegistrantID, fact.ProviderUserID = false, "", "", ""
		}
		if ended[fact.OccurrenceID] {
			fact.Connected = false
		}
		facts[id] = fact
		out.Participants = append(out.Participants, live.Participant{ID: id, ClassID: access.Class.ID, OccurrenceID: fact.OccurrenceID, BindingStatus: "pending_review", Connected: fact.Connected, RemovalStatus: "none"})
	}
	return out, facts, nil
}

func liveTeachingNext(state, action string) (string, bool) {
	switch {
	case state == "not_started" && action == "start", state == "paused" && action == "resume":
		return "teaching", true
	case state == "teaching" && action == "pause":
		return "paused", true
	case (state == "teaching" || state == "paused") && action == "end":
		return "ended", true
	default:
		return "", false
	}
}

func liveTeachingProjection(access scheduling.ClassAccess, now time.Time, events []liveAppliedEvent, boundaries []liveTeachingChange) ([]liveTeachingChange, map[string]string, error) {
	ordered := []liveTeachingChange{}
	states, previous := map[string]string{}, map[string]string{}
	for _, b := range boundaries {
		if b.Boundary.ClassID == access.Class.ID {
			ordered = append(ordered, b)
		}
	}
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Boundary.OccurredAt.Equal(ordered[j].Boundary.OccurredAt) {
			return ordered[i].Boundary.ID < ordered[j].Boundary.ID
		}
		return ordered[i].Boundary.OccurredAt.Before(ordered[j].Boundary.OccurredAt)
	})
	for _, b := range ordered {
		v := b.Boundary
		known := false
		for _, e := range events {
			if e.ClassID == v.ClassID && e.ClassRevision == v.ClassRevision && e.Event.OccurrenceID == b.OccurrenceID && e.Event.StartedAt != nil && !v.OccurredAt.Before(*e.Event.StartedAt) {
				known = true
			}
		}
		if !known || !canonicalID(v.ID) || !canonicalID(v.ActorID) || !canonicalID(b.RequestOperationID) || v.ClassRevision == 0 || v.ClassRevision > b.Request.ExpectedRevision || b.Request.ExpectedRevision > access.Class.Revision || v.OccurredAt.IsZero() || v.OccurredAt.After(now) || !scheduleText(v.Reason, 3, 500) || v.Action != b.Request.Action || v.Reason != b.Request.Reason || b.PreviousID != previous[b.OccurrenceID] {
			return nil, nil, live.ErrRecovery
		}
		state := states[b.OccurrenceID]
		if state == "" {
			state = "not_started"
		}
		next, valid := liveTeachingNext(state, v.Action)
		if !valid {
			return nil, nil, live.ErrRecovery
		}
		states[b.OccurrenceID], previous[b.OccurrenceID] = next, v.ID
	}
	return ordered, states, nil
}

type liveRecordingState struct {
	Status, EvidenceID, PositiveID string
	At                             time.Time
	PositiveAt                     time.Time
	LifecycleStatus, LifecycleID   string
	LifecycleAt                    time.Time
}

func liveRecordingPositive(events []liveAppliedEvent, occurrence string, at time.Time) bool {
	found := false
	for _, a := range events {
		e := a.Event
		if e.OccurrenceID != occurrence || !e.EventAt.Equal(at) || !strings.HasPrefix(e.Event, "recording.") {
			continue
		}
		if e.Event == "recording.completed" {
			continue
		}
		if e.Event != "recording.started" && e.Event != "recording.resumed" {
			return false
		}
		found = true
	}
	return found
}

func liveRecordingProjection(events []liveAppliedEvent, occurrence string, now time.Time) liveRecordingState {
	out := liveRecordingState{Status: "unknown"}
	byTime := map[time.Time][]live.ProviderEvent{}
	for _, application := range events {
		e := application.Event
		if e.OccurrenceID == occurrence && strings.HasPrefix(e.Event, "recording.") {
			byTime[e.EventAt] = append(byTime[e.EventAt], e)
		}
	}
	times := make([]time.Time, 0, len(byTime))
	for at := range byTime {
		times = append(times, at)
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	for _, at := range times {
		status, id := "", ""
		lifecycle, lifecycleID := "", ""
		for _, e := range byTime[at] {
			next := strings.TrimPrefix(e.Event, "recording.")
			if next == "started" || next == "resumed" {
				next = "recording"
			}
			if status == "" {
				status = next
			} else if status != next {
				status = "unknown"
			}
			if id == "" || e.ReceiptID < id {
				id = e.ReceiptID
			}
			if next != "completed" {
				if lifecycle == "" {
					lifecycle = next
				} else if lifecycle != next {
					lifecycle = "unknown"
				}
				if lifecycleID == "" || e.ReceiptID < lifecycleID {
					lifecycleID = e.ReceiptID
				}
			}
		}
		out.Status, out.At, out.EvidenceID = status, at, id
		if lifecycle != "" {
			out.LifecycleStatus, out.LifecycleAt, out.LifecycleID = lifecycle, at, lifecycleID
		}
		if lifecycle == "recording" {
			out.PositiveAt = at
			out.PositiveID = lifecycleID
		}
	}
	if out.Status == "recording" && now.Sub(out.PositiveAt) > 15*time.Minute {
		out.Status = "unknown"
	}
	return out
}

func liveRecordingGap(boundary live.TeachingBoundary, recording liveRecordingState, now time.Time) (string, string, time.Time) {
	if (recording.LifecycleStatus == "paused" || recording.LifecycleStatus == "stopped") && !recording.LifecycleAt.Before(boundary.OccurredAt) {
		return "recording_interrupted", recording.LifecycleID, recording.LifecycleAt
	}
	if recording.PositiveAt.Before(boundary.OccurredAt) {
		if !now.Before(boundary.OccurredAt.Add(time.Minute)) {
			return "recording_missing", "", boundary.OccurredAt
		}
	} else if now.Sub(recording.PositiveAt) > 15*time.Minute {
		return "recording_stale", recording.PositiveID, recording.PositiveAt
	}
	return "", "", time.Time{}
}

func (s *LiveStore) liveActivityAt(ctx context.Context, tx pgx.Tx, access scheduling.ClassAccess) (live.ClassActivity, map[string]liveParticipantFact, error) {
	d, err := s.liveActivityDataAt(ctx, tx, "")
	if err != nil {
		return live.ClassActivity{}, nil, err
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return live.ClassActivity{}, nil, err
	}
	return liveActivityProjection(access, now, d.Events, d.Teaching, d.Alerts)
}

type liveActivityData struct {
	Events   []liveAppliedEvent
	Teaching []liveTeachingChange
	Alerts   []liveRecordingAlert
}

func (s *LiveStore) liveActivityDataAt(ctx context.Context, tx pgx.Tx, own string) (liveActivityData, error) {
	out := liveActivityData{Teaching: []liveTeachingChange{}, Alerts: []liveRecordingAlert{}}
	var err error
	out.Events, err = s.liveEventRecords(ctx, tx, own)
	if err != nil {
		return out, err
	}
	rows, err := tx.Query(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE kind IN ('teaching_change','recording_alert') ORDER BY id LIMIT 501")
	if err != nil {
		return out, err
	}
	ops := []liveOperation{}
	for rows.Next() {
		o, e := scanLive(rows)
		if e != nil {
			rows.Close()
			return out, e
		}
		ops = append(ops, o)
	}
	rows.Close()
	if rows.Err() != nil {
		return out, rows.Err()
	}
	if len(ops) > 500 {
		return out, live.ErrRecovery
	}
	for _, o := range ops {
		if o.ID == own {
			continue
		}
		if o.State != "confirmed" {
			return out, live.ErrRecovery
		}
		if scheduleRejected(o) {
			continue
		}
		data, err := decodeLive(o)
		if err != nil {
			return out, live.ErrRecovery
		}
		var body any
		var class, occurrence string
		var revision uint64
		if o.Kind == "teaching_change" {
			var b liveTeachingChange
			if json.Unmarshal(data, &b) != nil || b.Boundary.ID != o.ID || b.Boundary.ActorID != o.ActorID {
				return out, live.ErrRecovery
			}
			body, class, revision, occurrence = b, b.Boundary.ClassID, b.Boundary.ClassRevision, b.OccurrenceID
			out.Teaching = append(out.Teaching, b)
		} else {
			var a liveRecordingAlert
			if json.Unmarshal(data, &a) != nil || a.Incident.ID != o.ID {
				return out, live.ErrRecovery
			}
			chain, frozen, err := liveRecordingChainAt(ctx, tx, a)
			if err != nil || chain.ID != o.ID || !bytes.Equal(data, scheduleJSON(frozen)) {
				return out, live.ErrRecovery
			}
			body, class, revision, occurrence = a, a.Incident.ClassID, a.Incident.ClassRevision, a.OccurrenceID
			out.Alerts = append(out.Alerts, a)
		}
		if !bytes.Equal(data, scheduleJSON(body)) {
			return out, live.ErrRecovery
		}
		_, authority, err := scheduleOperation(ctx, tx, o.ID, o.Kind, "class", class, body)
		if err != nil {
			return out, err
		}
		found := false
		for _, event := range out.Events {
			if event.ClassID == class && event.ClassRevision == revision && event.Event.OccurrenceID == occurrence {
				found = true
				if b, ok := body.(liveTeachingChange); ok {
					current := event
					current.ClassRevision = b.Request.ExpectedRevision
					r, err := s.liveEventSchedule(ctx, tx, current)
					if err != nil || r.Operation.ID != b.RequestOperationID {
						return out, live.ErrRecovery
					}
				}
				if o.Kind == "recording_alert" {
					r, err := s.liveEventSchedule(ctx, tx, event)
					if err != nil || r.Mutation.Work.Authority != authority {
						return out, live.ErrRecovery
					}
				}
			}
		}
		if !found {
			return out, live.ErrRecovery
		}
	}
	return out, nil
}

func liveOccurrenceBinding(events []liveAppliedEvent, access scheduling.ClassAccess, occurrence string) (liveAppliedEvent, error) {
	var found liveAppliedEvent
	for _, event := range events {
		if event.ClassID != access.Class.ID || event.Event.OccurrenceID != occurrence {
			continue
		}
		if event.ClassRevision == 0 || event.ClassRevision > access.Class.Revision || event.Event.MeetingID != access.ProviderMeetingID || event.Event.OwnerID != access.ProviderOwnerID || found.ClassID != "" && found.ClassRevision != event.ClassRevision {
			return liveAppliedEvent{}, live.ErrRecovery
		}
		if found.ClassID == "" || event.Event.Event == "meeting.started" {
			found = event
		}
	}
	if found.ClassID == "" || found.Event.StartedAt == nil {
		return liveAppliedEvent{}, live.ErrRecovery
	}
	return found, nil
}

func liveRecordingAlertKey(a liveRecordingAlert) string {
	return scheduleKey("recording-alert", a.Incident.ClassID, struct {
		Occurrence, Boundary, Code, Evidence string
		At                                   time.Time
	}{a.OccurrenceID, a.BoundaryID, a.Incident.Code, a.EvidenceID, a.EvidenceAt})
}
