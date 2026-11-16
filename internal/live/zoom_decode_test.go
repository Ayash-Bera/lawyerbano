package live

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestZoomInvalidInputNeverDispatches(t *testing.T) {
	var calls atomic.Int64
	transport := zoomRoundTrip(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return nil, errors.New("private-marker-value")
	})
	for _, conf := range []ZoomConfig{{}, {AccountID: "account-1", ClientID: "test-client"}, {AccountID: "../foreign", ClientID: "test-client", ClientSecret: "secret"}, {AccountID: "account-1", ClientID: "test-client", ClientSecret: "secret\n"}} {
		if _, err := NewZoom(conf, transport); !errors.Is(err, ErrValidation) {
			t.Fatalf("invalid config accepted: %v", err)
		}
	}
	z, err := NewZoom(ZoomConfig{AccountID: "account-1", ClientID: "test-client", ClientSecret: "test-secret"}, transport)
	if err != nil || calls.Load() != 0 {
		t.Fatal("constructor performed I/O")
	}
	ctx := context.Background()
	checks := []func() error{
		func() error { _, e := z.ReadHost(ctx, "../owner"); return e },
		func() error { _, e := z.ReadMeeting(ctx, "098765432101"); return e },
		func() error { _, e := z.ReadMeeting(ctx, "9223372036854775808"); return e },
		func() error { _, e := z.ReadMeeting(nil, "98765432101"); return e },
		func() error { return z.DeleteMeeting(ctx, "0") },
		func() error { _, e := z.ListMeetings(ctx, "owner-1", strings.Repeat("x", 4097)); return e },
		func() error { _, e := z.ListRegistrants(ctx, "98765432101", "any", ""); return e },
		func() error { return z.SetRegistrantStatus(ctx, "98765432101", "reg-1", "a@example.com", "remove") },
		func() error { _, e := z.ReadZAK(ctx, "me"); return e },
		func() error { _, e := z.ReadParticipants(ctx, "", ""); return e },
		func() error {
			_, e := z.CreateRegistrant(ctx, RegistrationSpec{MeetingID: "98765432101", Email: "Name <a@example.com>", FirstName: "One"})
			return e
		},
	}
	for _, change := range []func(*MeetingSpec){
		func(s *MeetingSpec) { s.StartsAt = time.Time{} },
		func(s *MeetingSpec) { s.StartsAt = s.StartsAt.Add(time.Second) },
		func(s *MeetingSpec) { s.StartsAt = s.StartsAt.In(time.FixedZone("IST", 19800)) },
		func(s *MeetingSpec) { s.DurationMinutes = 0 },
		func(s *MeetingSpec) { s.DurationMinutes = 481 },
		func(s *MeetingSpec) { s.Topic = "\x00" },
		func(s *MeetingSpec) { s.Topic = strings.Repeat("ক", 201) },
		func(s *MeetingSpec) { s.Correlation = "" },
		func(s *MeetingSpec) { s.AlternativeHosts = []string{"sub-1", "sub-1"} },
		func(s *MeetingSpec) { s.AlternativeHosts = []string{"sub-1", "sub-2", "sub-3"} },
		func(s *MeetingSpec) { s.AlternativeHosts = []string{"owner-1"} },
	} {
		s := zoomSpec()
		change(&s)
		checks = append(checks, func() error { _, e := z.CreateMeeting(ctx, s); return e })
	}
	for i, check := range checks {
		if err := check(); !errors.Is(err, ErrValidation) {
			t.Errorf("input %d not rejected: %v", i, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("invalid input dispatched %d requests", calls.Load())
	}
}

func TestZoomRejectsInvalidMeetingEvidenceAndPreservesUnknownSettings(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"empty", `{}`},
		{"foreign_id", strings.Replace(zoomMeetingJSON, "98765432101", "98765432102", 1)},
		{"fraction", strings.Replace(zoomMeetingJSON, "98765432101", "98765432101.0", 1)},
		{"exponent", strings.Replace(zoomMeetingJSON, "98765432101", "98765432101e0", 1)},
		{"overflow", strings.Replace(zoomMeetingJSON, "98765432101", "9223372036854775808", 1)},
		{"duration", strings.Replace(zoomMeetingJSON, `"duration":120`, `"duration":1.5`, 1)},
		{"invalid_time", strings.Replace(zoomMeetingJSON, "2030-02-03T10:00:00Z", "not-a-time", 1)},
		{"null_setting", strings.Replace(zoomMeetingJSON, `"use_pmi":false`, `"use_pmi":"false"`, 1)},
		{"duplicate", strings.Replace(zoomMeetingJSON, `"type":2`, `"type":2,"type":8`, 1)},
		{"trailing", zoomMeetingJSON + `{}`},
		{"nul", strings.Replace(zoomMeetingJSON, "Contract law", `Contract\u0000law`, 1)},
		{"utf8", strings.Replace(zoomMeetingJSON, "Contract law", string([]byte{0xff}), 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, tc.body) })
			got, err := z.ReadMeeting(context.Background(), "98765432101")
			var pe *ProviderError
			if !errors.As(err, &pe) || pe.OutcomeUnknown || got.ID != "" {
				t.Fatalf("invalid read evidence accepted: %v", err)
			}
		})
	}
	bare := `{"id":98765432101,"uuid":"occurrence+one==","host_id":"owner-1","topic":"Contract law","type":2,"start_time":"2030-02-03T10:00:00Z","duration":120}`
	z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, bare) })
	got, err := z.ReadMeeting(context.Background(), "98765432101")
	if err != nil || got.Settings.UsePMI != nil || got.Settings.ApprovalType != nil || got.Settings.AutoRecording != nil || got.Settings.RegistrantNotifications != nil {
		t.Fatalf("nullable settings fabricated: %v", err)
	}
}

