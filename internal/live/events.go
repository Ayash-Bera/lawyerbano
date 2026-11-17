package live

import (
	"crypto/sha256"
	"time"

	"github.com/google/uuid"
)

// Provider identity remains unresolved until matched to a persisted registration.
type EventParticipant struct {
	UUID, ConnectionID, RegistrantID, ProviderUserID string
	JoinedAt, LeftAt                                 *time.Time
}

type ProviderEvent struct {
	ReceiptID, Event, AccountID, MeetingID, OccurrenceID, OwnerID string
	Supported                                                     bool
	EventAt                                                       time.Time
	StartedAt, EndedAt                                            *time.Time
	Participant                                                   *EventParticipant
	RecordingFileIDs                                              []string
}

func NormalizeWebhook(receipt WebhookReceipt) (ProviderEvent, error) {
	out, err := normalizeWebhook(receipt)
	if err != nil {
		return ProviderEvent{}, ErrValidation
	}
	return out, nil
}

func normalizeWebhook(r WebhookReceipt) (ProviderEvent, error) {
	id, err := uuid.Parse(r.ID)
	if err != nil || id == uuid.Nil || id.String() != r.ID || !zoomOpaque(r.AccountID, 128, false) ||
		!eventClock(r.EventAt) || !eventClock(r.SignatureAt) || !eventClock(r.ReceivedAt) || sha256.Sum256(r.Raw) != r.Digest {
		return ProviderEvent{}, ErrValidation
	}
	values, err := zoomJSON(r.Raw)
	if err != nil {
		return ProviderEvent{}, err
	}
	f := zoomFields{values: values}
	kind := f.text("event", 128, true)
	millis := f.integer("event_ts", true, 1, 253402300799999)
	payload := f.object("payload")
	if f.err != nil || payload == nil || kind != r.Event || !zoomOpaque(kind, 128, false) || millis == nil || !time.UnixMilli(int64(*millis)).Equal(r.EventAt) {
		return ProviderEvent{}, ErrValidation
	}
	out := ProviderEvent{ReceiptID: r.ID, Event: kind, AccountID: r.AccountID, EventAt: r.EventAt.UTC()}
	p := zoomFields{values: payload}
	if kind == "endpoint.url_validation" {
		if token := p.text("plainToken", 1024, true); p.err != nil || !credentialText(token, 1024) {
			return out, ErrValidation
		}
		return out, nil
	}
	account := p.text("account_id", 128, true)
	object := p.object("object")
	if p.err != nil || account != r.AccountID || object == nil {
		return out, ErrValidation
	}
	switch kind {
	case "meeting.started", "meeting.ended", "meeting.participant_joined", "meeting.participant_left",
		"recording.started", "recording.paused", "recording.resumed", "recording.stopped", "recording.completed":
		out.Supported = true
	default:
		return out, nil
	}
	f = zoomFields{values: object}
	out.MeetingID = f.decimalID("id")
	out.OccurrenceID = f.text("uuid", 128, true)
	out.OwnerID = f.text("host_id", 128, true)
	meetingType := f.integer("type", true, 2, 2)
	participantEvent := kind == "meeting.participant_joined" || kind == "meeting.participant_left"
	out.StartedAt = f.timestamp("start_time", !participantEvent)
	if kind == "meeting.ended" {
		out.EndedAt = f.timestamp("end_time", true)
	}
	if f.err != nil || meetingType == nil || !meetingNumber(out.MeetingID) || !zoomOccurrence(out.OccurrenceID) || !zoomID(out.OwnerID) ||
		out.StartedAt != nil && !eventClock(*out.StartedAt) || out.EndedAt != nil && !eventClock(*out.EndedAt) ||
		out.StartedAt != nil && out.EndedAt != nil && out.EndedAt.Before(*out.StartedAt) {
		return out, ErrValidation
	}
	if participantEvent {
		fields := f.object("participant")
		if f.err != nil || fields == nil {
			return out, ErrValidation
		}
		out.Participant, err = eventParticipant(fields)
		if err != nil {
			return out, err
		}
	}
	if kind == "recording.completed" {
		files, ok := object["recording_files"].([]any)
		if !ok || len(files) == 0 || len(files) > 256 {
			return out, ErrValidation
		}
		seen := make(map[string]bool, len(files))
		out.RecordingFileIDs = make([]string, 0, len(files))
		for _, file := range files {
			fields, ok := file.(map[string]any)
			if !ok {
				return out, ErrValidation
			}
			f := zoomFields{values: fields}
			id := f.text("id", 256, true)
			if f.err != nil || !zoomOpaque(id, 256, false) || seen[id] {
				return out, ErrValidation
			}
			seen[id] = true
			out.RecordingFileIDs = append(out.RecordingFileIDs, id)
		}
	}
	return out, nil
}

func eventParticipant(fields map[string]any) (*EventParticipant, error) {
	f := zoomFields{values: fields}
	p := &EventParticipant{UUID: f.text("participant_uuid", 128, false), ConnectionID: f.text("user_id", 128, false),
		RegistrantID: f.text("registrant_id", 128, false), ProviderUserID: f.text("participant_user_id", 128, false),
		JoinedAt: f.timestamp("join_time", false), LeftAt: f.timestamp("leave_time", false)}
	for _, value := range []string{p.UUID, p.ConnectionID, p.RegistrantID, p.ProviderUserID} {
		if !zoomOpaque(value, 128, true) {
			return nil, ErrValidation
		}
	}
	if f.err != nil || p.JoinedAt != nil && !eventClock(*p.JoinedAt) || p.LeftAt != nil && !eventClock(*p.LeftAt) ||
		p.JoinedAt != nil && p.LeftAt != nil && p.LeftAt.Before(*p.JoinedAt) {
		return nil, ErrValidation
	}
	return p, nil
}

func eventClock(at time.Time) bool {
	return !at.IsZero() && at.Unix() > 0 && at.UTC().Year() >= 1970 && at.UTC().Year() <= 9999
}
