package live

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const recordingOccurrence = "/source//occurrence+one=="

func TestZoomSourceInventoryRetainsExcludedFacts(t *testing.T) {
	object := recordingObject(1024)
	object["recording_count"] = 3
	object["recording_files"] = append(object["recording_files"].([]any), map[string]any{"id": "caption-1", "file_type": "CC", "download_url": "https://private.invalid/secret"})
	object["participant_audio_files"] = []any{map[string]any{"id": "audio-1", "file_type": "M4A"}}
	z := recordingFixture(t, func(w http.ResponseWriter, r *http.Request) { writeRecordingJSON(t, w, object) })
	got, err := z.ReadInventory(context.Background(), recordingOccurrence)
	if err != nil || got.RawCount != 3 || got.RecordingCount != 2 || got.ParticipantAudioCount != 1 || got.ReportedCount == nil || *got.ReportedCount != 3 || !got.Terminal || len(got.Facts) != 3 {
		t.Fatalf("raw occurrence completeness lost: %+v %v", got, err)
	}
	if got.Source.FileID != "" || got.Source.OccurrenceID != recordingOccurrence || got.Facts[1].Exclusion != "captions" || got.Facts[2].Exclusion != "participant_audio" {
		t.Fatal("incorrect original identity or exclusion facts", got)
	}
	body, err := json.Marshal(got)
	if err != nil || bytes.Contains(body, []byte("private-download-token")) || bytes.Contains(body, []byte("https://")) || bytes.Contains(body, []byte("download_url")) {
		t.Fatal("inventory leaked provider authorization")
	}
	object["next_page_token"] = "pending-page"
	if _, err := z.ReadInventory(context.Background(), recordingOccurrence); err == nil {
		t.Fatal("nonterminal occurrence accepted")
	}
}

func recordingObject(size int64) map[string]any {
	return map[string]any{
		"account_id": "account-1", "host_id": "owner-1", "id": int64(98765432101), "uuid": recordingOccurrence,
		"recording_count": 1, "download_access_token": "private-download-token",
		"recording_files": []any{map[string]any{
			"id": "file-1", "meeting_id": recordingOccurrence, "file_type": "MP4", "recording_type": "shared_screen_with_speaker_view", "status": "completed", "file_size": size,
			"recording_start": "2030-02-03T10:00:00Z", "recording_end": "2030-02-03T11:00:00Z",
			"download_url": "https://us02web.zoom.us/rec/download/source",
		}},
	}
}

func recordingFile(size int64) RecordingFile {
	return RecordingFile{Source: RecordingIdentity{"account-1", "owner-1", "98765432101", recordingOccurrence, "file-1"}, Layout: "shared_screen_with_speaker_view", Type: "MP4", Status: "completed", Size: size,
		StartsAt: time.Date(2030, 2, 3, 10, 0, 0, 0, time.UTC), EndsAt: time.Date(2030, 2, 3, 11, 0, 0, 0, time.UTC), ObservedAt: time.Now().UTC()}
}