func TestZoomRejectsForeignHostAndUnknownProfile(t *testing.T) {
	for _, body := range []string{
		`{"id":"foreign","account_id":"account-1","email":"a@example.com","type":2,"status":"active"}`,
		`{"id":"owner-1","account_id":"foreign","email":"a@example.com","type":2,"status":"active"}`,
		`{"id":"owner-1","account_id":"account-1","email":"a@example.com","status":"active"}`,
		`{"id":"owner-1","account_id":"account-1","email":"a@example.com","type":2,"status":"future"}`,
	} {
		var reads atomic.Int64
		z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) { reads.Add(1); _, _ = io.WriteString(w, body) })
		got, err := z.ReadHost(context.Background(), "owner-1")
		if err == nil || got.UserID != "" || reads.Load() != 1 {
			t.Fatalf("foreign or unknown host accepted: %v", err)
		}
	}
}

func TestZoomRegistrantURLAndIdentityEvidence(t *testing.T) {
	for _, raw := range []string{
		"http://tenant.zoom.us/w/98765432101?tk=secret",
		"https://zoom.us.evil.example/w/98765432101?tk=secret",
		"https://tenant.zoom.us:444/w/98765432101?tk=secret",
		"https://user@tenant.zoom.us/w/98765432101?tk=secret",
		"https://tenant.zoom.us/w/98765432101?tk=secret#fragment",
		"https://tenant.zoom.us/w/98765432102?tk=secret",
		"https://tenant.zoom.us/unrelated?tk=secret",
		"https://tenant.zoom.us/w/98765432101?tk=one&tk=two",
		"https://tenant.zoom.us/w/98765432101?tk=one&pwd=a&pwd=b",
		"https://tenant.zoom.us/w/98765432101?tk=",
		"https://tenant.zoom.us/w/98765432101?tk=%00",
		"https://tenant.zoom.us/w/98765432101?tk=" + strings.Repeat("s", 8193),
	} {
		z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"id":"reg-1","email":"a@example.com","status":"approved","join_url":"`+raw+`"}`)
		})
		got, err := z.ReadRegistrant(context.Background(), "98765432101", "reg-1")
		if err == nil || got.ID != "" || got.Token != "" || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unsafe credential accepted: %v", err)
		}
	}
	for _, body := range []string{
		`{"id":"foreign","email":"a@example.com","status":"pending"}`,
		`{"id":"reg-1","meeting_id":98765432102,"email":"a@example.com","status":"pending"}`,
		`{"id":"reg-1","email":"bad-email","status":"pending"}`,
		`{"id":"reg-1","email":"a@example.com","status":"future"}`,
		`{"id":"reg-1","email":"a@example.com","status":"approved"}`,
	} {
		z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) })
		if _, err := z.ReadRegistrant(context.Background(), "98765432101", "reg-1"); err == nil {
			t.Fatal("invalid registrant evidence accepted")
		}
	}
	for _, status := range []string{"pending", "denied"} {
		z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"id":"reg-1","email":"a@example.com","status":"`+status+`","join_url":"https://tenant.zoom.us/w/98765432101?tk=private-token"}`)
		})
		got, err := z.ReadRegistrant(context.Background(), "98765432101", "reg-1")
		if err != nil || got.Token != "" || got.Status != status {
			t.Fatalf("nonapproved token released: %v", err)
		}
	}
}

