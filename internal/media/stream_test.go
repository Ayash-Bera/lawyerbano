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
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

const streamTestUID = "0123456789abcdef0123456789abcdef"

var streamTestNow = time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)

type streamTestTransport func(*http.Request) (*http.Response, error)

func (f streamTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type streamTestBody struct {
	io.Reader
	closed int
}

func (r *streamTestBody) Close() error { r.closed++; return nil }

func streamTestConfig() StreamConfig {
	return StreamConfig{AccountID: strings.Repeat("a", 32), Environment: "test", APIToken: "private-stream-api-token", SourceOrigin: "https://media-source.invalid"}
}

func streamTestRequest(t *testing.T) StreamCreate {
	t.Helper()
	source := live.RecordingIdentity{AccountID: "zoom-account", OwnerID: "owner", MeetingID: "123456789", OccurrenceID: "/occurrence+/=", FileID: "file-opaque"}
	key, err := SourceKey("test", source)
	if err != nil {
		t.Fatal(err)
	}
	binding := Binding{Environment: "test", RecordingID: "20000000-0000-4000-8000-000000000001", PartID: "20000000-0000-4000-8000-000000000002", SourceKey: key, SourceSHA256: strings.Repeat("b", 64), Generation: 2, SourceGeneration: 1}
	account := streamTestConfig().AccountID
	op := "20000000-0000-4000-8000-000000000003"
	object := ObjectSpec{Environment: "test", SourceKey: key, Bucket: "private-source", Key: "recording/source", Source: source, SourceValidator: "source-validator", Generation: 1, Size: 1024}
	verified := SourceObject{Receipt: ObjectReceipt{Object: object, ETag: "etag", Size: 1024, ObservedAt: streamTestNow.Add(-time.Minute)}, SHA256: binding.SourceSHA256, VerifiedAt: streamTestNow.Add(-time.Second)}
	request := StreamCreate{Binding: binding, OperationID: op, AccountID: account, RequireSignedURLs: true}
	request.Marker = streamTestMarker(account, binding, op)
	request.Source = PrivateSourceURL{URL: "https://media-source.invalid/v1/media/source/private-grant_1", Object: verified, AccountID: account, CopyOperationID: op, Binding: binding, ExpiresAt: streamTestNow.Add(15 * time.Minute)}
	if err := ValidatePrivateCreate(request, streamTestNow); err != nil {
		t.Fatal("invalid source fixture")
	}
	return request
}

func streamTestMarker(account string, b Binding, op string) string {
	encoded, _ := json.Marshal([]string{"lb-stream-copy-v1", account, b.Environment, b.RecordingID, b.PartID, b.SourceKey, b.SourceSHA256, strconv.FormatUint(b.SourceGeneration, 10), strconv.FormatUint(b.Generation, 10), op})
	sum := sha256.Sum256(encoded)
	return "lbm1_" + hex.EncodeToString(sum[:])
}

func streamTestMeta(r StreamCreate) map[string]string {
	return map[string]string{"name": r.Marker, "lb_schema": "1", "lb_account_id": r.AccountID, "lb_environment": r.Binding.Environment, "lb_recording_id": r.Binding.RecordingID, "lb_part_id": r.Binding.PartID, "lb_source_key": r.Binding.SourceKey, "lb_source_sha256": r.Binding.SourceSHA256, "lb_source_generation": strconv.FormatUint(r.Binding.SourceGeneration, 10), "lb_generation": strconv.FormatUint(r.Binding.Generation, 10), "lb_copy_operation_id": r.OperationID}
}

func streamTestVideo(r StreamCreate) map[string]any {
	return map[string]any{"uid": streamTestUID, "meta": streamTestMeta(r), "readyToStream": true, "requireSignedURLs": true, "duration": 120.5, "input": map[string]any{"width": 1920, "height": 1080}, "status": map[string]any{"state": "ready", "pctComplete": "100.00000000000000000001"}}
}

func streamTestEnvelope(t *testing.T, result any) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"success": true, "errors": []any{}, "messages": []any{}, "result": result})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func streamTestReply(r *http.Request, status int, raw []byte, body *streamTestBody) *http.Response {
	if body == nil {
		body = &streamTestBody{Reader: bytes.NewReader(raw)}
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: body, Request: r}
}