func recordingFixture(t *testing.T, handler http.HandlerFunc) *Zoom {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/oauth/token" {
			id, secret, ok := r.BasicAuth()
			if !ok || id != "test-client" || secret != "test-secret" || r.Method != http.MethodPost {
				t.Error("invalid OAuth binding")
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"local-access","token_type":"bearer","expires_in":3600}`)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v2/") && r.Header.Get("Authorization") != "Bearer local-access" {
			t.Error("missing API authorization")
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	u, _ := url.Parse(server.URL)
	base := server.Client().Transport
	z, err := NewZoom(ZoomConfig{"account-1", "test-client", "test-secret"}, zoomRoundTrip(func(r *http.Request) (*http.Response, error) {
		valid := r.URL.Scheme == "https" && ((r.URL.Host == "zoom.us" && r.URL.Path == "/oauth/token") || (r.URL.Host == "api.zoom.us" && strings.HasPrefix(r.URL.Path, "/v2/")) || (r.URL.Host == "us02web.zoom.us" && strings.HasPrefix(r.URL.Path, "/rec/download/")))
		if !valid {
			t.Error("unexpected outbound destination")
			return nil, errors.New("private transport detail")
		}
		if _, ok := r.Context().Deadline(); !ok {
			t.Error("missing bounded context")
		}
		clone := r.Clone(r.Context())
		copyURL := *r.URL
		copyURL.Host = u.Host
		clone.URL, clone.Host = &copyURL, u.Host
		return base.RoundTrip(clone)
	}))
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func writeRecordingJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Error("fixture response encoding failed")
	}
}

func recordingWindow() RecordingWindow {
	return RecordingWindow{From: time.Date(2030, 2, 1, 0, 0, 0, 0, time.UTC), Until: time.Date(2030, 3, 1, 0, 0, 0, 0, time.UTC)}
}

func TestZoomRecordingsInventoryAndOccurrence(t *testing.T) {
	var calls []string
	z := recordingFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.EscapedPath())
		if r.Method != http.MethodGet {
			t.Error("unexpected mutation")
		}
		if r.URL.Path == "/v2/users/owner-1/recordings" {
			want := url.Values{"from": {"2030-02-01"}, "to": {"2030-03-01"}, "page_size": {"100"}, "recording_source_type": {"cloud_recording_only"}, "trash": {"false"}}
			if !reflect.DeepEqual(r.URL.Query(), want) {
				t.Error("inventory filters changed")
			}
			writeRecordingJSON(t, w, map[string]any{"from": "2030-02-01", "to": "2030-03-01", "meetings": []any{recordingObject(10)}, "next_page_token": "", "page_size": 100, "page_count": 1, "total_records": 1})
			return
		}
		if r.URL.EscapedPath() != "/v2/meetings/%252Fsource%252F%252Foccurrence%252Bone%253D%253D/recordings" {
			t.Error("occurrence is not double encoded")
		}
		writeRecordingJSON(t, w, recordingObject(10))
	})
	for _, read := range []func() (RecordingPage, error){
		func() (RecordingPage, error) {
			return z.ListOwnerRecordings(context.Background(), "owner-1", recordingWindow(), "")
		},
		func() (RecordingPage, error) { return z.ReadOccurrence(context.Background(), recordingOccurrence) },
	} {
		page, err := read()
		if err != nil || len(page.Files) != 1 || !page.Terminal || page.NextPageToken != "" || page.ObservedAt.IsZero() {
			t.Fatalf("missing bound recording page: %v", err)
		}
		file := page.Files[0]
		want := recordingFile(10)
		want.ObservedAt = page.ObservedAt
		if file != want {
			t.Fatal("recording identity, clocks or metadata changed")
		}
		encoded, _ := json.Marshal(page)
		if bytes.Contains(encoded, []byte("private-download-token")) || bytes.Contains(encoded, []byte("https://")) {
			t.Fatal("private source authorization escaped")
		}
	}
	if len(calls) != 2 {
		t.Fatal("unexpected read retry")
	}
}

func TestZoomRecordingsOpenStreamsFreshBoundRanges(t *testing.T) {
	const size = int64(8<<20) + 17
	var metadata, downloads atomic.Int64
	z := recordingFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v2/") {
			metadata.Add(1)
			if r.URL.Query().Get("include_fields") != "download_access_token" || r.URL.Query().Has("ttl") {
				t.Error("fresh token retrieval changed or invented expiry")
			}
			obj := recordingObject(size)
			obj["download_access_token"] = fmt.Sprintf("fresh-%d", metadata.Load())
			writeRecordingJSON(t, w, obj)
			return
		}
		n := downloads.Add(1)
		if r.Header.Get("Authorization") != fmt.Sprintf("Bearer fresh-%d", n) || r.URL.RawQuery != "" || r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("download authorization or encoding changed")
		}
		start, end := int64(0), int64(8<<20)-1
		if n == 2 {
			start, end = 8<<20, size-1
		}
		if r.Header.Get("Range") != fmt.Sprintf("bytes=%d-%d", start, end) {
			t.Error("range request not bound")
		}
		w.Header().Set("ETag", `"source-version-1"`)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.CopyN(w, strings.NewReader(strings.Repeat("x", int(end-start+1))), end-start+1)
	})
	for _, offset := range []int64{0, 8 << 20} {
		reader, err := z.OpenFile(context.Background(), recordingFile(size), offset)
		if err != nil {
			t.Fatalf("open bounded stream: %v", err)
		}
		want := min(int64(8<<20), size-offset)
		if reader.Source != recordingFile(size).Source || reader.Offset != offset || reader.Length != want || reader.Total != size || reader.Validator != `"source-version-1"` || reader.ObservedAt.IsZero() {
			t.Fatal("stream evidence not bound")
		}
		n, readErr := io.Copy(io.Discard, reader.Body)
		closeErr := reader.Body.Close()
		if n != want || readErr != nil || closeErr != nil {
			t.Fatalf("stream failed: bytes %d, read %v, close %v", n, readErr, closeErr)
		}
	}
	if metadata.Load() != 2 || downloads.Load() != 2 {
		t.Fatal("fresh authorization or no-retry invariant failed")
	}
}

func TestZoomRecordingsRejectForeignOrConflictingEvidence(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(map[string]any)
	}{
		{"account", func(m map[string]any) { m["account_id"] = "foreign" }},
		{"owner", func(m map[string]any) { m["host_id"] = "foreign" }},
		{"occurrence", func(m map[string]any) { m["uuid"] = "foreign" }},
		{"meeting", func(m map[string]any) { m["id"] = 123456789 }},
		{"file", func(m map[string]any) { m["recording_files"].([]any)[0].(map[string]any)["id"] = "other" }},
		{"size", func(m map[string]any) { m["recording_files"].([]any)[0].(map[string]any)["file_size"] = 11 }},
		{"fraction", func(m map[string]any) { m["recording_files"].([]any)[0].(map[string]any)["file_size"] = 10.5 }},
		{"child meeting", func(m map[string]any) { m["recording_files"].([]any)[0].(map[string]any)["meeting_id"] = "foreign" }},
		{"duplicate", func(m map[string]any) {
			m["recording_files"] = append(m["recording_files"].([]any), m["recording_files"].([]any)[0])
			m["recording_count"] = 2
		}},
		{"count", func(m map[string]any) { m["recording_count"] = 2 }},
		{"token", func(m map[string]any) { delete(m, "download_access_token") }},
		{"unsafe URL", func(m map[string]any) {
			m["recording_files"].([]any)[0].(map[string]any)["download_url"] = "https://foreign.invalid/private"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			z := recordingFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				m := recordingObject(10)
				tc.change(m)
				writeRecordingJSON(t, w, m)
			})
			reader, err := z.OpenFile(context.Background(), recordingFile(10), 0)
			if err == nil || reader.Body != nil || calls.Load() != 1 || strings.Contains(err.Error(), "private") {
				t.Fatalf("invalid evidence did not stop safely: %v", err)
			}
		})
	}
}

func TestZoomRecordingsRejectInvalidInputBeforeIO(t *testing.T) {
	var calls atomic.Int64
	z := recordingFixture(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	window := recordingWindow()
	badWindow := window
	badWindow.From = badWindow.From.Add(time.Second)
	for _, call := range []func() error{
		func() error { _, e := z.ListOwnerRecordings(context.Background(), "me", window, ""); return e },
		func() error { _, e := z.ListOwnerRecordings(context.Background(), "owner-1", badWindow, ""); return e },
		func() error {
			_, e := z.ListOwnerRecordings(context.Background(), "owner-1", window, strings.Repeat("a", 2049))
			return e
		},
		func() error { _, e := z.ReadOccurrence(context.Background(), "../unsafe"); return e },
		func() error { _, e := z.OpenFile(context.Background(), recordingFile(10), -1); return e },
		func() error { _, e := z.OpenFile(context.Background(), recordingFile(10), 10); return e },
		func() error { _, e := z.OpenFile(nil, recordingFile(10), 0); return e },
	} {
		if err := call(); !errors.Is(err, ErrValidation) {
			t.Errorf("invalid input: %v", err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid request dispatched")
	}
}

func TestZoomRecordingsPageCountsAndContinuation(t *testing.T) {
	for _, tc := range []struct {
		name, cursor, next string
		total, pages       int
		empty, valid       bool
	}{
		{"first terminal", "", "", 1, 1, false, true},
		{"first nonterminal", "", "next", 2, 2, false, true},
		{"last continuation", "prior", "", 101, 2, false, true},
		{"missing rows", "", "", 1, 1, true, false},
		{"too small total", "", "", 0, 1, false, false},
		{"repeated token", "prior", "prior", 2, 2, false, false},
		{"contradictory pages", "", "next", 2, 1, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			z := recordingFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("next_page_token") != tc.cursor {
					t.Error("cursor changed")
				}
				items := []any{recordingObject(10)}
				if tc.empty {
					items = []any{}
				}
				writeRecordingJSON(t, w, map[string]any{"meetings": items, "next_page_token": tc.next, "total_records": tc.total, "page_count": tc.pages, "page_size": 100})
			})
			page, err := z.ListOwnerRecordings(context.Background(), "owner-1", recordingWindow(), tc.cursor)
			if (err == nil) != tc.valid {
				t.Fatalf("page evidence: %v", err)
			}
			if tc.valid && (page.Terminal != (tc.next == "") || page.NextPageToken != tc.next || page.Total != nil) {
				t.Fatal("meeting count mislabeled as file total or terminal changed")
			}
		})
	}
}

func TestZoomRecordingsStreamingHeaderFailuresDoNotExposeBody(t *testing.T) {
	for _, tc := range []struct {
		name                                           string
		status                                         int
		contentRange, length, etag, encoding, location string
	}{
		{"ignored range", 200, "", "11", `"v1"`, "", ""},
		{"wrong offset", 206, "bytes 1-9/10", "9", `"v1"`, "", ""},
		{"wrong total", 206, "bytes 0-9/11", "10", `"v1"`, "", ""},
		{"wrong length", 206, "bytes 0-9/10", "9", `"v1"`, "", ""},
		{"missing validator", 206, "bytes 0-9/10", "10", "", "", ""},
		{"weak validator", 206, "bytes 0-9/10", "10", `W/"v1"`, "", ""},
		{"compressed", 206, "bytes 0-9/10", "10", `"v1"`, "gzip", ""},
		{"foreign redirect", 302, "", "0", "", "", "https://foreign.invalid/private"},
		{"unauthorized", 401, "", "0", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var downloads atomic.Int64
			z := recordingFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/v2/") {
					writeRecordingJSON(t, w, recordingObject(10))
					return
				}
				downloads.Add(1)
				for k, v := range map[string]string{"Content-Range": tc.contentRange, "Content-Length": tc.length, "ETag": tc.etag, "Content-Encoding": tc.encoding, "Location": tc.location} {
					if v != "" {
						w.Header().Set(k, v)
					}
				}
				w.WriteHeader(tc.status)
			})
			reader, err := z.OpenFile(context.Background(), recordingFile(10), 0)
			var failure *ProviderError
			if !errors.As(err, &failure) || reader.Body != nil || downloads.Load() != 1 || failure.OutcomeUnknown || strings.Contains(err.Error(), "private") {
				t.Fatalf("unsafe download result: %v", err)
			}
		})
	}
}

func TestZoomRecordingsStreamingStartsBeforeBodyAndHonorsCancellation(t *testing.T) {
	release := make(chan struct{})
	z := recordingFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v2/") {
			writeRecordingJSON(t, w, recordingObject(10))
			return
		}
		w.Header().Set("Content-Length", "10")
		w.Header().Set("ETag", `"version"`)
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	reader, err := z.OpenFile(ctx, recordingFile(10), 0)
	close(release)
	if err != nil {
		t.Fatalf("stream buffered before return: %v", err)
	}
	cancel()
	_, err = reader.Body.Read(make([]byte, 1))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("caller cancellation lost: %v", err)
	}
	_ = reader.Body.Close()
}

func TestZoomRecordingsReadErrorsAreSafeAndNeverRetried(t *testing.T) {
	for _, status := range []int{401, 404, 429, 503} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var calls atomic.Int64
			z := recordingFixture(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Retry-After", "7200")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"code":3301,"message":"private-diagnostic"}`)
			})
			_, err := z.ReadOccurrence(context.Background(), recordingOccurrence)
			var failure *ProviderError
			if !errors.As(err, &failure) || failure.HTTPStatus != status || failure.ProviderCode != 3301 || failure.OutcomeUnknown || failure.RetryableRead != (status == 429 || status == 503) || failure.RetryAfter != time.Hour || calls.Load() != 1 || strings.Contains(err.Error(), "private-diagnostic") {
				t.Fatalf("read classification changed: %v", err)
			}
		})
	}
}