func TestZoomPaginationRejectsIncompleteOrConflictingEvidence(t *testing.T) {
	for _, body := range []string{
		`{}`,
		`{"meetings":[],"next_page_token":null}`,
		`{"meetings":[],"next_page_token":"same"}`,
		`{"meetings":[` + zoomMeetingJSON + `,` + zoomMeetingJSON + `],"next_page_token":""}`,
		`{"meetings":[` + strings.Replace(zoomMeetingJSON, "owner-1", "foreign", 1) + `],"next_page_token":""}`,
		`{"meetings":[` + strings.TrimSuffix(strings.Repeat(zoomMeetingJSON+",", 101), ",") + `],"next_page_token":""}`,
		`{"meetings":[],"next_page_token":"` + strings.Repeat("p", 4097) + `"}`,
	} {
		z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) })
		got, err := z.ListMeetings(context.Background(), "owner-1", "same")
		if err == nil || got.Terminal || len(got.Meetings) != 0 {
			t.Fatalf("unsafe meeting page accepted: %v", err)
		}
	}
	z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"registrants":[{"id":"reg-1","email":"a@example.com","status":"approved"}],"next_page_token":""}`)
	})
	if _, err := z.ListRegistrants(context.Background(), "98765432101", "pending", ""); err == nil {
		t.Fatal("wrong status list accepted")
	}
}

func TestZoomPageCountsCannotClaimMissingRowsAreComplete(t *testing.T) {
	for _, method := range []struct {
		name, item string
		call       func(*Zoom, string) (int, bool, error)
	}{
		{"meetings", zoomMeetingJSON, func(z *Zoom, previous string) (int, bool, error) {
			page, err := z.ListMeetings(context.Background(), "owner-1", previous)
			return len(page.Meetings), page.Terminal, err
		}},
		{"registrants", `{"id":"reg-1","email":"a@example.com","status":"pending"}`, func(z *Zoom, previous string) (int, bool, error) {
			page, err := z.ListRegistrants(context.Background(), "98765432101", "pending", previous)
			return len(page.Registrants), page.Terminal, err
		}},
		{"participants", `{"user_id":"1"}`, func(z *Zoom, previous string) (int, bool, error) {
			page, err := z.ReadParticipants(context.Background(), "occurrence-one=", previous)
			return len(page.Participants), page.Terminal, err
		}},
	} {
		for _, tc := range []struct {
			name, previous, next, counts string
			empty, valid                 bool
		}{
			{"first_complete", "", "", `,"total_records":1,"page_count":1,"page_size":100`, false, true},
			{"empty_complete", "", "", `,"total_records":0,"page_count":1,"page_size":100`, true, true},
			{"missing_first", "", "", `,"total_records":1,"page_count":1,"page_size":100`, true, false},
			{"partial_first", "", "", `,"total_records":2,"page_count":1,"page_size":100`, false, false},
			{"total_below_rows", "previous", "", `,"total_records":0,"page_count":2,"page_size":100`, false, false},
			{"size_below_rows", "", "", `,"total_records":1,"page_count":1,"page_size":0`, false, false},
			{"zero_pages", "", "", `,"total_records":1,"page_count":0,"page_size":100`, false, false},
			{"missing_pages", "", "", `,"page_count":2,"page_size":100`, false, false},
			{"extra_page", "", "next", `,"total_records":2,"page_count":1,"page_size":100`, false, false},
			{"exhausted_total", "", "next", `,"total_records":1,"page_count":2,"page_size":100`, false, false},
			{"continuation_complete", "previous", "", `,"total_records":101,"page_count":2,"page_size":100`, false, true},
			{"first_nonterminal", "", "next", `,"total_records":2,"page_count":2,"page_size":100`, false, true},
			{"unknown_counts", "", "", "", false, true},
		} {
			t.Run(method.name+"/"+tc.name, func(t *testing.T) {
				item := method.item
				if tc.empty {
					item = ""
				}
				var reads atomic.Int64
				z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
					reads.Add(1)
					_, _ = io.WriteString(w, `{"`+method.name+`":[`+item+`],"next_page_token":"`+tc.next+`"`+tc.counts+`}`)
				})
				count, terminal, err := method.call(z, tc.previous)
				if reads.Load() != 1 {
					t.Fatal("page read was retried")
				}
				if tc.valid {
					wantCount := 1
					if tc.empty {
						wantCount = 0
					}
					if err != nil || count != wantCount || terminal != (tc.next == "") {
						t.Fatalf("consistent page rejected: %v", err)
					}
				} else {
					var pe *ProviderError
					if !errors.As(err, &pe) || pe.HTTPStatus != 200 || pe.OutcomeUnknown || terminal || count != 0 {
						t.Fatalf("contradictory page accepted: %v, count=%d terminal=%t", err, count, terminal)
					}
				}
			})
		}
	}
}

type zoomTrackedBody struct {
	io.Reader
	closed *atomic.Int64
}

func (b *zoomTrackedBody) Close() error { b.closed.Add(1); return nil }

func TestZoomTransportBoundsClosesAndRedactsBodies(t *testing.T) {
	for _, stage := range []string{"token", "api"} {
		for _, oversized := range []bool{false, true} {
			t.Run(stage+map[bool]string{false: "error", true: "oversized"}[oversized], func(t *testing.T) {
				var closed, calls atomic.Int64
				z, err := NewZoom(ZoomConfig{AccountID: "account-1", ClientID: "test-client", ClientSecret: "test-secret"}, zoomRoundTrip(func(r *http.Request) (*http.Response, error) {
					calls.Add(1)
					body, status := `{"access_token":"local-access","token_type":"bearer","expires_in":3600}`, 200
					if stage == "token" || r.URL.Host == "api.zoom.us" {
						body, status = `{"code":124,"message":"private-marker-value","error":"private-marker-value"}`, 503
						if oversized {
							body = strings.Repeat("x", (1<<20)+1)
							status = 200
						}
					}
					return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: &zoomTrackedBody{strings.NewReader(body), &closed}, Request: r}, nil
				}))
				if err != nil {
					t.Fatal(err)
				}
				_, err = z.CreateMeeting(context.Background(), zoomSpec())
				var pe *ProviderError
				if !errors.As(err, &pe) || pe.OutcomeUnknown != (stage == "api") || strings.Contains(err.Error(), "private-") || closed.Load() != calls.Load() || calls.Load() != map[string]int64{"token": 1, "api": 2}[stage] {
					t.Fatalf("body/error boundary: %v calls=%d closed=%d", err, calls.Load(), closed.Load())
				}
			})
		}
	}
}

func TestZoomNoRedirectOrAuthProbeAndNoReplay(t *testing.T) {
	for _, tokenFailure := range []bool{false, true} {
		var calls atomic.Int64
		z, err := NewZoom(ZoomConfig{AccountID: "account-1", ClientID: "test-client", ClientSecret: "test-secret"}, zoomRoundTrip(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			if r.URL.Host == "zoom.us" && !tokenFailure {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"access_token":"local-access","token_type":"bearer","expires_in":3600}`))}, nil
			}
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://foreign.example/private-marker-value"}}, Body: io.NopCloser(strings.NewReader(`{"message":"private-marker-value"}`))}, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		_, err = z.CreateMeeting(context.Background(), zoomSpec())
		if err == nil || strings.Contains(err.Error(), "foreign") || calls.Load() != map[bool]int64{true: 1, false: 2}[tokenFailure] {
			t.Fatalf("redirect/probe/replay: %v calls=%d", err, calls.Load())
		}
	}
}

