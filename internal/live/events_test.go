package live

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func eventReceipt(kind, object string) WebhookReceipt {
	raw := []byte(`{"event":"` + kind + `","event_ts":1794916800123,"download_token":"private-download-token","payload":{"account_id":"owned-account","object":` + object + `}}`)
	return WebhookReceipt{ID: uuid.NewString(), AccountID: "owned-account", Event: kind, EventAt: time.UnixMilli(1794916800123).UTC(), SignatureAt: time.Unix(1794916801, 0).UTC(), ReceivedAt: time.Unix(1794916802, 0).UTC(), Digest: sha256.Sum256(raw), Raw: raw}
}

const eventObject = `{"id":98765432101,"uuid":"a/meeting+occurrence==","host_id":"original-owner","type":2,"start_time":"2026-11-17T12:00:00Z"`

func TestNormalizeWebhookMeetingAndRecording(t *testing.T) {
	for _, kind := range []string{"meeting.started", "meeting.ended", "recording.started", "recording.paused", "recording.resumed", "recording.stopped", "recording.completed"} {
		t.Run(kind, func(t *testing.T) {
			object := eventObject + `,"end_time":"2026-11-17T14:00:00Z","recording_files":[{"id":"file-two","download_url":"https://private.invalid/token"},{"id":"file-one"}]}`
			r := eventReceipt(kind, object)
			v, err := NormalizeWebhook(r)
			if err != nil || !v.Supported || v.ReceiptID != r.ID || v.Event != kind || v.AccountID != r.AccountID || v.MeetingID != "98765432101" || v.OccurrenceID != "a/meeting+occurrence==" || v.OwnerID != "original-owner" || !v.EventAt.Equal(r.EventAt) {
				t.Fatalf("normalization: %#v %v", v, err)
			}
			if v.StartedAt == nil || v.StartedAt.Format(time.RFC3339) != "2026-11-17T12:00:00Z" {
				t.Fatal("original start missing")
			}
			if kind == "meeting.ended" && (v.EndedAt == nil || v.EndedAt.Format(time.RFC3339) != "2026-11-17T14:00:00Z") {
				t.Fatal("actual end missing")
			}
			if kind == "recording.completed" && !reflect.DeepEqual(v.RecordingFileIDs, []string{"file-two", "file-one"}) {
				t.Fatal("file identities changed")
			}
			encoded, _ := json.Marshal(v)
			if strings.Contains(string(encoded), "private") || strings.Contains(string(encoded), "download") {
				t.Fatal("credential or private URL projected")
			}
		})
	}
	stringID := strings.Replace(eventObject, `98765432101`, `"98765432101"`, 1)
	v, err := NormalizeWebhook(eventReceipt("meeting.started", stringID+`}`))
	if err != nil || v.MeetingID != "98765432101" {
		t.Fatalf("documented string ID: %v", err)
	}
}

func TestNormalizeWebhookParticipantIdentity(t *testing.T) {
	for _, kind := range []string{"meeting.participant_joined", "meeting.participant_left"} {
		t.Run(kind, func(t *testing.T) {
			r := eventReceipt(kind, eventObject+`,"participant":{"user_id":"16778240","participant_uuid":"connection-uuid","registrant_id":"managed-registrant","participant_user_id":"staff-provider-id","join_time":"2026-11-17T12:00:00Z","leave_time":"2026-11-17T12:01:00Z","email":"untrusted@example.com","user_name":"untrusted","id":"deprecated"}}`)
			v, err := NormalizeWebhook(r)
			if err != nil || v.Participant == nil {
				t.Fatalf("participant: %v", err)
			}
			p := v.Participant
			if p.UUID != "connection-uuid" || p.ConnectionID != "16778240" || p.RegistrantID != "managed-registrant" || p.ProviderUserID != "staff-provider-id" || p.JoinedAt == nil || p.LeftAt == nil {
				t.Fatalf("binding changed: %#v", p)
			}
			r = eventReceipt(kind, eventObject+`,"participant":{"user_id":"16778240","email":"learner@example.com","user_name":"Learner"}}`)
			v, err = NormalizeWebhook(r)
			if err != nil || v.Participant == nil || v.Participant.UUID != "" || v.Participant.RegistrantID != "" || v.Participant.ProviderUserID != "" {
				t.Fatalf("guest identity invented: %#v %v", v, err)
			}
			encoded, _ := json.Marshal(v)
			if strings.Contains(string(encoded), "learner@example") || strings.Contains(string(encoded), "Learner") {
				t.Fatal("display identity retained as binding")
			}
		})
	}
}