func TestZoomRecordingsAuxiliaryFilesAndUnknownCounts(t *testing.T) {
	z := recordingFixture(t, func(w http.ResponseWriter, r *http.Request) {
		m := recordingObject(10)
		m["recording_files"] = append(m["recording_files"].([]any), map[string]any{"file_type": "CC"}, map[string]any{"file_type": "TIMELINE"})
		m["participant_audio_files"] = []any{map[string]any{"id": "audio-1", "file_type": "M4A", "file_size": 5, "status": "completed"}}
		m["recording_count"] = 4
		writeRecordingJSON(t, w, m)
	})
	page, err := z.ReadOccurrence(context.Background(), recordingOccurrence)
	if err != nil || len(page.Files) != 1 || page.Total == nil || *page.Total != 4 || !page.Terminal {
		t.Fatalf("auxiliary evidence invented an identity or changed count: %v", err)
	}
	z = recordingFixture(t, func(w http.ResponseWriter, r *http.Request) {
		m := recordingObject(10)
		delete(m, "recording_count")
		writeRecordingJSON(t, w, m)
	})
	page, err = z.ReadOccurrence(context.Background(), recordingOccurrence)
	if err != nil || page.Total != nil {
		t.Fatalf("missing count became known: %v", err)
	}
}

type recordingTrackedBody struct {
	reader     io.Reader
	closed     int
	closeError error
}