func TestZoomCancellationDuringDispatchIsClassifiedAndNeverRetried(t *testing.T) {
	for _, stage := range []string{"token", "api"} {
		var calls atomic.Int64
		ctx, cancel := context.WithCancel(context.Background())
		z, err := NewZoom(ZoomConfig{AccountID: "account-1", ClientID: "test-client", ClientSecret: "test-secret"}, zoomRoundTrip(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			if stage == "api" && r.URL.Host == "zoom.us" {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"access_token":"local-access","token_type":"bearer","expires_in":3600}`))}, nil
			}
			cancel()
			return nil, errors.New("private-marker-value")
		}))
		if err != nil {
			t.Fatal(err)
		}
		_, err = z.CreateMeeting(ctx, zoomSpec())
		var pe *ProviderError
		if !errors.Is(err, context.Canceled) || !errors.As(err, &pe) || pe.OutcomeUnknown != (stage == "api") || strings.Contains(err.Error(), "private-") {
			t.Fatalf("cancellation classification: %v", err)
		}
		if calls.Load() != map[string]int64{"token": 1, "api": 2}[stage] {
			t.Fatal("canceled mutation retried")
		}
	}
}

func TestZoomMalformedOAuthSuccessNeverDispatchesMeeting(t *testing.T) {
	for _, body := range []string{
		`{"access_token":"local-access","access_token":"other","token_type":"bearer","expires_in":3600}`,
		`{"access_token":"local-access","token_type":"bearer","expires_in":3600} {}`,
		`{"access_token":"local-access","token_type":"bearer","expires_in":3.6e3}`,
		`{"access_token":"local-access","token_type":"bearer","expires_in":3600,"refresh_token":"unexpected"}`,
		`{"access_token":"local-access","token_type":"bearer"}`,
		`{"access_token":"local-access","token_type":"bearer","expires_in":0}`,
		`{"access_token":"local-access","token_type":"mac","expires_in":3600}`,
		`{"access_token":"private-marker-value","token_type":"bearer","expires_in":9223372036854775808}`,
	} {
		var calls atomic.Int64
		z, err := NewZoom(ZoomConfig{AccountID: "account-1", ClientID: "test-client", ClientSecret: "test-secret"}, zoomRoundTrip(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		_, err = z.CreateMeeting(context.Background(), zoomSpec())
		var pe *ProviderError
		if !errors.As(err, &pe) || pe.HTTPStatus != 200 || pe.OutcomeUnknown || calls.Load() != 1 || strings.Contains(err.Error(), "private-") {
			t.Errorf("invalid token escaped boundary: %v, calls=%d", err, calls.Load())
		}
	}
}

func TestZoomOAuthOnlyDocumentedSuccessMayAuthorizeMutation(t *testing.T) {
	for _, status := range []int{200, 201, 202} {
		for _, tc := range []struct{ name, body string }{
			{"valid", `{"access_token":"private-marker-value","token_type":"bearer","expires_in":3600}`},
			{"duplicate", `{"access_token":"first","access_token":"private-marker-value","token_type":"bearer","expires_in":3600}`},
			{"overlong_ttl", `{"access_token":"private-marker-value","token_type":"bearer","expires_in":7200}`},
			{"malformed", `{"access_token":"private-marker-value"`},
		} {
			t.Run(http.StatusText(status)+"/"+tc.name, func(t *testing.T) {
				var tokens, mutations, closed atomic.Int64
				z, err := NewZoom(ZoomConfig{AccountID: "account-1", ClientID: "test-client", ClientSecret: "test-secret"}, zoomRoundTrip(func(r *http.Request) (*http.Response, error) {
					responseStatus, body := status, tc.body
					if r.URL.Host == "zoom.us" {
						tokens.Add(1)
					} else {
						mutations.Add(1)
						responseStatus, body = 201, zoomMeetingJSON
					}
					return &http.Response{StatusCode: responseStatus, Header: http.Header{"Content-Type": {"application/json"}}, Body: &zoomTrackedBody{Reader: strings.NewReader(body), closed: &closed}}, nil
				}))
				if err != nil {
					t.Fatal(err)
				}
				got, err := z.CreateMeeting(context.Background(), zoomSpec())
				if status == 200 && tc.name == "valid" {
					if err != nil || got.ID != "98765432101" || tokens.Load() != 1 || mutations.Load() != 1 || closed.Load() != 2 {
						t.Fatalf("valid token rejected: %v", err)
					}
					return
				}
				var pe *ProviderError
				if !errors.As(err, &pe) || pe.HTTPStatus != status || pe.OutcomeUnknown || pe.RetryableRead || tokens.Load() != 1 || mutations.Load() != 0 || closed.Load() != 1 || got.ID != "" || z.token != nil || strings.Contains(err.Error(), "private-marker") {
					t.Fatalf("invalid OAuth response authorized mutation: %v, tokens=%d mutations=%d closed=%d", err, tokens.Load(), mutations.Load(), closed.Load())
				}
			})
		}
	}
}

func TestZoomOAuthRejectsCaseAliasesBeforeLibraryDecode(t *testing.T) {
	for _, tc := range []struct{ name, alias string }{
		{"canonical", ""},
		{"uppercase_expiry", `,"EXPIRES_IN":7200`},
		{"mixed_expiry", `,"ExPiReS_In":7200`},
		{"escaped_expiry", `,"\u0045XPIRES_IN":7200`},
		{"escaped_duplicate", `,"expi\u0072es_in":7200`},
		{"uppercase_access", `,"ACCESS_TOKEN":"private-marker-alias"`},
		{"mixed_access", `,"Access_Token":"private-marker-alias"`},
		{"escaped_access", `,"\u0041CCESS_TOKEN":"private-marker-alias"`},
		{"token_type", `,"TOKEN_TYPE":"bearer"`},
		{"refresh_token", `,"REFRESH_TOKEN":""`},
		{"error", `,"ERROR":""`},
		{"error_description", `,"ERROR_DESCRIPTION":"private-marker-alias"`},
		{"error_uri", `,"ERROR_URI":"https://private-marker.example"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tokens, mutations, closed atomic.Int64
			z, err := NewZoom(ZoomConfig{AccountID: "account-1", ClientID: "test-client", ClientSecret: "test-secret"}, zoomRoundTrip(func(r *http.Request) (*http.Response, error) {
				status, body := 200, `{"access_token":"canonical","token_type":"bearer","expires_in":3600`+tc.alias+`}`
				if r.URL.Host == "zoom.us" {
					tokens.Add(1)
				} else {
					mutations.Add(1)
					status, body = 201, zoomMeetingJSON
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: &zoomTrackedBody{Reader: strings.NewReader(body), closed: &closed}}, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			got, err := z.CreateMeeting(context.Background(), zoomSpec())
			if tc.alias == "" {
				if err != nil || got.ID != "98765432101" || tokens.Load() != 1 || mutations.Load() != 1 || closed.Load() != 2 {
					t.Fatalf("canonical OAuth rejected: %v", err)
				}
				return
			}
			var pe *ProviderError
			if !errors.As(err, &pe) || pe.HTTPStatus != 200 || pe.OutcomeUnknown || tokens.Load() != 1 || mutations.Load() != 0 || closed.Load() != 1 || got.ID != "" || z.token != nil || strings.Contains(err.Error(), "private-marker") {
				t.Fatalf("OAuth alias reached library: %v, mutations=%d", err, mutations.Load())
			}
		})
	}
}

func TestZoomMutationsRejectWrongSuccessStatusAndInvalidEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		call       func(*Zoom) error
	}{
		{"create_missing", `{}`, 201, func(z *Zoom) error { _, err := z.CreateMeeting(context.Background(), zoomSpec()); return err }},
		{"create_foreign", strings.Replace(zoomMeetingJSON, "owner-1", "foreign", 1), 201, func(z *Zoom) error { _, err := z.CreateMeeting(context.Background(), zoomSpec()); return err }},
		{"create_correlation", strings.Replace(zoomMeetingJSON, "operation-1", "foreign", 1), 201, func(z *Zoom) error { _, err := z.CreateMeeting(context.Background(), zoomSpec()); return err }},
		{"update_wrong_status", `{}`, 200, func(z *Zoom) error { return z.UpdateMeeting(context.Background(), "98765432101", zoomSpec()) }},
		{"delete_wrong_status", `{}`, 202, func(z *Zoom) error { return z.DeleteMeeting(context.Background(), "98765432101") }},
		{"registrant_foreign", `{"id":98765432102,"registrant_id":"reg-1"}`, 201, func(z *Zoom) error {
			_, err := z.CreateRegistrant(context.Background(), RegistrationSpec{MeetingID: "98765432101", Email: "a@example.com", FirstName: "One"})
			return err
		}},
		{"status_wrong_status", `{}`, 200, func(z *Zoom) error {
			return z.SetRegistrantStatus(context.Background(), "98765432101", "reg-1", "a@example.com", "approve")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			err := tc.call(z)
			var pe *ProviderError
			if !errors.As(err, &pe) || !pe.OutcomeUnknown || pe.HTTPStatus != tc.status || calls.Load() != 1 {
				t.Fatalf("mutation response accepted or retried: %v", err)
			}
		})
	}
}

func TestZoomReadErrorsKeepStatusAndRefreshOnlyOnLaterExplicitCall(t *testing.T) {
	for _, status := range []int{400, 401, 404, 429, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int64
			z, tokens := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.Header().Set("Retry-After", "2")
					w.WriteHeader(status)
					_, _ = io.WriteString(w, `{"code":124,"message":"private-marker-value"}`)
					return
				}
				_, _ = io.WriteString(w, zoomMeetingJSON)
			})
			_, err := z.ReadMeeting(context.Background(), "98765432101")
			var pe *ProviderError
			if !errors.As(err, &pe) || pe.HTTPStatus != status || pe.ProviderCode != 124 || pe.OutcomeUnknown || pe.RetryableRead != (status == 429 || status >= 500) || pe.RetryAfter != 2*time.Second || calls.Load() != 1 || tokens.Load() != 1 {
				t.Fatalf("read classification or retry: %v", err)
			}
			if _, err := z.ReadMeeting(context.Background(), "98765432101"); err != nil || calls.Load() != 2 || tokens.Load() != 2 {
				t.Fatalf("explicit read did not renew invalid token: %v", err)
			}
		})
	}
}

