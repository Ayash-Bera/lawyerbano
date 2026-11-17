package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/jackc/pgx/v5"
)

type liveAppliedEvent struct {
	ClassID       string
	ClassRevision uint64
	Event         live.ProviderEvent
}

type liveSessionState struct {
	OccurrenceID       string
	StartedAt, EndedAt *time.Time
}

func liveSessionProjection(events []liveAppliedEvent, access scheduling.ClassAccess, now time.Time) (liveSessionState, error) {
	type occurrence struct {
		state     liveSessionState
		revision  uint64
		meetingID string
		ownerID   string
	}
	states := map[string]occurrence{}
	for _, application := range events {
		e := application.Event
		if application.ClassID != access.Class.ID {
			continue
		}
		if application.ClassRevision == 0 || application.ClassRevision > access.Class.Revision || !e.Supported || e.OccurrenceID == "" || e.EventAt.IsZero() || e.EventAt.After(now) {
			return liveSessionState{}, live.ErrRecovery
		}
		if application.ClassRevision == access.Class.Revision && (e.MeetingID != access.ProviderMeetingID || e.OwnerID != access.ProviderOwnerID) {
			return liveSessionState{}, live.ErrRecovery
		}
		if e.Event != "meeting.started" && e.Event != "meeting.ended" {
			continue
		}
		if e.StartedAt == nil || e.StartedAt.IsZero() || e.StartedAt.After(e.EventAt) || e.Event == "meeting.ended" && (e.EndedAt == nil || e.EndedAt.Before(*e.StartedAt) || e.EndedAt.After(e.EventAt)) {
			return liveSessionState{}, live.ErrRecovery
		}
		old, found := states[e.OccurrenceID]
		if found && (old.revision != application.ClassRevision || old.meetingID != e.MeetingID || old.ownerID != e.OwnerID || !old.state.StartedAt.Equal(*e.StartedAt)) {
			return liveSessionState{}, live.ErrRecovery
		}
		old.revision, old.state.OccurrenceID, old.state.StartedAt = application.ClassRevision, e.OccurrenceID, e.StartedAt
		old.meetingID, old.ownerID = e.MeetingID, e.OwnerID
		if e.EndedAt != nil {
			if old.state.EndedAt != nil && !old.state.EndedAt.Equal(*e.EndedAt) {
				return liveSessionState{}, live.ErrRecovery
			}
			old.state.EndedAt = e.EndedAt
		}
		states[e.OccurrenceID] = old
	}
	var out liveSessionState
	active := 0
	for _, item := range states {
		if item.state.EndedAt == nil {
			active++
			if item.meetingID != access.ProviderMeetingID || item.ownerID != access.ProviderOwnerID || active > 1 {
				return liveSessionState{}, live.ErrRecovery
			}
			out = item.state
		}
	}
	for _, item := range states {
		if item.state.EndedAt == nil {
			continue
		}
		if active > 0 {
			if item.state.EndedAt.After(*out.StartedAt) {
				return liveSessionState{}, live.ErrRecovery
			}
			continue
		}
		if item.meetingID == access.ProviderMeetingID && item.ownerID == access.ProviderOwnerID && (out.EndedAt == nil || item.state.EndedAt.After(*out.EndedAt)) {
			out = item.state
		}
	}
	return out, nil
}

func liveWindowAllows(access scheduling.ClassAccess, state liveSessionState, purpose string, now time.Time) bool {
	if now.IsZero() || access.Class.State != scheduling.Scheduled || access.Class.OperationStatus != "confirmed" || state.EndedAt != nil {
		return false
	}
	early := live.StudentEarlyEntry
	if purpose == "start" {
		early = scheduling.PrepareWindow
	} else if purpose != "join" {
		return false
	}
	if now.Before(access.Class.StartsAt.Add(-early)) {
		return false
	}
	return state.StartedAt != nil && !state.StartedAt.After(now) || now.Before(access.Class.EndsAt)
}

// The caller verifies live history and holds its guards before reading applied evidence.
func (s *LiveStore) liveSessionAt(ctx context.Context, tx pgx.Tx, access scheduling.ClassAccess) (liveSessionState, error) {
	rows, err := tx.Query(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE kind='webhook_apply' ORDER BY id LIMIT 501")
	if err != nil {
		return liveSessionState{}, err
	}
	var events []liveAppliedEvent
	for rows.Next() {
		o, e := scanLive(rows)
		if e != nil {
			rows.Close()
			return liveSessionState{}, e
		}
		if o.State != "confirmed" {
			rows.Close()
			return liveSessionState{}, live.ErrRecovery
		}
		data, e := decodeLive(o)
		if e != nil {
			if liveCode(e) != "" {
				continue
			}
			rows.Close()
			return liveSessionState{}, live.ErrRecovery
		}
		var application liveAppliedEvent
		var intent liveIntent
		if json.Unmarshal(data, &application) != nil || json.Unmarshal(o.Intent, &intent) != nil ||
			!canonicalID(application.ClassID) || application.ClassRevision == 0 || !canonicalID(application.Event.ReceiptID) ||
			o.ResourceKind != "webhook" || o.ResourceID != application.Event.ReceiptID || application.Event.AccountID != s.options.ProviderAccountID ||
			string(intent.Request) != string(data) {
			rows.Close()
			return liveSessionState{}, live.ErrRecovery
		}
		events = append(events, application)
		if len(events) > 500 {
			rows.Close()
			return liveSessionState{}, live.ErrRecovery
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return liveSessionState{}, err
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return liveSessionState{}, err
	}
	return liveSessionProjection(events, access, now)
}