func (b *recordingTrackedBody) Read(p []byte) (int, error) { return b.reader.Read(p) }
func (b *recordingTrackedBody) Close() error               { b.closed++; return b.closeError }

type recordingErrorReader struct{ err error }

func (r recordingErrorReader) Read([]byte) (int, error) { return 0, r.err }

func TestZoomRecordingsStreamLengthClosureAndSafeErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reader   io.Reader
		length   int64
		closeErr error
		valid    bool
	}{
		{"exact", strings.NewReader("hello"), 5, nil, true},
		{"short", strings.NewReader("hell"), 5, nil, false},
		{"long", strings.NewReader("hello!"), 5, nil, false},
		{"read failure", recordingErrorReader{errors.New("private-body-detail")}, 5, nil, false},
		{"wrapped cancellation", recordingErrorReader{fmt.Errorf("private-body-detail: %w", context.DeadlineExceeded)}, 5, nil, false},
		{"close failure", strings.NewReader("hello"), 5, errors.New("private-close-detail"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			body := &recordingTrackedBody{reader: tc.reader, closeError: tc.closeErr}
			r := &zoomRecordingBody{body: body, ctx: ctx, cancel: cancel, remaining: tc.length}
			data, err := io.ReadAll(r)
			if (err == nil) != tc.valid || int64(len(data)) > tc.length || body.closed != 1 || ctx.Err() != context.Canceled {
				t.Fatalf("stream length or ownership: %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "private") {
				t.Fatal("raw stream error escaped")
			}
			if tc.name == "wrapped cancellation" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("safe cancellation classification lost")
			}
			_ = r.Close()
			if body.closed != 1 {
				t.Fatal("body closed more than once")
			}
		})
	}
}