func TestZoomParticipantOptionalEvidenceAndDuplicateRows(t *testing.T) {
	for _, tc := range []struct {
		name, items string
		valid       bool
	}{
		{"reconnect", `{"user_id":"1","registrant_id":"reg-1","join_time":"2030-02-03T10:00:00Z","leave_time":"2030-02-03T10:05:00Z"},{"user_id":"2","registrant_id":"reg-1","join_time":"2030-02-03T10:06:00Z","leave_time":"2030-02-03T10:07:00Z"}`, true},
		{"unknown", `{"user_id":"1","participant_user_id":"","registrant_id":null,"user_email":"","join_time":null,"leave_time":null}`, true},
		{"duplicate", `{"user_id":"1"},{"user_id":"1"}`, false},
		{"backwards", `{"user_id":"1","join_time":"2030-02-03T10:06:00Z","leave_time":"2030-02-03T10:05:00Z"}`, false},
		{"foreign_occurrence", `{"user_id":"1","uuid":"foreign"}`, false},
		{"invalid_time", `{"user_id":"1","join_time":"yesterday"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"participants":[`+tc.items+`],"next_page_token":""}`)
			})
			got, err := z.ReadParticipants(context.Background(), "occurrence-one=", "")
			if (err == nil) != tc.valid {
				t.Fatalf("participant evidence: %v", err)
			}
			if !tc.valid && len(got.Participants) != 0 {
				t.Fatal("partial invalid page returned")
			}
		})
	}
}

