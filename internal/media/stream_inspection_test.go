package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

func inspectionConfig() StreamInspectionConfig {
	c := streamTestConfig()
	return StreamInspectionConfig{AccountID: c.AccountID, Environment: c.Environment, APIToken: c.APIToken}
}

func inspectionClient(t *testing.T, transport http.RoundTripper) *StreamInspector {
	t.Helper()
	s, err := NewStreamInspector(inspectionConfig(), transport, func() time.Time { return streamTestNow })
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func inspectionStorageBody() []byte {
	return []byte(`{"success":true,"errors":[],"result":{"totalStorageMinutes":0.000001,"totalStorageMinutesLimit":10.123456,"videoCount":7},"private_diagnostic":"private-provider-data"}`)
}

func TestStreamInspectionStorageExactObservation(t *testing.T) {
	raw := inspectionStorageBody()
	body := &streamTestBody{Reader: bytes.NewReader(raw)}
	calls := 0
	s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != "GET" || req.URL.String() != "https://api.cloudflare.com/client/v4/accounts/"+inspectionConfig().AccountID+"/stream/storage-usage" || req.Header.Get("Authorization") != "Bearer "+inspectionConfig().APIToken {
			t.Fatal("storage scope changed")
		}
		deadline, ok := req.Context().Deadline()
		if !ok || time.Until(deadline) > streamTimeout {
			t.Fatal("missing request bound")
		}
		return streamTestReply(req, 200, raw, body), nil
	}))
	observation, err := s.StorageUsage(context.Background())
	if err != nil || calls != 1 || body.closed != 1 || observation.LimitMinutes != "10.123456" || observation.UsedMinutes != "0.000001" || observation.LimitMillis != 607407 || observation.UsedMillis != 1 || observation.VideoCount != 7 {
		t.Fatalf("exact storage observation: %v", err)
	}
	r := observation.Receipt
	sum := sha256.Sum256(raw)
	requestBytes, _ := json.Marshal([6]string{"stream-read-v1", inspectionConfig().AccountID, "test", "GET https://api.cloudflare.com", "/client/v4/accounts/" + inspectionConfig().AccountID + "/stream/storage-usage", ""})
	requestSum := sha256.Sum256(requestBytes)
	if r.Version != 1 || r.AccountID != inspectionConfig().AccountID || r.Environment != "test" || r.Query != "" || !r.StartedAt.Equal(streamTestNow) || !r.ObservedAt.Equal(streamTestNow) || !bytes.Equal(r.Response, raw) || r.ResponseSHA256 != hex.EncodeToString(sum[:]) || r.RequestSHA256 != hex.EncodeToString(requestSum[:]) {
		t.Fatal("observation lost its request or original response")
	}
	streamTestRedacted(t, observation, "private-provider-data", inspectionConfig().APIToken)
	streamTestRedacted(t, r, "private-provider-data")
	streamTestRedacted(t, s, inspectionConfig().APIToken)
	streamTestRedacted(t, inspectionConfig(), inspectionConfig().APIToken)
	observation.Receipt.Response[0] = 'x'
	if raw[0] != '{' {
		t.Fatal("response aliases transport bytes")
	}
}