type recordingEOFWaiter struct {
	entered chan struct{}
	release chan struct{}
	reads   int
}

func (r *recordingEOFWaiter) Read(p []byte) (int, error) {
	r.reads++
	if r.reads == 1 {
		return copy(p, "hello"), nil
	}
	close(r.entered)
	<-r.release
	return 0, io.EOF
}

func TestZoomRecordingsFinalProbeRechecksContext(t *testing.T) {
	for _, name := range []string{"live", "canceled", "deadline"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			if name == "deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), time.Second)
			}
			defer cancel()
			probe := &recordingEOFWaiter{entered: make(chan struct{}), release: make(chan struct{})}
			defer func() {
				select {
				case <-probe.release:
				default:
					close(probe.release)
				}
			}()
			body := &recordingTrackedBody{reader: probe}
			r := &zoomRecordingBody{body: body, ctx: ctx, cancel: cancel, remaining: 5}
			type result struct {
				data []byte
				err  error
			}
			completed := make(chan result, 1)
			go func() { data, err := io.ReadAll(r); completed <- result{data, err} }()
			select {
			case <-probe.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("final EOF probe was not reached")
			}
			var want error
			switch name {
			case "canceled":
				cancel()
				want = context.Canceled
			case "deadline":
				<-ctx.Done()
				want = context.DeadlineExceeded
			}
			close(probe.release)
			select {
			case got := <-completed:
				if string(got.data) != "hello" || !errors.Is(got.err, want) {
					t.Fatalf("final probe completion: got %v, want %v", got.err, want)
				}
				if want != nil {
					var failure *ProviderError
					if !errors.As(got.err, &failure) || !failure.RetryableRead {
						t.Fatal("safe read classification missing")
					}
				}
				_ = r.Close()
				if body.closed != 1 || probe.reads != 2 {
					t.Fatal("unexpected retry or body closure")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("final EOF probe did not complete")
			}
		})
	}
}