func TestZoomScheduledDiscoveryRetainsUnrelatedRecurringMeetings(t *testing.T) {
	for _, kind := range []string{"3", "8", "7", "2"} {
		t.Run(kind, func(t *testing.T) {
			z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.WriteString(w, `{"meetings":[{"id":98765432102,"uuid":"other-occurrence=","host_id":"owner-1","topic":"Other class","type":`+kind+`},`+zoomMeetingJSON+`],"next_page_token":""}`)
			})
			page, err := z.ListMeetings(context.Background(), "owner-1", "")
			if kind == "3" || kind == "8" {
				if err != nil || len(page.Meetings) != 2 || !page.Meetings[0].StartsAt.IsZero() || page.Meetings[0].DurationMinutes != 0 || page.Meetings[1].Type != 2 {
					t.Fatalf("unrelated recurring discovery failed: %v", err)
				}
			} else if err == nil {
				t.Fatal("invalid type or incomplete type2 accepted")
			}
		})
	}
}

func TestZoomWholeMethodDeadlineClosesCanceledResponse(t *testing.T) {
	var calls, closed atomic.Int64
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	z, err := NewZoom(ZoomConfig{AccountID: "account-1", ClientID: "test-client", ClientSecret: "test-secret"}, zoomRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		body := io.Reader(strings.NewReader(`{"access_token":"local-access","token_type":"bearer","expires_in":3600}`))
		if r.URL.Host == "api.zoom.us" {
			body = zoomCancelReader{ctx: r.Context()}
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: &zoomTrackedBody{Reader: body, closed: &closed}}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = z.CreateMeeting(ctx, zoomSpec())
	var pe *ProviderError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &pe) || !pe.OutcomeUnknown || calls.Load() != 2 || closed.Load() != 2 {
		t.Fatalf("deadline/body handling: %v calls=%d closed=%d", err, calls.Load(), closed.Load())
	}
}

