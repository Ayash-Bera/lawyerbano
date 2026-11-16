package live

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type zoomRoundTrip func(*http.Request) (*http.Response, error)

func (f zoomRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func zoomFixture(t *testing.T, handler http.HandlerFunc) (*Zoom, *atomic.Int64) {
	t.Helper()
	var tokens atomic.Int64
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/oauth/token" {
			tokens.Add(1)
			client, secret, ok := r.BasicAuth()
			if !ok || client != "test-client" || secret != "test-secret" || r.Method != http.MethodPost {
				t.Error("wrong token authentication")
				w.WriteHeader(401)
				return
			}
			if err := r.ParseForm(); err != nil || !reflect.DeepEqual(r.PostForm, url.Values{"grant_type": {"account_credentials"}, "account_id": {"account-1"}}) {
				t.Error("wrong token grant")
				w.WriteHeader(400)
				return
			}
			_, _ = io.WriteString(w, `{"access_token":"local-access","token_type":"bearer","expires_in":3600}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer local-access" {
			t.Error("missing API authorization")
			w.WriteHeader(401)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	endpoint, _ := url.Parse(server.URL)
	transport := server.Client().Transport
	z, err := NewZoom(ZoomConfig{AccountID: "account-1", ClientID: "test-client", ClientSecret: "test-secret"}, zoomRoundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || !((r.URL.Host == "zoom.us" && r.URL.Path == "/oauth/token") || (r.URL.Host == "api.zoom.us" && strings.HasPrefix(r.URL.Path, "/v2/"))) {
			t.Error("unexpected destination")
			return nil, errors.New("unexpected destination")
		}
		deadline, ok := r.Context().Deadline()
		if !ok || time.Until(deadline) > 8*time.Second {
			t.Error("missing bounded request context")
		}
		clone := r.Clone(r.Context())
		u := *r.URL
		u.Host = endpoint.Host
		clone.URL = &u
		clone.Host = endpoint.Host
		return transport.RoundTrip(clone)
	}))
	if err != nil {
		t.Fatal(err)
	}
	return z, &tokens
}

func zoomSpec() MeetingSpec {
	return MeetingSpec{OwnerID: "owner-1", Topic: "Contract law", Correlation: "lb:class-1:operation-1", StartsAt: time.Date(2030, 2, 3, 10, 0, 0, 0, time.UTC), DurationMinutes: 120, AlternativeHosts: []string{"substitute-1"}}
}

const zoomMeetingJSON = `{"id":98765432101,"uuid":"occurrence+one==","host_id":"owner-1","topic":"Contract law","agenda":"lb:class-1:operation-1","type":2,"status":"waiting","start_time":"2030-02-03T10:00:00Z","timezone":"UTC","duration":120,"password":"private-passcode","settings":{"use_pmi":false,"join_before_host":false,"approval_type":1,"auto_recording":"cloud","alternative_hosts":"substitute-1","registrants_email_notification":false,"registrants_confirmation_email":false,"alternative_hosts_email_notification":false}}`

func TestZoomMeetingLifecycleUsesFrozenPayloadAndOneMutation(t *testing.T) {
	var methods []string
	z, tokens := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		switch r.Method {
		case http.MethodPost, http.MethodPatch:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			want := map[string]any{
				"topic": "Contract law", "agenda": "lb:class-1:operation-1", "type": float64(2), "start_time": "2030-02-03T10:00:00Z", "timezone": "UTC", "duration": float64(120),
				"settings": map[string]any{"use_pmi": false, "join_before_host": false, "approval_type": float64(1), "auto_recording": "cloud", "alternative_hosts": "substitute-1", "registrants_email_notification": false, "registrants_confirmation_email": false, "alternative_hosts_email_notification": false},
			}
			if !reflect.DeepEqual(body, want) {
				t.Error("mutation payload differs from frozen contract")
			}
			if r.Method == http.MethodPost {
				w.WriteHeader(201)
				_, _ = io.WriteString(w, zoomMeetingJSON)
			} else {
				w.WriteHeader(204)
			}
		case http.MethodGet:
			_, _ = io.WriteString(w, zoomMeetingJSON)
		case http.MethodDelete:
			if r.URL.Query().Get("cancel_meeting_reminder") != "false" || r.URL.Query().Get("schedule_for_reminder") != "false" {
				t.Error("delete reminder not suppressed")
			}
			w.WriteHeader(204)
		}
	})
	ctx := context.Background()
	got, err := z.CreateMeeting(ctx, zoomSpec())
	if err != nil || got.ID != "98765432101" || got.OwnerID != "owner-1" || got.Settings.AutoRecording == nil || *got.Settings.AutoRecording != "cloud" || got.Password != "private-passcode" || got.ObservedAt.IsZero() {
		t.Fatalf("create: snapshot binding or settings missing, error %v", err)
	}
	encoded, _ := json.Marshal(got)
	if strings.Contains(string(encoded), "private-passcode") {
		t.Fatal("password serialized")
	}
	if err := z.UpdateMeeting(ctx, got.ID, zoomSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := z.ReadMeeting(ctx, got.ID); err != nil {
		t.Fatal(err)
	}
	if err := z.DeleteMeeting(ctx, got.ID); err != nil {
		t.Fatal(err)
	}
	wantMethods := []string{"POST /v2/users/owner-1/meetings", "PATCH /v2/meetings/98765432101", "GET /v2/meetings/98765432101", "DELETE /v2/meetings/98765432101"}
	if !reflect.DeepEqual(methods, wantMethods) || tokens.Load() != 1 {
		t.Fatalf("unexpected request sequence %v, token calls %d", methods, tokens.Load())
	}
}

func TestZoomHostUsesActualAccountAndNullableNoticeSettings(t *testing.T) {
	for _, tc := range []struct {
		name, settings string
		notice, voice  *bool
	}{
		{"all", `{"feature":{"meeting_capacity":100},"recording":{"cloud_recording":true,"auto_recording":"cloud","recording_notification_for_zoom_client":{"disclaimer_to_participants":"All participants","play_voice_prompt":"All participants","ask_host_to_confirm":true}}}`, boolValue(true), boolValue(true)},
		{"guest", `{"recording":{"recording_notification_for_zoom_client":{"disclaimer_to_participants":"Guest only","play_voice_prompt":"No one"}}}`, boolValue(false), boolValue(false)},
		{"unknown", `{"recording":{"recording_disclaimer":true,"recording_notification_for_zoom_client":{"disclaimer_to_participants":"future value"}}}`, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v2/users/owner-1" {
					_, _ = io.WriteString(w, `{"id":"owner-1","account_id":"account-1","email":"HOST@example.com","type":2,"status":"active"}`)
					return
				}
				if r.URL.Path != "/v2/users/owner-1/settings" {
					t.Error("wrong settings route")
				}
				_, _ = io.WriteString(w, tc.settings)
			})
			got, err := z.ReadHost(context.Background(), "owner-1")
			if err != nil || got.UserID != "owner-1" || got.AccountID != "account-1" || !got.Active || !got.Licensed || got.Email != "host@example.com" || !reflect.DeepEqual(got.ParticipantNotice, tc.notice) || !reflect.DeepEqual(got.VoiceNotice, tc.voice) {
				t.Fatalf("host facts mismatch: %v", err)
			}
			if tc.name == "all" && (got.Capacity == nil || *got.Capacity != 100 || got.AutomaticCloudRecording == nil || !*got.AutomaticCloudRecording || got.HostConfirmation == nil || !*got.HostConfirmation) {
				t.Fatal("missing actual settings")
			}
			if tc.name != "all" && (got.CloudRecording != nil || got.AutomaticCloudRecording != nil || got.Capacity != nil) {
				t.Fatal("unknown settings replaced by defaults")
			}
		})
	}
}

func boolValue(v bool) *bool { return &v }

func TestZoomRegistrationAndOwnUserStartCredentials(t *testing.T) {
	var methods []string
	z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		switch r.URL.Path {
		case "/v2/meetings/98765432101/registrants":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			want := map[string]any{"email": "student@example.com", "first_name": "Student", "last_name": "One"}
			if !reflect.DeepEqual(body, want) {
				t.Error("registration contains unapproved fields")
			}
			w.WriteHeader(201)
			_, _ = io.WriteString(w, `{"id":98765432101,"registrant_id":"registrant-1"}`)
		case "/v2/meetings/98765432101/registrants/registrant-1":
			_, _ = io.WriteString(w, `{"id":"registrant-1","email":"STUDENT@example.com","first_name":"Student","last_name":"One","status":"approved","join_url":"https://tenant.zoom.us/w/98765432101?tk=private-token&pwd=private-password"}`)
		case "/v2/meetings/98765432101/registrants/status":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			want := map[string]any{"action": "cancel", "registrants": []any{map[string]any{"id": "registrant-1", "email": "student@example.com"}}}
			if !reflect.DeepEqual(body, want) {
				t.Error("wrong registrant status binding")
			}
			w.WriteHeader(204)
		case "/v2/users/substitute-1/token":
			if r.URL.RawQuery != "type=zak" {
				t.Error("wrong ZAK query")
			}
			_, _ = io.WriteString(w, `{"token":"private-zak"}`)
		default:
			t.Error("unexpected registration route")
			w.WriteHeader(404)
		}
	})
	ctx := context.Background()
	r, err := z.CreateRegistrant(ctx, RegistrationSpec{MeetingID: "98765432101", Email: "student@example.com", FirstName: "Student", LastName: "One"})
	if err != nil || r.Status != "pending" || r.Token != "" || r.ID != "registrant-1" || r.MeetingID != "98765432101" {
		t.Fatalf("pending registration: %v", err)
	}
	r, err = z.ReadRegistrant(ctx, "98765432101", "registrant-1")
	if err != nil || r.Status != "approved" || r.Token != "private-token" || r.Email != "student@example.com" {
		t.Fatalf("approved registration: %v", err)
	}
	if err := z.SetRegistrantStatus(ctx, "98765432101", "registrant-1", "student@example.com", "cancel"); err != nil {
		t.Fatal(err)
	}
	zak, err := z.ReadZAK(ctx, "substitute-1")
	if err != nil || zak.UserID != "substitute-1" || zak.Value != "private-zak" {
		t.Fatalf("own-user credential: %v", err)
	}
	for _, value := range []any{r, zak} {
		b, _ := json.Marshal(value)
		if strings.Contains(string(b), "private-") {
			t.Fatal("private credential serialized")
		}
	}
	if len(methods) != 4 {
		t.Fatalf("unexpected registration requests %v", methods)
	}
}

func TestZoomListsExposeOneBoundedPageAndOccurrenceBinding(t *testing.T) {
	z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page_size") != "100" {
			t.Error("wrong page size")
		}
		switch {
		case r.URL.Path == "/v2/users/owner-1/meetings":
			if r.URL.Query().Get("type") != "scheduled" || r.URL.Query().Get("next_page_token") != "page+2" {
				t.Error("changed meeting filters")
			}
			_, _ = io.WriteString(w, `{"meetings":[`+zoomMeetingJSON+`],"next_page_token":"page-3"}`)
		case strings.Contains(r.URL.Path, "/registrants"):
			if r.URL.Query().Get("status") != "pending" {
				t.Error("changed registration status")
			}
			_, _ = io.WriteString(w, `{"registrants":[{"id":"registrant-1","email":"student@example.com","status":"pending"}],"next_page_token":""}`)
		case strings.Contains(r.URL.Path, "/participants"):
			if r.URL.EscapedPath() != "/v2/report/meetings/%252Foccurrence%252F%252Fone%253D/participants" || r.URL.Query().Get("include_fields") != "registrant_id" {
				t.Error("wrong occurrence encoding or report endpoint")
			}
			_, _ = io.WriteString(w, `{"participants":[{"user_id":"42","id":"user-1","registrant_id":"registrant-1","participant_user_id":"participant-1","user_email":"student@example.com","join_time":"2030-02-03T10:00:00Z","leave_time":"2030-02-03T11:00:00Z"},{"user_id":"43","user_email":"","join_time":null,"leave_time":null}],"next_page_token":""}`)
		default:
			t.Error("unexpected list route")
		}
	})
	ctx := context.Background()
	mp, err := z.ListMeetings(ctx, "owner-1", "page+2")
	if err != nil || len(mp.Meetings) != 1 || mp.Terminal || mp.NextPageToken != "page-3" {
		t.Fatalf("meeting page: %v", err)
	}
	rp, err := z.ListRegistrants(ctx, "98765432101", "pending", "")
	if err != nil || len(rp.Registrants) != 1 || !rp.Terminal || rp.Registrants[0].MeetingID != "98765432101" {
		t.Fatalf("registrant page: %v", err)
	}
	pp, err := z.ReadParticipants(ctx, "/occurrence//one=", "")
	if err != nil || len(pp.Participants) != 2 || !pp.Terminal || pp.Participants[0].OccurrenceID != "/occurrence//one=" || pp.Participants[0].RegistrantID != "registrant-1" || pp.Participants[0].JoinedAt == nil || pp.Participants[1].JoinedAt != nil {
		t.Fatalf("participant evidence: %v", err)
	}
}

func TestZoomMutationErrorsAreUnknownWithoutRetryOrSensitiveErrors(t *testing.T) {
	for _, status := range []int{400, 401, 409, 429, 500, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int64
			z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "999999999")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"code":3001,"message":"private-marker-value https://tenant.zoom.us/?tk=private-token"}`)
			})
			_, err := z.CreateMeeting(context.Background(), zoomSpec())
			var pe *ProviderError
			if !errors.As(err, &pe) || !errors.Is(err, ErrProviderUncertain) || pe.HTTPStatus != status || pe.ProviderCode != 3001 || !pe.OutcomeUnknown || pe.RetryableRead || pe.RetryAfter != time.Hour || strings.Contains(err.Error(), "private-") || calls.Load() != 1 {
				t.Fatalf("unsafe or unclassified mutation error %v, calls %d", err, calls.Load())
			}
		})
	}
}

func TestZoomCancellationAndConcurrentCalls(t *testing.T) {
	var calls atomic.Int64
	z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); _, _ = io.WriteString(w, zoomMeetingJSON) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := z.CreateMeeting(ctx, zoomSpec()); !errors.Is(err, context.Canceled) || calls.Load() != 0 {
		t.Fatalf("canceled dispatch: %v", err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if _, err := z.ReadMeeting(context.Background(), "98765432101"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 12 {
		t.Fatalf("concurrent request count %d", calls.Load())
	}
}