func TestStreamInspectionStorageRefusals(t *testing.T) {
	for _, tc := range []struct{ name, result string }{
		{"missing-used", `{"totalStorageMinutesLimit":10,"videoCount":0}`},
		{"missing-limit", `{"totalStorageMinutes":0,"videoCount":0}`},
		{"missing-count", `{"totalStorageMinutes":0,"totalStorageMinutesLimit":10}`},
		{"null", `null`},
		{"wrong-type", `{"totalStorageMinutes":"0","totalStorageMinutesLimit":10,"videoCount":0}`},
		{"negative", `{"totalStorageMinutes":-1,"totalStorageMinutesLimit":10,"videoCount":0}`},
		{"zero-limit", `{"totalStorageMinutes":0,"totalStorageMinutesLimit":0,"videoCount":0}`},
		{"overflow", `{"totalStorageMinutes":0,"totalStorageMinutesLimit":999999999999999999999,"videoCount":0}`},
		{"exponent", `{"totalStorageMinutes":1e-6,"totalStorageMinutesLimit":10,"videoCount":0}`},
		{"fractional-count", `{"totalStorageMinutes":0,"totalStorageMinutesLimit":10,"videoCount":0.5}`},
		{"negative-count", `{"totalStorageMinutes":0,"totalStorageMinutesLimit":10,"videoCount":-1}`},
		{"creator-scope", `{"creator":"foreign","totalStorageMinutes":0,"totalStorageMinutesLimit":10,"videoCount":0}`},
		{"duplicate", `{"totalStorageMinutes":0,"totalStorageMinutes":1,"totalStorageMinutesLimit":10,"videoCount":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				return streamTestReply(req, 200, []byte(`{"success":true,"errors":[],"result":`+tc.result+`}`), nil), nil
			}))
			out, err := s.StorageUsage(context.Background())
			if !errors.Is(err, ErrUnavailable) || !reflect.DeepEqual(out, StreamStorageObservation{}) || calls != 1 {
				t.Fatal("invalid storage observation accepted or repeated")
			}
		})
	}
}

func TestStreamInspectionCopyCompleteness(t *testing.T) {
	r := streamTestRequest(t)
	request := StreamCopyInspection{AccountID: r.AccountID, CopyOperationID: r.OperationID, Binding: r.Binding}
	for _, tc := range []struct {
		name     string
		rows     int
		total    any
		complete bool
		refuse   bool
	}{
		{"unknown-empty", 0, nil, false, false},
		{"unknown-one", 1, nil, false, false},
		{"complete-empty", 0, 0, true, false},
		{"complete-one", 1, 1, true, false},
		{"complete-multiple", 2, 2, true, false},
		{"complete-bound", 1000, 1000, true, false},
		{"incomplete", 1, 2, false, false},
		{"over-search-bound", 1000, 1001, false, false},
		{"too-many-returned", 1001, 1001, false, true},
		{"contradictory", 1, 0, false, true},
		{"negative", 0, -1, false, true},
		{"fractional", 1, 1.5, false, true},
		{"string", 1, "1", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := make([]any, tc.rows)
			for i := range rows {
				v := streamTestVideo(r)
				v["uid"] = fmt.Sprintf("%032x", i+1)
				rows[i] = v
			}
			envelope := map[string]any{"success": true, "errors": []any{}, "result": rows, "result_info": map[string]int{"total_count": 0}, "range": 0}
			if tc.total != nil {
				envelope["total"] = tc.total
			}
			raw, err := json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				q := req.URL.Query()
				if req.Method != "GET" || req.URL.Host != "api.cloudflare.com" || req.URL.Path != "/client/v4/accounts/"+r.AccountID+"/stream" || q.Get("video_name") != r.Marker || q.Get("include_counts") != "true" || q.Get("asc") != "true" || q.Get("limit") != "1000" || len(q) != 4 {
					t.Fatal("original marker lookup changed or narrowed")
				}
				return streamTestReply(req, 200, raw, nil), nil
			}))
			out, err := s.InspectCopies(context.Background(), request)
			if tc.refuse {
				if !errors.Is(err, ErrUnavailable) || !reflect.DeepEqual(out, StreamCopyObservation{}) {
					t.Fatal("invalid inventory accepted")
				}
			} else if err != nil || out.Request != request || out.Marker != r.Marker || out.Page.Complete != tc.complete || len(out.Page.Assets) != tc.rows || (out.Page.Total == nil) != (tc.total == nil) || !bytes.Equal(out.Receipt.Response, raw) || !out.Page.ObservedAt.Equal(streamTestNow) {
				t.Fatalf("inventory completeness changed: %v", err)
			}
			if calls != 1 {
				t.Fatal("unexpected retry or pagination")
			}
		})
	}
}

func TestStreamInspectionCopyBindingRefusals(t *testing.T) {
	r := streamTestRequest(t)
	request := StreamCopyInspection{AccountID: r.AccountID, CopyOperationID: r.OperationID, Binding: r.Binding}
	for _, name := range []string{"duplicate", "foreign-account", "foreign-environment", "foreign-operation", "foreign-source", "foreign-generation", "foreign-marker"} {
		t.Run(name, func(t *testing.T) {
			row := streamTestVideo(r)
			meta := row["meta"].(map[string]string)
			rows := []any{row}
			switch name {
			case "duplicate":
				rows = append(rows, row)
			case "foreign-account":
				meta["lb_account_id"] = "other"
			case "foreign-environment":
				meta["lb_environment"] = "other"
			case "foreign-operation":
				meta["lb_copy_operation_id"] = "20000000-0000-4000-8000-000000000099"
			case "foreign-source":
				meta["lb_source_sha256"] = strings.Repeat("c", 64)
			case "foreign-generation":
				meta["lb_generation"] = "3"
			case "foreign-marker":
				meta["name"] = "foreign"
			}
			s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
				return streamTestReply(req, 200, streamTestEnvelope(t, rows), nil), nil
			}))
			out, err := s.InspectCopies(context.Background(), request)
			if !errors.Is(err, ErrUnavailable) || len(out.Page.Assets) != 0 || out.Page.Complete {
				t.Fatal("foreign or duplicate copy accepted")
			}
		})
	}
}

type inspectionBlockedBody struct {
	entered, closed     chan struct{}
	readOnce, closeOnce sync.Once
	closeCount          atomic.Int32
}

func (b *inspectionBlockedBody) Read([]byte) (int, error) {
	b.readOnce.Do(func() { close(b.entered) })
	<-b.closed
	return 0, io.ErrClosedPipe
}

func (b *inspectionBlockedBody) Close() error {
	b.closeCount.Add(1)
	b.closeOnce.Do(func() { close(b.closed) })
	return nil
}

func TestStreamInspectionCancellationAndSlots(t *testing.T) {
	var calls atomic.Int32
	bodies := []*inspectionBlockedBody{{entered: make(chan struct{}), closed: make(chan struct{})}, {entered: make(chan struct{}), closed: make(chan struct{})}}
	s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
		n := calls.Add(1)
		if n <= 2 {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: bodies[n-1], Request: req}, nil
		}
		return streamTestReply(req, 200, inspectionStorageBody(), nil), nil
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	results := make(chan error, 2)
	for i := range bodies {
		go func() { _, err := s.StorageUsage(ctx); results <- err }()
		select {
		case <-bodies[i].entered:
		case <-ctx.Done():
			t.Fatal("bounded read did not start")
		}
	}
	if _, err := s.StorageUsage(context.Background()); !errors.Is(err, ErrUnavailable) || calls.Load() != 2 {
		t.Fatal("occupied read slots dispatched another request")
	}
	cancel()
	for range bodies {
		select {
		case err := <-results:
			if !errors.Is(err, context.Canceled) {
				t.Fatal("body cancellation lost")
			}
		case <-time.After(time.Second):
			t.Fatal("canceled body was not closed")
		}
	}
	for _, body := range bodies {
		if body.closeCount.Load() != 1 {
			t.Fatal("owned body close count changed")
		}
	}
	if _, err := s.StorageUsage(context.Background()); err != nil || calls.Load() != 3 {
		t.Fatal("cancellation did not release slots")
	}
}

func TestStreamInspectionTransportFailures(t *testing.T) {
	for _, mode := range []string{"redirect", "retry", "oversize", "truncated", "nil-body", "typed-nil-body", "close-error", "transport-error"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			body := &inspectionErrorBody{Reader: bytes.NewReader(inspectionStorageBody())}
			s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				response := &http.Response{StatusCode: 200, Header: make(http.Header), Body: body, Request: req}
				switch mode {
				case "redirect":
					response.StatusCode = 302
					response.Header.Set("Location", "https://foreign.invalid/private-token")
				case "retry":
					response.StatusCode = 429
					response.Header.Set("Retry-After", "7")
				case "oversize":
					body.Reader = strings.NewReader(strings.Repeat(" ", (16<<10)+1))
				case "truncated":
					body.Reader = strings.NewReader(`{"success":true`)
				case "nil-body":
					response.Body = nil
				case "typed-nil-body":
					response.Body = (*inspectionErrorBody)(nil)
				case "close-error":
					body.closeErr = errors.New("private-close-error")
				case "transport-error":
					return response, errors.New("private-transport-error")
				}
				return response, nil
			}))
			out, err := s.StorageUsage(context.Background())
			var provider *ProviderError
			if !errors.As(err, &provider) || !provider.RetryableRead || provider.OutcomeUnknown || calls != 1 || !reflect.DeepEqual(out, StreamStorageObservation{}) {
				t.Fatal("read failure classification or attempt count changed")
			}
			if mode == "retry" && provider.RetryAfter != 7*time.Second {
				t.Fatal("retry hint lost")
			}
			if mode != "nil-body" && mode != "typed-nil-body" && body.closed != 1 {
				t.Fatal("failed response body was not closed exactly once")
			}
			streamTestRedacted(t, err, "private-provider-data", "private-token", "private-close-error", "private-transport-error", inspectionConfig().APIToken)
		})
	}
}

type inspectionErrorBody struct {
	io.Reader
	closed   int
	closeErr error
}

func (b *inspectionErrorBody) Close() error { b.closed++; return b.closeErr }

func TestStreamInspectionInputsAndFinalClock(t *testing.T) {
	var typedNil streamTestTransport
	if _, err := NewStreamInspector(inspectionConfig(), typedNil, func() time.Time { return streamTestNow }); !errors.Is(err, ErrValidation) {
		t.Fatal("typed nil transport accepted")
	}
	if _, err := NewStreamInspector(inspectionConfig(), nil, nil); !errors.Is(err, ErrValidation) {
		t.Fatal("nil clock accepted")
	}
	var absent *StreamInspector
	if _, err := absent.StorageUsage(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatal("nil inspector accepted")
	}
	calls := 0
	s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		return streamTestReply(req, 200, inspectionStorageBody(), nil), nil
	}))
	r := streamTestRequest(t)
	valid := StreamCopyInspection{AccountID: r.AccountID, CopyOperationID: r.OperationID, Binding: r.Binding}
	for _, change := range []func(*StreamCopyInspection){func(q *StreamCopyInspection) { q.AccountID = "foreign" }, func(q *StreamCopyInspection) { q.CopyOperationID = "" }, func(q *StreamCopyInspection) { q.Binding.Environment = "foreign" }, func(q *StreamCopyInspection) { q.Binding.SourceGeneration = 0 }} {
		request := valid
		change(&request)
		if _, err := s.InspectCopies(context.Background(), request); !errors.Is(err, ErrValidation) {
			t.Fatal("invalid original binding accepted")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.StorageUsage(ctx); !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatal("invalid or canceled request reached provider")
	}
	for _, final := range []time.Time{streamTestNow.Add(streamTimeout), streamTestNow.Add(-time.Nanosecond)} {
		clockCalls := 0
		s.now = func() time.Time {
			clockCalls++
			if clockCalls < 3 {
				return streamTestNow
			}
			return final
		}
		out, err := s.StorageUsage(context.Background())
		if !errors.Is(err, ErrUnavailable) || !reflect.DeepEqual(out, StreamStorageObservation{}) {
			t.Fatal("post-read clock bound ignored")
		}
	}
}

func TestStreamInspectionCancellationDuringFinalClock(t *testing.T) {
	for _, method := range []string{"storage", "copies"} {
		for _, cancellation := range []string{"cancel", "deadline"} {
			t.Run(method+"/"+cancellation, func(t *testing.T) {
				r := streamTestRequest(t)
				raw := inspectionStorageBody()
				if method == "copies" {
					var err error
					raw, err = json.Marshal(map[string]any{"success": true, "errors": []any{}, "result": []any{streamTestVideo(r)}, "total": 1})
					if err != nil {
						t.Fatal(err)
					}
				}
				var bodies []*streamTestBody
				s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
					body := &streamTestBody{Reader: bytes.NewReader(raw)}
					bodies = append(bodies, body)
					return streamTestReply(req, 200, raw, body), nil
				}))
				entered, release := make(chan struct{}), make(chan struct{})
				var releaseOnce sync.Once
				unblock := func() { releaseOnce.Do(func() { close(release) }) }
				clockCalls := 0
				s.now = func() time.Time {
					clockCalls++
					if clockCalls == 3 {
						close(entered)
						<-release
					}
					return streamTestNow
				}
				parent, stop := context.WithTimeout(context.Background(), 3*time.Second)
				defer stop()
				ctx, cancel := context.WithCancel(parent)
				want := context.Canceled
				if cancellation == "deadline" {
					cancel()
					ctx, cancel = context.WithTimeout(parent, 500*time.Millisecond)
					want = context.DeadlineExceeded
				}
				read := func(ctx context.Context) (bool, error) {
					if method == "storage" {
						out, err := s.StorageUsage(ctx)
						return reflect.DeepEqual(out, StreamStorageObservation{}), err
					}
					out, err := s.InspectCopies(ctx, StreamCopyInspection{AccountID: r.AccountID, CopyOperationID: r.OperationID, Binding: r.Binding})
					return reflect.DeepEqual(out, StreamCopyObservation{}), err
				}
				type result struct {
					zero bool
					err  error
				}
				results, done := make(chan result, 1), make(chan struct{})
				go func() {
					defer close(done)
					zero, err := read(ctx)
					results <- result{zero, err}
				}()
				defer func() {
					cancel()
					unblock()
					select {
					case <-done:
					case <-time.After(time.Second):
						t.Error("clock-gated read did not finish cleanup")
					}
				}()
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal("final clock was not entered before cancellation")
				}
				if len(bodies) != 1 || bodies[0].closed != 1 || len(s.slots) != 1 {
					t.Fatal("final clock did not follow one closed response with its slot retained")
				}
				if cancellation == "cancel" {
					cancel()
				}
				<-ctx.Done()
				if !errors.Is(ctx.Err(), want) {
					t.Fatal("original context did not reach the requested terminal condition")
				}
				unblock()
				select {
				case out := <-results:
					if !errors.Is(out.err, want) || !out.zero {
						t.Fatal("cancellation during final clock escaped as an observation")
					}
				case <-parent.Done():
					t.Fatal("final clock cancellation did not return")
				}
				<-done
				if len(bodies) != 1 || bodies[0].closed != 1 || len(s.slots) != 0 {
					t.Fatal("canceled final check repeated a GET, close or retained its slot")
				}
				if zero, err := read(parent); err != nil || zero || len(bodies) != 2 || bodies[1].closed != 1 || len(s.slots) != 0 {
					t.Fatal("subsequent valid read did not reuse the released slot")
				}
			})
		}
	}
}

func TestStreamInspectionTransportScope(t *testing.T) {
	path := "/client/v4/accounts/" + inspectionConfig().AccountID + "/stream/storage-usage"
	for _, mode := range []string{"method", "origin", "host", "path", "query", "encoded-path", "userinfo", "fragment", "body", "second-attempt", "missing-context"} {
		t.Run(mode, func(t *testing.T) {
			observation := &streamInspectionResponse{path: path, limit: 16 << 10}
			ctx := context.WithValue(context.Background(), streamInspectionKey{}, observation)
			request, err := http.NewRequestWithContext(ctx, "GET", "https://api.cloudflare.com"+path, nil)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "method":
				request.Method = "POST"
			case "origin":
				request.URL.Host = "foreign.invalid"
			case "host":
				request.Host = "foreign.invalid"
			case "path":
				request.URL.Path = "/client/v4/accounts/foreign/stream/storage-usage"
			case "query":
				request.URL.RawQuery = "creator=foreign"
			case "encoded-path":
				request.URL.RawPath = path
			case "userinfo":
				request.URL.User = url.User("foreign")
			case "fragment":
				request.URL.Fragment = "foreign"
			case "body":
				request.Body = io.NopCloser(strings.NewReader("foreign"))
			case "second-attempt":
				observation.attempted = true
			case "missing-context":
				request = request.WithContext(context.Background())
			}
			calls := 0
			transport := streamInspectionTransport{account: inspectionConfig().AccountID, base: streamTestTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, errors.New("unexpected dispatch")
			})}
			if response, err := transport.RoundTrip(request); !errors.Is(err, ErrUnavailable) || response != nil || calls != 0 {
				t.Fatal("transport scope mismatch reached provider")
			}
		})
	}
}

type inspectionReadSignal struct {
	io.ReadCloser
	entered chan struct{}
	once    sync.Once
}

func (b *inspectionReadSignal) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.entered) })
	return b.ReadCloser.Read(p)
}

func TestStreamInspectionHTTPOriginalDeadline(t *testing.T) {
	serverDone := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(serverDone)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	target, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	base := &http.Transport{ResponseHeaderTimeout: time.Second}
	defer base.CloseIdleConnections()
	entered := make(chan struct{})
	s := inspectionClient(t, streamTestTransport(func(request *http.Request) (*http.Response, error) {
		local := request.Clone(request.Context())
		local.URL.Scheme, local.URL.Host, local.Host = target.Scheme, target.Host, target.Host
		response, err := base.RoundTrip(local)
		if err == nil {
			response.Body = &inspectionReadSignal{ReadCloser: response.Body, entered: entered}
		}
		return response, err
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := s.StorageUsage(ctx); result <- err }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("HTTP body was not entered before original deadline")
	}
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("original HTTP deadline lost")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("HTTP body outlived original request deadline")
	}
	select {
	case <-serverDone:
	case <-time.After(time.Second):
		t.Fatal("owned HTTP connection remained open")
	}
	if len(s.slots) != 0 {
		t.Fatal("expired HTTP request retained a slot")
	}
}