func streamTestClient(t *testing.T, transport http.RoundTripper, clock func() time.Time) *Stream {
	t.Helper()
	client, err := NewStream(streamTestConfig(), transport, clock)
	if err != nil || client == nil {
		t.Fatalf("valid constructor: %v", err)
	}
	return client
}

func streamTestRedacted(t *testing.T, value any, secrets ...string) {
	t.Helper()
	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("value", "value", value)
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal("cannot encode redacted value")
	}
	for _, output := range []string{fmt.Sprint(value), fmt.Sprintf("%+v", value), fmt.Sprintf("%#v", value), string(encoded), log.String()} {
		for _, secret := range secrets {
			if secret != "" && strings.Contains(output, secret) {
				t.Fatal("private value escaped formatting")
			}
		}
	}
}

func TestStreamProviderMarkerAndConstructor(t *testing.T) {
	r := streamTestRequest(t)
	got, err := StreamCopyMarker(r.AccountID, r.Binding, r.OperationID)
	if err != nil || got != r.Marker {
		t.Fatalf("marker: %v", err)
	}
	for _, change := range []func(*Binding){func(b *Binding) { b.Environment = "stage" }, func(b *Binding) { b.Generation++ }, func(b *Binding) { b.SourceGeneration++ }, func(b *Binding) { b.PartID = b.RecordingID }, func(b *Binding) { b.SourceSHA256 = strings.Repeat("c", 64) }} {
		binding := r.Binding
		change(&binding)
		if other, e := StreamCopyMarker(r.AccountID, binding, r.OperationID); e != nil || other == got {
			t.Fatal("marker lost immutable input")
		}
	}
	if _, err = StreamCopyMarker(r.AccountID, r.Binding, "opaque-operation"); !errors.Is(err, ErrValidation) {
		t.Fatal("invalid operation accepted")
	}
	calls := 0
	transport := streamTestTransport(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("private transport diagnostic")
	})
	client := streamTestClient(t, transport, func() time.Time { return streamTestNow })
	if calls != 0 {
		t.Fatal("constructor dispatched")
	}
	streamTestRedacted(t, streamTestConfig(), streamTestConfig().APIToken)
	streamTestRedacted(t, client, streamTestConfig().APIToken)
	for _, change := range []func(*StreamConfig){func(c *StreamConfig) { c.AccountID = "" }, func(c *StreamConfig) { c.Environment = "bad/env" }, func(c *StreamConfig) { c.APIToken = "" }, func(c *StreamConfig) { c.SourceOrigin = "http://media-source.invalid" }, func(c *StreamConfig) { c.SourceOrigin += "/path" }, func(c *StreamConfig) { c.SourceOrigin += "?query" }} {
		config := streamTestConfig()
		change(&config)
		if c, e := NewStream(config, transport, func() time.Time { return streamTestNow }); e == nil || c != nil {
			t.Fatal("invalid config accepted")
		}
	}
	if c, e := NewStream(streamTestConfig(), transport, nil); e == nil || c != nil {
		t.Fatal("missing clock accepted")
	}
	if c, e := NewStream(streamTestConfig(), nil, func() time.Time { return streamTestNow }); e != nil || c == nil {
		t.Fatal("private default transport unavailable")
	}
	if calls != 0 {
		t.Fatal("constructor performed I/O")
	}
}

