package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

const (
	zoomBodyLimit = 1 << 20
	zoomTimeout   = 8 * time.Second
)

type ZoomConfig struct{ AccountID, ClientID, ClientSecret string }

type Zoom struct {
	config ZoomConfig
	client *http.Client
	mu     sync.Mutex
	token  *oauth2.Token
}

var _ Provider = (*Zoom)(nil)

func NewZoom(config ZoomConfig, transport http.RoundTripper) (*Zoom, error) {
	if !zoomID(config.AccountID) || !zoomSecret(config.ClientID, 256) || !zoomSecret(config.ClientSecret, 1024) {
		return nil, ErrValidation
	}
	if transport == nil {
		base, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			return nil, ErrValidation
		}
		clone := base.Clone()
		clone.DialContext = (&net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second}).DialContext
		clone.TLSHandshakeTimeout = 4 * time.Second
		clone.ResponseHeaderTimeout = 4 * time.Second
		transport = clone
	}
	return &Zoom{config: config, client: &http.Client{Transport: zoomBoundedTransport{transport}, Timeout: zoomTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

type zoomBoundedTransport struct{ base http.RoundTripper }

func (t zoomBoundedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return nil, &ProviderError{RetryableRead: true}
	}
	if resp == nil || resp.Body == nil {
		return nil, &ProviderError{}
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, zoomBodyLimit+1))
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil || len(body) > zoomBodyLimit {
		return nil, zoomFailure(resp.StatusCode, resp.Header, nil, false, true)
	}
	if r.URL.Host == "zoom.us" && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if resp.StatusCode != http.StatusOK {
			return nil, &ProviderError{HTTPStatus: resp.StatusCode}
		}
		if err := zoomTokenEvidence(body); err != nil {
			return nil, &ProviderError{HTTPStatus: http.StatusOK}
		}
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	return resp, nil
}

func (z *Zoom) begin(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if ctx == nil {
		return nil, nil, ErrValidation
	}
	if z == nil || z.client == nil {
		return nil, nil, ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, errors.Join(err, &ProviderError{})
	}
	bounded, cancel := context.WithTimeout(ctx, zoomTimeout)
	return bounded, cancel, nil
}

func (z *Zoom) accessToken(ctx context.Context) (string, error) {
	z.mu.Lock()
	cached := z.token
	z.mu.Unlock()
	if cached.Valid() {
		return cached.AccessToken, nil
	}
	conf := clientcredentials.Config{ClientID: z.config.ClientID, ClientSecret: z.config.ClientSecret, TokenURL: "https://zoom.us/oauth/token", AuthStyle: oauth2.AuthStyleInHeader, EndpointParams: url.Values{"grant_type": {"account_credentials"}, "account_id": {z.config.AccountID}}}
	token, err := conf.Token(context.WithValue(ctx, oauth2.HTTPClient, z.client))
	if err != nil {
		var remote *oauth2.RetrieveError
		var bounded *ProviderError
		failure := &ProviderError{RetryableRead: true}
		if errors.As(err, &remote) && remote.Response != nil {
			failure = zoomFailure(remote.Response.StatusCode, remote.Response.Header, remote.Body, false, false)
		} else if errors.As(err, &bounded) {
			failure = bounded
		}
		return "", zoomContextError(ctx, failure)
	}
	if ctx.Err() != nil {
		return "", zoomContextError(ctx, &ProviderError{})
	}
	if token == nil || !token.Valid() || token.Expiry.IsZero() || !zoomSecret(token.AccessToken, 8192) || !strings.EqualFold(token.TokenType, "bearer") || token.RefreshToken != "" {
		return "", &ProviderError{HTTPStatus: 200}
	}
	z.mu.Lock()
	z.token = token
	z.mu.Unlock()
	return token.AccessToken, nil
}

func zoomContextError(ctx context.Context, failure *ProviderError) error {
	if err := ctx.Err(); err != nil {
		return errors.Join(err, failure)
	}
	return failure
}