type zoomCancelReader struct{ ctx context.Context }

func (r zoomCancelReader) Read([]byte) (int, error) { <-r.ctx.Done(); return 0, r.ctx.Err() }

func TestZoomUnicodeBoundaryAndInactiveHostEvidence(t *testing.T) {
	spec := zoomSpec()
	spec.Topic = strings.Repeat("ক", 200)
	spec.DurationMinutes = 480
	z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/meetings") {
			w.WriteHeader(201)
			_, _ = io.WriteString(w, strings.Replace(strings.Replace(zoomMeetingJSON, "Contract law", spec.Topic, 1), `"duration":120`, `"duration":480`, 1))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/settings") {
			_, _ = io.WriteString(w, `{}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"owner-1","account_id":"account-1","email":"a@example.com","type":1,"status":"inactive"}`)
	})
	got, err := z.CreateMeeting(context.Background(), spec)
	if err != nil || got.Topic != spec.Topic || got.DurationMinutes != 480 {
		t.Fatalf("valid Unicode/max-duration rejected: %v", err)
	}
	host, err := z.ReadHost(context.Background(), "owner-1")
	if err != nil || host.Active || host.Licensed || host.CloudRecording != nil {
		t.Fatalf("inactive capability invented: %v", err)
	}
}

func TestZoomZAKRejectsForeignOrMissingCredential(t *testing.T) {
	for _, body := range []string{`{}`, `{"token":null}`, `{"token":""}`, `{"token":"secret","user_id":"foreign"}`, `{"token":"` + strings.Repeat("s", 8193) + `"}`} {
		z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) })
		got, err := z.ReadZAK(context.Background(), "substitute-1")
		if err == nil || got.Value != "" || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unbound start credential: %v", err)
		}
	}
}

func TestZoomRegistrationPagesRejectDuplicatesAndAllowApprovedCredential(t *testing.T) {
	item := `{"id":"reg-1","email":"a@example.com","status":"approved","join_url":"https://zoom.us/j/98765432101?tk=private-token"}`
	for _, duplicate := range []bool{false, true} {
		items := item
		if duplicate {
			items += "," + item
		}
		z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, `{"registrants":[`+items+`],"next_page_token":""}`)
		})
		page, err := z.ListRegistrants(context.Background(), "98765432101", "approved", "")
		if duplicate {
			if err == nil || len(page.Registrants) != 0 {
				t.Fatal("duplicate registrants accepted")
			}
		} else if err != nil || len(page.Registrants) != 1 || page.Registrants[0].Token != "private-token" || !page.Terminal {
			t.Fatalf("approved page: %v", err)
		}
	}
}