func TestStreamProviderPrivateCopyAndIndependentRead(t *testing.T) {
	t.Setenv("CLOUDFLARE_API_TOKEN", "ambient-credential")
	t.Setenv("CLOUDFLARE_API_BASE_URL", "https://foreign.invalid/")
	t.Setenv("CLOUDFLARE_API_KEY", "ambient-key")
	r := streamTestRequest(t)
	var methods []string
	var bodies []*streamTestBody
	clock := streamTestNow
	client := streamTestClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
		methods = append(methods, req.Method)
		if req.URL.Scheme != "https" || req.URL.Host != "api.cloudflare.com" || req.Header.Get("Authorization") != "Bearer "+streamTestConfig().APIToken || req.Header.Get("X-Auth-Key") != "" {
			t.Fatal("fixed authority changed")
		}
		deadline, ok := req.Context().Deadline()
		if !ok || time.Until(deadline) > 8*time.Second || time.Until(deadline) <= 0 {
			t.Fatal("missing bounded context")
		}
		path := "/client/v4/accounts/" + r.AccountID + "/stream/"
		if req.Method == http.MethodPost {
			if req.URL.Path != path+"copy" {
				t.Fatal("wrong copy endpoint")
			}
			var body struct {
				Input  string            `json:"input"`
				Signed bool              `json:"requireSignedURLs"`
				Meta   map[string]string `json:"meta"`
			}
			decoder := json.NewDecoder(req.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&body); err != nil || body.Input != r.Source.URL || !body.Signed || !reflect.DeepEqual(body.Meta, streamTestMeta(r)) {
				t.Fatal("private copy payload mismatch")
			}
		} else if req.Method != http.MethodGet || req.URL.Path != path+streamTestUID {
			t.Fatal("unexpected SDK request")
		}
		clock = clock.Add(time.Second)
		body := &streamTestBody{Reader: bytes.NewReader(streamTestEnvelope(t, streamTestVideo(r)))}
		bodies = append(bodies, body)
		return streamTestReply(req, 200, nil, body), nil
	}), func() time.Time { return clock })
	asset, err := client.CreatePrivate(context.Background(), r)
	if err != nil || asset.UID != streamTestUID || asset.Binding != r.Binding || asset.Marker != r.Marker || asset.AccountID != r.AccountID || !asset.ObservedAt.Equal(clock) {
		t.Fatalf("copy binding: %v", err)
	}
	if !reflect.DeepEqual(methods, []string{"POST"}) {
		t.Fatal("copy retried or secretly read back")
	}
	if asset.PctComplete != "100.00000000000000000001" || asset.SignedOnly == nil || !*asset.SignedOnly || asset.ReadyToStream == nil || !*asset.ReadyToStream || asset.DurationSeconds == nil || *asset.DurationSeconds != 120.5 || asset.Width == nil || *asset.Width != 1920 {
		t.Fatal("observed fields changed")
	}
	if _, err = client.ReadAsset(context.Background(), streamTestUID); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(methods, []string{"POST", "GET"}) {
		t.Fatal("independent read missing")
	}
	for _, body := range bodies {
		if body.closed != 1 {
			t.Fatal("body closure mismatch")
		}
	}
}