func zoomFailure(status int, header http.Header, body []byte, mutation, network bool) *ProviderError {
	failure := &ProviderError{HTTPStatus: status, OutcomeUnknown: mutation, RetryableRead: !mutation && (network || status == 429 || status >= 500)}
	if fields, err := zoomJSON(body); err == nil {
		if number, ok := fields["code"].(json.Number); ok {
			if n, err := strconv.ParseInt(string(number), 10, 32); err == nil && n >= 0 {
				failure.ProviderCode = int(n)
			}
		}
	}
	if seconds, err := strconv.ParseInt(header.Get("Retry-After"), 10, 64); err == nil && seconds > 0 {
		failure.RetryAfter = time.Duration(min(seconds, 3600)) * time.Second
	} else if at, err := http.ParseTime(header.Get("Retry-After")); err == nil {
		failure.RetryAfter = min(max(time.Until(at), 0), time.Hour)
	}
	return failure
}

func (z *Zoom) request(ctx context.Context, method, path string, query url.Values, body any, want int) (map[string]any, error) {
	mutation := method != http.MethodGet
	token, err := z.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, zoomContextError(ctx, &ProviderError{})
	}
	var encoded []byte
	if body != nil {
		encoded, err = json.Marshal(body)
		if err != nil || len(encoded) > zoomBodyLimit {
			return nil, ErrValidation
		}
	}
	target := "https://api.zoom.us/v2" + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(encoded))
	if err != nil {
		return nil, ErrValidation
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := z.client.Do(req)
	if err != nil {
		failure := &ProviderError{OutcomeUnknown: mutation, RetryableRead: !mutation}
		var bounded *ProviderError
		if errors.As(err, &bounded) {
			*failure = *bounded
			failure.OutcomeUnknown = mutation
			failure.RetryableRead = !mutation && bounded.RetryableRead
		}
		return nil, zoomContextError(ctx, failure)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || ctx.Err() != nil {
		return nil, zoomContextError(ctx, zoomFailure(resp.StatusCode, resp.Header, nil, mutation, true))
	}
	if resp.StatusCode != want {
		failure := zoomFailure(resp.StatusCode, resp.Header, raw, mutation, false)
		if resp.StatusCode == 401 || failure.ProviderCode == 124 {
			z.mu.Lock()
			if z.token != nil && z.token.AccessToken == token {
				z.token = nil
			}
			z.mu.Unlock()
		}
		return nil, failure
	}
	if want == http.StatusNoContent {
		if len(raw) != 0 {
			return nil, zoomFailure(want, nil, nil, mutation, false)
		}
		return nil, nil
	}
	fields, err := zoomJSON(raw)
	if err != nil {
		return nil, zoomFailure(want, nil, nil, mutation, false)
	}
	if ctx.Err() != nil {
		return nil, zoomContextError(ctx, zoomFailure(want, nil, nil, mutation, false))
	}
	return fields, nil
}

func zoomInvalidEvidence(mutation bool, status int) error {
	return &ProviderError{OutcomeUnknown: mutation, HTTPStatus: status}
}

func (z *Zoom) ReadHost(ctx context.Context, userID string) (HostFacts, error) {
	if !zoomID(userID) {
		return HostFacts{}, ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return HostFacts{}, err
	}
	defer cancel()
	profile, err := z.request(ctx, http.MethodGet, "/users/"+userID, nil, nil, 200)
	if err != nil {
		return HostFacts{}, err
	}
	facts, err := zoomHost(profile, userID, z.config.AccountID)
	if err != nil {
		return HostFacts{}, zoomInvalidEvidence(false, 200)
	}
	settings, err := z.request(ctx, http.MethodGet, "/users/"+userID+"/settings", nil, nil, 200)
	if err != nil {
		return HostFacts{}, err
	}
	if err := zoomHostSettings(&facts, settings); err != nil {
		return HostFacts{}, zoomInvalidEvidence(false, 200)
	}
	facts.ObservedAt = time.Now().UTC()
	return facts, nil
}

func zoomMeetingPayload(spec MeetingSpec) (map[string]any, error) {
	if !zoomID(spec.OwnerID) || !zoomText(spec.Topic, 200, false) || !zoomOpaque(spec.Correlation, 200, false) || spec.StartsAt.IsZero() || spec.StartsAt.Location() != time.UTC || spec.StartsAt.Second() != 0 || spec.StartsAt.Nanosecond() != 0 || spec.StartsAt.Year() < 1 || spec.StartsAt.Year() > 9999 || spec.DurationMinutes < 1 || spec.DurationMinutes > 480 || len(spec.AlternativeHosts) > 2 {
		return nil, ErrValidation
	}
	seen := map[string]bool{spec.OwnerID: true}
	for _, id := range spec.AlternativeHosts {
		if !zoomID(id) || seen[id] {
			return nil, ErrValidation
		}
		seen[id] = true
	}
	return map[string]any{"type": 2, "topic": spec.Topic, "agenda": spec.Correlation, "start_time": spec.StartsAt.Format(time.RFC3339), "timezone": "UTC", "duration": spec.DurationMinutes, "settings": map[string]any{"use_pmi": false, "join_before_host": false, "approval_type": 1, "auto_recording": "cloud", "alternative_hosts": strings.Join(spec.AlternativeHosts, ";"), "registrants_email_notification": false, "registrants_confirmation_email": false, "alternative_hosts_email_notification": false}}, nil
}

func (z *Zoom) CreateMeeting(ctx context.Context, spec MeetingSpec) (MeetingSnapshot, error) {
	body, err := zoomMeetingPayload(spec)
	if err != nil {
		return MeetingSnapshot{}, err
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return MeetingSnapshot{}, err
	}
	defer cancel()
	fields, err := z.request(ctx, http.MethodPost, "/users/"+spec.OwnerID+"/meetings", nil, body, 201)
	if err != nil {
		return MeetingSnapshot{}, err
	}
	meeting, err := zoomMeeting(fields)
	if err != nil || meeting.OwnerID != spec.OwnerID || meeting.Type != 2 || meeting.Correlation != spec.Correlation || meeting.Topic != spec.Topic || !meeting.StartsAt.Equal(spec.StartsAt) || meeting.DurationMinutes != spec.DurationMinutes {
		return MeetingSnapshot{}, zoomInvalidEvidence(true, 201)
	}
	return meeting, nil
}

func (z *Zoom) UpdateMeeting(ctx context.Context, id string, spec MeetingSpec) error {
	if !zoomMeetingID(id) {
		return ErrValidation
	}
	body, err := zoomMeetingPayload(spec)
	if err != nil {
		return err
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	_, err = z.request(ctx, http.MethodPatch, "/meetings/"+id, nil, body, 204)
	return err
}

func (z *Zoom) DeleteMeeting(ctx context.Context, id string) error {
	if !zoomMeetingID(id) {
		return ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	_, err = z.request(ctx, http.MethodDelete, "/meetings/"+id, url.Values{"cancel_meeting_reminder": {"false"}, "schedule_for_reminder": {"false"}}, nil, 204)
	return err
}

func (z *Zoom) ReadMeeting(ctx context.Context, id string) (MeetingSnapshot, error) {
	if !zoomMeetingID(id) {
		return MeetingSnapshot{}, ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return MeetingSnapshot{}, err
	}
	defer cancel()
	fields, err := z.request(ctx, http.MethodGet, "/meetings/"+id, nil, nil, 200)
	if err != nil {
		return MeetingSnapshot{}, err
	}
	meeting, err := zoomMeeting(fields)
	if err != nil || meeting.ID != id {
		return MeetingSnapshot{}, zoomInvalidEvidence(false, 200)
	}
	return meeting, nil
}

func zoomPageQuery(token string) url.Values {
	q := url.Values{"page_size": {"100"}}
	if token != "" {
		q.Set("next_page_token", token)
	}
	return q
}

func (z *Zoom) ListMeetings(ctx context.Context, ownerID, token string) (MeetingPage, error) {
	if !zoomID(ownerID) || !zoomOpaque(token, 4096, true) {
		return MeetingPage{}, ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return MeetingPage{}, err
	}
	defer cancel()
	query := zoomPageQuery(token)
	query.Set("type", "scheduled")
	fields, err := z.request(ctx, http.MethodGet, "/users/"+ownerID+"/meetings", query, nil, 200)
	if err != nil {
		return MeetingPage{}, err
	}
	items, next, err := zoomPage(fields, "meetings", token)
	if err != nil {
		return MeetingPage{}, zoomInvalidEvidence(false, 200)
	}
	page := MeetingPage{Meetings: []MeetingSnapshot{}, NextPageToken: next, Terminal: next == ""}
	seen := make(map[string]bool)
	for _, item := range items {
		meeting, err := zoomMeeting(item)
		if err != nil || meeting.OwnerID != ownerID || seen[meeting.ID] {
			return MeetingPage{}, zoomInvalidEvidence(false, 200)
		}
		seen[meeting.ID] = true
		page.Meetings = append(page.Meetings, meeting)
	}
	return page, nil
}

func (z *Zoom) CreateRegistrant(ctx context.Context, spec RegistrationSpec) (Registrant, error) {
	email, valid := zoomEmail(spec.Email)
	if !zoomMeetingID(spec.MeetingID) || !valid || !zoomText(spec.FirstName, 64, false) || !zoomText(spec.LastName, 64, true) {
		return Registrant{}, ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return Registrant{}, err
	}
	defer cancel()
	body := map[string]string{"email": email, "first_name": spec.FirstName, "last_name": spec.LastName}
	fields, err := z.request(ctx, http.MethodPost, "/meetings/"+spec.MeetingID+"/registrants", nil, body, 201)
	if err != nil {
		return Registrant{}, err
	}
	f := zoomFields{values: fields}
	id, meeting := f.text("registrant_id", 128, true), f.decimalID("id")
	if f.err != nil || !zoomID(id) || meeting != spec.MeetingID {
		return Registrant{}, zoomInvalidEvidence(true, 201)
	}
	if supplied, ok := fields["email"]; ok {
		text, ok := supplied.(string)
		normalized, valid := zoomEmail(text)
		if !ok || !valid || normalized != email {
			return Registrant{}, zoomInvalidEvidence(true, 201)
		}
	}
	if status, ok := fields["status"]; ok && status != "pending" {
		return Registrant{}, zoomInvalidEvidence(true, 201)
	}
	// Manual creation is not approved evidence, even if a response contains a URL.
	return Registrant{MeetingID: spec.MeetingID, ID: id, Email: email, FirstName: spec.FirstName, LastName: spec.LastName, Status: "pending", ObservedAt: time.Now().UTC()}, nil
}

func (z *Zoom) ReadRegistrant(ctx context.Context, meetingID, id string) (Registrant, error) {
	if !zoomMeetingID(meetingID) || !zoomID(id) {
		return Registrant{}, ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return Registrant{}, err
	}
	defer cancel()
	fields, err := z.request(ctx, http.MethodGet, "/meetings/"+meetingID+"/registrants/"+id, nil, nil, 200)
	if err != nil {
		return Registrant{}, err
	}
	registrant, err := zoomRegistrant(fields, meetingID)
	if err != nil || registrant.ID != id {
		return Registrant{}, zoomInvalidEvidence(false, 200)
	}
	return registrant, nil
}

func (z *Zoom) ListRegistrants(ctx context.Context, meetingID, status, token string) (RegistrantPage, error) {
	if !zoomMeetingID(meetingID) || !zoomRegistrantStatus(status) || !zoomOpaque(token, 4096, true) {
		return RegistrantPage{}, ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return RegistrantPage{}, err
	}
	defer cancel()
	query := zoomPageQuery(token)
	query.Set("status", status)
	fields, err := z.request(ctx, http.MethodGet, "/meetings/"+meetingID+"/registrants", query, nil, 200)
	if err != nil {
		return RegistrantPage{}, err
	}
	items, next, err := zoomPage(fields, "registrants", token)
	if err != nil {
		return RegistrantPage{}, zoomInvalidEvidence(false, 200)
	}
	page := RegistrantPage{Registrants: []Registrant{}, NextPageToken: next, Terminal: next == ""}
	seen := make(map[string]bool)
	for _, item := range items {
		registrant, err := zoomRegistrant(item, meetingID)
		if err != nil || registrant.Status != status || seen[registrant.ID] {
			return RegistrantPage{}, zoomInvalidEvidence(false, 200)
		}
		seen[registrant.ID] = true
		page.Registrants = append(page.Registrants, registrant)
	}
	return page, nil
}

func (z *Zoom) SetRegistrantStatus(ctx context.Context, meetingID, id, email, action string) error {
	email, valid := zoomEmail(email)
	if !zoomMeetingID(meetingID) || !zoomID(id) || !valid || (action != "approve" && action != "cancel" && action != "deny") {
		return ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	body := map[string]any{"action": action, "registrants": []map[string]string{{"id": id, "email": email}}}
	_, err = z.request(ctx, http.MethodPut, "/meetings/"+meetingID+"/registrants/status", nil, body, 204)
	return err
}

func (z *Zoom) ReadZAK(ctx context.Context, userID string) (StartCredential, error) {
	if !zoomID(userID) {
		return StartCredential{}, ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return StartCredential{}, err
	}
	defer cancel()
	fields, err := z.request(ctx, http.MethodGet, "/users/"+userID+"/token", url.Values{"type": {"zak"}}, nil, 200)
	if err != nil {
		return StartCredential{}, err
	}
	f := zoomFields{values: fields}
	token := f.text("token", 8192, true)
	if f.err != nil || !zoomSecret(token, 8192) {
		return StartCredential{}, zoomInvalidEvidence(false, 200)
	}
	if id, ok := fields["user_id"]; ok && id != userID {
		return StartCredential{}, zoomInvalidEvidence(false, 200)
	}
	return StartCredential{UserID: userID, Value: token, ObservedAt: time.Now().UTC()}, nil
}

func (z *Zoom) ReadParticipants(ctx context.Context, occurrence, token string) (ParticipantPage, error) {
	if !zoomOccurrence(occurrence) || !zoomOpaque(token, 4096, true) {
		return ParticipantPage{}, ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return ParticipantPage{}, err
	}
	defer cancel()
	query := zoomPageQuery(token)
	query.Set("include_fields", "registrant_id")
	encoded := url.QueryEscape(occurrence)
	if strings.HasPrefix(occurrence, "/") || strings.Contains(occurrence, "//") {
		encoded = url.QueryEscape(encoded)
	}
	fields, err := z.request(ctx, http.MethodGet, "/report/meetings/"+encoded+"/participants", query, nil, 200)
	if err != nil {
		return ParticipantPage{}, err
	}
	items, next, err := zoomPage(fields, "participants", token)
	if err != nil {
		return ParticipantPage{}, zoomInvalidEvidence(false, 200)
	}
	page := ParticipantPage{Participants: []ParticipantObservation{}, NextPageToken: next, Terminal: next == ""}
	seen := make(map[string]bool)
	for _, item := range items {
		participant, err := zoomParticipant(item, occurrence)
		key, _ := json.Marshal(participant)
		if err != nil || seen[string(key)] {
			return ParticipantPage{}, zoomInvalidEvidence(false, 200)
		}
		seen[string(key)] = true
		page.Participants = append(page.Participants, participant)
	}
	return page, nil
}