func TestNormalizeWebhookRejectsInconsistentEvidence(t *testing.T) {
	base := eventReceipt("meeting.started", eventObject+`}`)
	for name, change := range map[string]func(*WebhookReceipt){
		"digest":                func(r *WebhookReceipt) { r.Digest[0] ^= 1 },
		"event":                 func(r *WebhookReceipt) { r.Event = "meeting.ended" },
		"account":               func(r *WebhookReceipt) { r.AccountID = "foreign-account" },
		"time":                  func(r *WebhookReceipt) { r.EventAt = r.EventAt.Add(time.Millisecond) },
		"receipt":               func(r *WebhookReceipt) { r.ID = "opaque" },
		"missing received time": func(r *WebhookReceipt) { r.ReceivedAt = time.Time{} },
	} {
		t.Run(name, func(t *testing.T) {
			r := base
			change(&r)
			v, err := NormalizeWebhook(r)
			if !errors.Is(err, ErrValidation) || !reflect.DeepEqual(v, ProviderEvent{}) {
				t.Fatalf("accepted mismatch: %#v %v", v, err)
			}
		})
	}
	for name, object := range map[string]string{
		"missing occurrence":                `{"id":98765432101,"host_id":"owner","start_time":"2026-11-17T12:00:00Z","type":2}`,
		"missing owner":                     `{"id":98765432101,"uuid":"occurrence","start_time":"2026-11-17T12:00:00Z","type":2}`,
		"meeting float":                     strings.Replace(eventObject, `98765432101`, `98765432101.0`, 1) + `}`,
		"meeting exponent":                  strings.Replace(eventObject, `98765432101`, `9.8765432101e10`, 1) + `}`,
		"different meeting kind":            strings.Replace(eventObject, `"type":2`, `"type":8`, 1) + `}`,
		"duplicate decoded key":             eventObject + `,"\u0075uid":"foreign"}`,
		"invalid clock":                     strings.Replace(eventObject, `2026-11-17T12:00:00Z`, `tomorrow`, 1) + `}`,
		"case alias cannot replace binding": strings.Replace(eventObject, `"host_id"`, `"HOST_ID"`, 1) + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			v, err := NormalizeWebhook(eventReceipt("meeting.started", object))
			if !errors.Is(err, ErrValidation) || !reflect.DeepEqual(v, ProviderEvent{}) {
				t.Fatalf("accepted invalid object: %#v %v", v, err)
			}
		})
	}
	for name, r := range map[string]WebhookReceipt{
		"end missing":            eventReceipt("meeting.ended", eventObject+`}`),
		"end before start":       eventReceipt("meeting.ended", eventObject+`,"end_time":"2026-11-17T11:59:59Z"}`),
		"participant missing":    eventReceipt("meeting.participant_joined", eventObject+`}`),
		"participant null":       eventReceipt("meeting.participant_joined", eventObject+`,"participant":null}`),
		"participant wrong type": eventReceipt("meeting.participant_joined", eventObject+`,"participant":{"registrant_id":7}}`),
		"files missing":          eventReceipt("recording.completed", eventObject+`}`),
		"files empty":            eventReceipt("recording.completed", eventObject+`,"recording_files":[]}`),
		"duplicate files":        eventReceipt("recording.completed", eventObject+`,"recording_files":[{"id":"same"},{"id":"same"}]}`),
		"invalid file":           eventReceipt("recording.completed", eventObject+`,"recording_files":[{"id":"first"},{}]}`),
	} {
		t.Run(name, func(t *testing.T) {
			v, err := NormalizeWebhook(r)
			if !errors.Is(err, ErrValidation) || !reflect.DeepEqual(v, ProviderEvent{}) {
				t.Fatalf("partial output: %#v %v", v, err)
			}
		})
	}
}

func TestNormalizeWebhookUnknownAndReceiptBounds(t *testing.T) {
	r := eventReceipt("future.authenticated_event", `{"unknown":"private"}`)
	v, err := NormalizeWebhook(r)
	if err != nil || v.Supported || v.Event != r.Event || v.ReceiptID != r.ID || v.MeetingID != "" || v.Participant != nil {
		t.Fatalf("unknown event: %#v %v", v, err)
	}
	raw := []byte(`{"event":"endpoint.url_validation","event_ts":1794916800123,"payload":{"plainToken":"private-challenge"}}`)
	r.Event = "endpoint.url_validation"
	r.Raw = raw
	r.Digest = sha256.Sum256(raw)
	v, err = NormalizeWebhook(r)
	if err != nil || v.Supported || v.Event != "endpoint.url_validation" {
		t.Fatalf("challenge: %#v %v", v, err)
	}
	files := make([]map[string]string, 257)
	for i := range files {
		files[i] = map[string]string{"id": uuid.NewString()}
	}
	encoded, _ := json.Marshal(files)
	for _, count := range []int{256, 257} {
		encoded, _ = json.Marshal(files[:count])
		v, err = NormalizeWebhook(eventReceipt("recording.completed", eventObject+`,"recording_files":`+string(encoded)+`}`))
		if count == 256 && (err != nil || len(v.RecordingFileIDs) != 256) {
			t.Fatalf("boundary: %v", err)
		}
		if count == 257 && (!errors.Is(err, ErrValidation) || !reflect.DeepEqual(v, ProviderEvent{})) {
			t.Fatal("file budget bypassed")
		}
	}
	r = eventReceipt("meeting.started", eventObject+`,"extra":"`+strings.Repeat("x", 1<<20)+`"}`)
	if v, err = NormalizeWebhook(r); !errors.Is(err, ErrValidation) || !reflect.DeepEqual(v, ProviderEvent{}) {
		t.Fatal("body budget bypassed")
	}
}