func TestStreamProviderRejectsUnboundCreateBeforeDispatch(t *testing.T) {
	changes := []func(*StreamCreate){
		func(r *StreamCreate) { r.RequireSignedURLs = false }, func(r *StreamCreate) { r.AllowDownload = true },
		func(r *StreamCreate) { r.AccountID = "other" }, func(r *StreamCreate) { r.Binding.Environment = "other" },
		func(r *StreamCreate) { r.OperationID = r.Binding.PartID }, func(r *StreamCreate) { r.Marker += "0" },
		func(r *StreamCreate) { r.Source.ExpiresAt = streamTestNow }, func(r *StreamCreate) { r.Source.ExpiresAt = streamTestNow.Add(15*time.Minute + time.Second) },
		func(r *StreamCreate) { r.Source.Object.SHA256 = strings.Repeat("c", 64) }, func(r *StreamCreate) { r.Source.Binding.SourceGeneration++ },
	}
	for _, bad := range []string{"https://foreign.invalid/v1/media/source/grant", "https://media-source.invalid/v1/media/source/", "https://media-source.invalid/v1/media/source/a/b", "https://media-source.invalid/v1/media/source/%61", "https://media-source.invalid/v1/media/source/..", "https://media-source.invalid/v1/media/source/grant?token=x", "https://media-source.invalid/v1/media/source/grant#fragment", "https://user@media-source.invalid/v1/media/source/grant", "https://media-source.invalid:443/v1/media/source/grant"} {
		changes = append(changes, func(r *StreamCreate) { r.Source.URL = bad })
	}
	calls := 0
	client := streamTestClient(t, streamTestTransport(func(*http.Request) (*http.Response, error) { calls++; return nil, errors.New("unexpected dispatch") }), func() time.Time { return streamTestNow })
	for i, change := range changes {
		r := streamTestRequest(t)
		change(&r)
		if got, err := client.CreatePrivate(context.Background(), r); !errors.Is(err, ErrValidation) || got.UID != "" {
			t.Fatalf("invalid create %d", i)
		}
	}
	if calls != 0 {
		t.Fatal("invalid input dispatched")
	}
}

func TestStreamProviderNullableAndExactReadback(t *testing.T) {
	r := streamTestRequest(t)
	for _, state := range []string{"absent", "null", "false", "sentinel", "future"} {
		t.Run(state, func(t *testing.T) {
			video := streamTestVideo(r)
			switch state {
			case "absent":
				delete(video, "readyToStream")
				delete(video, "requireSignedURLs")
				delete(video, "duration")
				delete(video, "input")
			case "null":
				video["readyToStream"], video["requireSignedURLs"], video["duration"], video["input"] = nil, nil, nil, nil
			case "false":
				video["readyToStream"], video["requireSignedURLs"] = false, false
			case "sentinel":
				video["duration"] = -1
				video["input"] = map[string]any{"width": -1, "height": -1}
			case "future":
				video["status"] = map[string]any{"state": "future_state", "pctComplete": json.Number("12.000000000000000001")}
			}
			client := streamTestClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
				return streamTestReply(req, 200, streamTestEnvelope(t, video), nil), nil
			}), func() time.Time { return streamTestNow })
			a, err := client.ReadAsset(context.Background(), streamTestUID)
			if err != nil {
				t.Fatal(err)
			}
			if (state == "absent" || state == "null") && (a.ReadyToStream != nil || a.SignedOnly != nil || a.DurationSeconds != nil || a.Width != nil || a.Height != nil) {
				t.Fatal("unknown fields filled")
			}
			if state == "false" && (a.ReadyToStream == nil || *a.ReadyToStream || a.SignedOnly == nil || *a.SignedOnly) {
				t.Fatal("false privacy lost")
			}
			if state == "sentinel" && (a.DurationSeconds != nil || a.Width != nil || a.Height != nil) {
				t.Fatal("unknown sentinel became a number")
			}
			if state == "future" && (a.State != "future_state" || a.PctComplete != "12.000000000000000001") {
				t.Fatal("future state or progress text changed")
			}
		})
	}
	for i, change := range []func(map[string]any){func(v map[string]any) { v["uid"] = strings.Repeat("f", 32) }, func(v map[string]any) { delete(v, "meta") }, func(v map[string]any) { v["meta"].(map[string]string)["lb_account_id"] = "other" }, func(v map[string]any) { v["meta"].(map[string]string)["lb_environment"] = "other" }, func(v map[string]any) { v["meta"].(map[string]string)["lb_generation"] = "02" }, func(v map[string]any) { v["meta"].(map[string]string)["name"] += "0" }, func(v map[string]any) { delete(v, "status") }, func(v map[string]any) { v["status"] = map[string]any{"state": "ready"} }, func(v map[string]any) { v["readyToStream"] = "true" }, func(v map[string]any) { v["input"] = map[string]any{"width": 1.5} }, func(v map[string]any) { v["duration"] = -2 }} {
		video := streamTestVideo(r)
		change(video)
		client := streamTestClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
			return streamTestReply(req, 200, streamTestEnvelope(t, video), nil), nil
		}), func() time.Time { return streamTestNow })
		if a, err := client.ReadAsset(context.Background(), streamTestUID); err == nil || a.UID != "" {
			t.Fatalf("conflicting readback %d accepted", i)
		}
	}
}