func TestZoomRecordingsURLsRejectCredentialAndAuthorityConfusion(t *testing.T) {
	for _, raw := range []string{
		"http://zoom.us/rec/download/id", "https://zoom.us.foreign.invalid/rec/download/id", "https://foreign.invalid/rec/download/id", "https://user@zoom.us/rec/download/id", "https://zoom.us:443/rec/download/id", "https://zoom.us/rec/download/id#fragment", "https://zoom.us/rec/download/../other", "https://zoom.us/rec/download/%2e%2e/other", "https://zoom.us/rec/download/id?access_token=private", "https://zoom.us/rec/download/id?x=1&x=2", "https://zoom.us/oauth/token", "https://127.0.0.1/rec/download/id",
	} {
		if _, err := zoomRecordingURL(raw); err == nil {
			t.Error("unsafe source URL accepted")
		}
	}
	for _, raw := range []string{"https://zoom.us/rec/download/file", "https://us02web.zoom.us/rec/web_download/file?signature=private", "https://us02web.zoom.us/rec/archive/download/file"} {
		if _, err := zoomRecordingURL(raw); err != nil {
			t.Error("approved source URL rejected")
		}
	}
}

func TestZoomRecordingsMetadataBudgetsAndDuplicates(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"duplicate decoded key", `{"account_id":"account-1","account_\u0069d":"foreign"}`},
		{"body limit", strings.Repeat("x", (1<<20)+1)},
		{"invalid JSON", `{"private":"detail"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			z := recordingFixture(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1); _, _ = io.WriteString(w, tc.body) })
			page, err := z.ReadOccurrence(context.Background(), recordingOccurrence)
			if err == nil || page.Files != nil || calls.Load() != 1 || strings.Contains(err.Error(), "private") {
				t.Fatalf("invalid metadata accepted: %v", err)
			}
		})
	}
	var calls atomic.Int64
	z := recordingFixture(t, func(http.ResponseWriter, *http.Request) { calls.Add(1) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := z.ReadOccurrence(ctx, recordingOccurrence); !errors.Is(err, context.Canceled) || calls.Load() != 0 {
		t.Fatalf("canceled read dispatched: %v", err)
	}
}