func TestStreamProviderDiscoveryNeverInventsCompleteness(t *testing.T) {
	r := streamTestRequest(t)
	lookup := StreamLookup{AccountID: r.AccountID, Marker: r.Marker, From: streamTestNow.Add(-24 * time.Hour), Until: streamTestNow}
	for _, count := range []int{0, 1, 2, 1000, 1001} {
		t.Run(strconv.Itoa(count), func(t *testing.T) {
			rows := make([]any, count)
			for i := range rows {
				v := streamTestVideo(r)
				v["uid"] = fmt.Sprintf("%032x", i+1)
				rows[i] = v
			}
			calls := 0
			client := streamTestClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				query := req.URL.Query()
				if req.Method != "GET" || req.URL.Path != "/client/v4/accounts/"+r.AccountID+"/stream" || query.Get("video_name") != r.Marker || query.Get("start") != lookup.From.Format(time.RFC3339) || query.Get("end") != lookup.Until.Format(time.RFC3339) || query.Get("include_counts") != "true" || query.Get("limit") != "1000" || query.Get("asc") != "true" || len(query) != 6 {
					t.Fatal("discovery query changed")
				}
				raw := streamTestEnvelope(t, rows)
				raw = bytes.Replace(raw, []byte(`"success":true`), []byte(`"result_info":{"total_count":1000},"success":true`), 1)
				return streamTestReply(req, 200, raw, nil), nil
			}), func() time.Time { return streamTestNow })
			page, err := client.FindCopies(context.Background(), lookup)
			if count > 1000 {
				if err == nil || len(page.Assets) != 0 {
					t.Fatal("list cap ignored")
				}
			} else if err != nil || len(page.Assets) != count || page.Total != nil || page.Complete || !page.ObservedAt.Equal(streamTestNow) {
				t.Fatalf("discovery evidence: %v", err)
			}
			if calls != 1 {
				t.Fatal("discovery silently paginated")
			}
		})
	}
	for _, mode := range []string{"duplicate", "foreign"} {
		first, second := streamTestVideo(r), streamTestVideo(r)
		if mode == "foreign" {
			second["uid"] = strings.Repeat("f", 32)
			second["meta"].(map[string]string)["name"] = "foreign-marker"
		}
		client := streamTestClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
			return streamTestReply(req, 200, streamTestEnvelope(t, []any{first, second}), nil), nil
		}), func() time.Time { return streamTestNow })
		if p, e := client.FindCopies(context.Background(), lookup); e == nil || len(p.Assets) != 0 {
			t.Fatal("conflicting discovery accepted")
		}
	}
}

func TestStreamProviderReadInputsAndFailures(t *testing.T) {
	r := streamTestRequest(t)
	calls := 0
	client := streamTestClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		response := streamTestReply(req, 429, []byte(`{"success":false,"errors":[{"code":1000,"message":"private-read-diagnostic"}]}`), nil)
		response.Header.Set("Retry-After", "7")
		return response, nil
	}), func() time.Time { return streamTestNow })
	for _, uid := range []string{"", strings.ToUpper(streamTestUID), "../foreign", streamTestUID + "?x=1"} {
		if _, err := client.ReadAsset(context.Background(), uid); !errors.Is(err, ErrValidation) {
			t.Fatal("invalid read UID accepted")
		}
	}
	valid := StreamLookup{AccountID: r.AccountID, Marker: r.Marker, From: streamTestNow.Add(-time.Hour), Until: streamTestNow}
	for _, change := range []func(*StreamLookup){func(q *StreamLookup) { q.AccountID = "foreign" }, func(q *StreamLookup) { q.Marker = "" }, func(q *StreamLookup) { q.From = time.Time{} }, func(q *StreamLookup) { q.Until = q.From }, func(q *StreamLookup) { q.Until = q.From.AddDate(0, 1, 1) }, func(q *StreamLookup) { q.From = q.From.In(time.FixedZone("offset", 3600)) }} {
		query := valid
		change(&query)
		if _, err := client.FindCopies(context.Background(), query); !errors.Is(err, ErrValidation) {
			t.Fatal("invalid fixed discovery window accepted")
		}
	}
	if calls != 0 {
		t.Fatal("invalid read dispatched")
	}
	_, err := client.ReadAsset(context.Background(), streamTestUID)
	var provider *ProviderError
	if !errors.As(err, &provider) || provider.HTTPStatus != 429 || !provider.RetryableRead || provider.OutcomeUnknown || provider.RetryAfter != 7*time.Second || calls != 1 {
		t.Fatal("read classification or retry policy changed")
	}
	streamTestRedacted(t, err, "private-read-diagnostic")
	var missing *Stream
	if _, err := missing.ReadAsset(context.Background(), streamTestUID); !errors.Is(err, ErrUnavailable) {
		t.Fatal("missing client accepted")
	}
}

func TestStreamProviderExactWindowAndOpaqueGrant(t *testing.T) {
	r := streamTestRequest(t)
	r.Source.URL = "https://media-source.invalid/v1/media/source/opaque+grant=="
	lookup := StreamLookup{AccountID: r.AccountID, Marker: r.Marker, From: streamTestNow.Add(-time.Hour + 123456789*time.Nanosecond), Until: streamTestNow.Add(987654321 * time.Nanosecond)}
	calls := 0
	client := streamTestClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method == "POST" {
			var body map[string]any
			if json.NewDecoder(req.Body).Decode(&body) != nil || body["input"] != r.Source.URL {
				t.Fatal("opaque grant changed")
			}
			return streamTestReply(req, 200, streamTestEnvelope(t, streamTestVideo(r)), nil), nil
		}
		if req.URL.Query().Get("start") != lookup.From.Format(time.RFC3339Nano) || req.URL.Query().Get("end") != lookup.Until.Format(time.RFC3339Nano) {
			t.Fatal("fixed lookup window was truncated")
		}
		return streamTestReply(req, 200, streamTestEnvelope(t, []any{}), nil), nil
	}), func() time.Time { return streamTestNow })
	if _, err := client.CreatePrivate(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if _, err := client.FindCopies(context.Background(), lookup); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatal("unexpected copy or discovery attempt")
	}
}

func TestStreamProviderUnsafeResponsesAndUnknownMutations(t *testing.T) {
	r := streamTestRequest(t)
	valid := streamTestEnvelope(t, streamTestVideo(r))
	variants := []struct {
		name   string
		status int
		raw    []byte
	}{
		{"success_false", 200, []byte(`{"success":false,"errors":[],"result":{}}`)},
		{"errors", 200, []byte(`{"success":true,"errors":[{"code":1000,"message":"private-provider-detail"}],"result":{}}`)},
		{"duplicate", 200, bytes.Replace(valid, []byte(`"success":true`), []byte(`"success":true,"success":false`), 1)},
		{"trailing", 200, append(append([]byte{}, valid...), []byte(` {}`)...)},
		{"truncated", 200, valid[:len(valid)-1]},
		{"oversized", 200, bytes.Repeat([]byte(" "), (4<<20)+1)},
		{"depth", 200, []byte(`{"success":true,"errors":[],"result":` + strings.Repeat("[", 65) + "0" + strings.Repeat("]", 65) + "}")},
		{"redirect", 302, valid},
	}
	for _, code := range []int{400, 409, 413, 429, 500, 503} {
		variants = append(variants, struct {
			name   string
			status int
			raw    []byte
		}{strconv.Itoa(code), code, []byte(`{"success":false,"errors":[{"code":1000,"message":"private-provider-detail"}]}`)})
	}
	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			calls := 0
			body := &streamTestBody{Reader: bytes.NewReader(v.raw)}
			client := streamTestClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				res := streamTestReply(req, v.status, nil, body)
				res.Header.Set("Retry-After", "999999999")
				res.Header.Set("Location", "https://foreign.invalid/private-location")
				return res, nil
			}), func() time.Time { return streamTestNow })
			asset, err := client.CreatePrivate(context.Background(), r)
			var provider *ProviderError
			if err == nil || asset.UID != "" || !errors.As(err, &provider) || !provider.OutcomeUnknown || errors.Is(err, ErrCapacity) || provider.RetryAfter > time.Hour || provider.RetryAfter < 0 {
				t.Fatal("ambiguous create classification lost")
			}
			if calls != 1 || body.closed != 1 {
				t.Fatal("request retry or response leak")
			}
			streamTestRedacted(t, err, "private-provider-detail", "private-location", r.Source.URL, streamTestConfig().APIToken)
		})
	}
}

type streamTestEOFProbe struct {
	raw              []byte
	entered, release chan struct{}
}

func (r *streamTestEOFProbe) Read(p []byte) (int, error) {
	if len(r.raw) > 0 {
		n := copy(p, r.raw)
		r.raw = r.raw[n:]
		return n, nil
	}
	close(r.entered)
	<-r.release
	return 0, io.EOF
}

func TestStreamProviderCancellationAtResponseCompletion(t *testing.T) {
	for _, stage := range []string{"before", "during", "deadline", "transport"} {
		t.Run(stage, func(t *testing.T) {
			r := streamTestRequest(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if stage == "deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), time.Second)
				defer cancel()
			}
			probe := &streamTestEOFProbe{raw: streamTestEnvelope(t, streamTestVideo(r)), entered: make(chan struct{}), release: make(chan struct{})}
			defer func() {
				select {
				case <-probe.release:
				default:
					close(probe.release)
				}
			}()
			body := &streamTestBody{Reader: probe}
			calls := 0
			client := streamTestClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if stage == "transport" {
					cancel()
					return nil, errors.New("private-transport-failure")
				}
				return streamTestReply(req, 200, nil, body), nil
			}), func() time.Time { return streamTestNow })
			if stage == "before" {
				cancel()
			}
			done := make(chan error, 1)
			go func() { _, err := client.CreatePrivate(ctx, r); done <- err }()
			want := context.Canceled
			if stage == "during" || stage == "deadline" {
				select {
				case <-probe.entered:
				case <-time.After(3 * time.Second):
					t.Fatal("response EOF wait not reached")
				}
				if stage == "deadline" {
					<-ctx.Done()
					want = context.DeadlineExceeded
				} else {
					cancel()
				}
				close(probe.release)
			}
			select {
			case err := <-done:
				if !errors.Is(err, want) {
					t.Fatalf("context sentinel: %v", err)
				}
				if stage == "before" {
					if calls != 0 {
						t.Fatal("canceled request dispatched")
					}
				} else {
					var p *ProviderError
					if calls != 1 || !errors.As(err, &p) || !p.OutcomeUnknown {
						t.Fatal("interrupted mutation lost uncertainty")
					}
				}
				if (stage == "during" || stage == "deadline") && body.closed != 1 {
					t.Fatal("response not closed once")
				}
				streamTestRedacted(t, err, "private-transport-failure")
			case <-time.After(3 * time.Second):
				t.Fatal("canceled response did not return")
			}
		})
	}
}
