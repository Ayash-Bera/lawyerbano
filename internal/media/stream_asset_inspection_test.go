package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func assetInspectionRequest(t *testing.T) StreamAssetInspection {
	r := streamTestRequest(t)
	return StreamAssetInspection{AccountID: r.AccountID, UID: streamTestUID, CopyOperationID: r.OperationID, Binding: r.Binding}
}

func TestStreamAssetInspectionExactObservation(t *testing.T) {
	r := streamTestRequest(t)
	request := assetInspectionRequest(t)
	video := streamTestVideo(r)
	video["private_diagnostic"] = "private-asset-diagnostic"
	raw := streamTestEnvelope(t, video)
	body := &streamTestBody{Reader: bytes.NewReader(raw)}
	calls := 0
	path := "/client/v4/accounts/" + request.AccountID + "/stream/" + request.UID
	s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != "GET" || req.URL.String() != "https://api.cloudflare.com"+path || req.Header.Get("Authorization") != "Bearer "+inspectionConfig().APIToken {
			t.Fatal("asset read scope changed")
		}
		deadline, ok := req.Context().Deadline()
		if !ok || time.Until(deadline) > streamTimeout {
			t.Fatal("asset read lost its original bound")
		}
		return streamTestReply(req, 200, raw, body), nil
	}))
	out, err := s.InspectAsset(context.Background(), request)
	if err != nil || calls != 1 || body.closed != 1 || len(s.slots) != 0 || out.Request != request || out.Asset.Binding != request.Binding || out.Asset.UID != request.UID || out.Asset.Marker != r.Marker || out.Asset.ObservedAt != streamTestNow {
		t.Fatalf("exact asset observation: %v", err)
	}
	sum := sha256.Sum256(raw)
	requestRaw, _ := json.Marshal([6]string{"stream-read-v1", request.AccountID, request.Binding.Environment, "GET https://api.cloudflare.com", path, ""})
	requestSum := sha256.Sum256(requestRaw)
	if out.Receipt.Path != path || out.Receipt.Query != "" || out.Receipt.ResponseSHA256 != hex.EncodeToString(sum[:]) || out.Receipt.RequestSHA256 != hex.EncodeToString(requestSum[:]) || !bytes.Equal(out.Receipt.Response, raw) {
		t.Fatal("asset observation lost exact request or response bytes")
	}
	streamTestRedacted(t, out, "private-asset-diagnostic", inspectionConfig().APIToken)
	out.Receipt.Response[0] = 'x'
	if raw[0] != '{' {
		t.Fatal("asset observation aliases provider bytes")
	}
}

func TestStreamAssetInspectionRefusesChangedIdentity(t *testing.T) {
	for name, change := range map[string]func(map[string]any){
		"uid":     func(v map[string]any) { v["uid"] = strings.Repeat("d", 32) },
		"account": func(v map[string]any) { v["meta"].(map[string]string)["lb_account_id"] = "foreign" },
		"operation": func(v map[string]any) {
			r := streamTestRequest(t)
			r.OperationID = recordingID
			r.Marker = streamTestMarker(r.AccountID, r.Binding, r.OperationID)
			v["meta"] = streamTestMeta(r)
		},
		"marker": func(v map[string]any) { v["meta"].(map[string]string)["name"] = "foreign" },
		"generation": func(v map[string]any) {
			r := streamTestRequest(t)
			r.Binding.Generation++
			r.Marker = streamTestMarker(r.AccountID, r.Binding, r.OperationID)
			v["meta"] = streamTestMeta(r)
		},
	} {
		t.Run(name, func(t *testing.T) {
			video := streamTestVideo(streamTestRequest(t))
			change(video)
			raw := streamTestEnvelope(t, video)
			body := &streamTestBody{Reader: bytes.NewReader(raw)}
			calls := 0
			s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				return streamTestReply(req, 200, raw, body), nil
			}))
			out, err := s.InspectAsset(context.Background(), assetInspectionRequest(t))
			if !errors.Is(err, ErrUnavailable) || !reflect.DeepEqual(out, StreamAssetObservation{}) || calls != 1 || body.closed != 1 || len(s.slots) != 0 {
				t.Fatal("changed asset identity accepted, retried or retained resources")
			}
		})
	}
}

func TestStreamAssetInspectionTransportRejectsOtherPathsAndQueries(t *testing.T) {
	base := "/client/v4/accounts/" + inspectionConfig().AccountID + "/stream/"
	for _, tc := range []struct{ suffix, query string }{
		{streamTestUID + "/downloads", ""},
		{"../stream/" + streamTestUID, ""},
		{streamTestUID, "include_counts=true"},
		{"", ""},
	} {
		t.Run(tc.suffix+tc.query, func(t *testing.T) {
			observation := &streamInspectionResponse{path: base + tc.suffix, query: tc.query, limit: streamResponseLimit}
			ctx := context.WithValue(context.Background(), streamInspectionKey{}, observation)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.cloudflare.com"+observation.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.URL.RawQuery = tc.query
			calls := 0
			transport := streamInspectionTransport{account: inspectionConfig().AccountID, base: streamTestTransport(func(*http.Request) (*http.Response, error) { calls++; return nil, ErrUnavailable })}
			response, err := transport.RoundTrip(req)
			if !errors.Is(err, ErrUnavailable) || response != nil || calls != 0 || observation.attempted {
				t.Fatal("asset observation authorized an unrelated request")
			}
		})
	}
}

func TestStreamAssetInspectionInvalidExpectationsMakeNoCall(t *testing.T) {
	for name, change := range map[string]func(*StreamAssetInspection){
		"uid":         func(r *StreamAssetInspection) { r.UID = "../storage-usage" },
		"account":     func(r *StreamAssetInspection) { r.AccountID = "foreign" },
		"operation":   func(r *StreamAssetInspection) { r.CopyOperationID = "" },
		"environment": func(r *StreamAssetInspection) { r.Binding.Environment = "foreign" },
	} {
		t.Run(name, func(t *testing.T) {
			r := assetInspectionRequest(t)
			change(&r)
			calls := 0
			s := inspectionClient(t, streamTestTransport(func(*http.Request) (*http.Response, error) { calls++; return nil, ErrUnavailable }))
			out, err := s.InspectAsset(context.Background(), r)
			if !errors.Is(err, ErrValidation) || !reflect.DeepEqual(out, StreamAssetObservation{}) || calls != 0 || len(s.slots) != 0 {
				t.Fatal("invalid asset expectation reached transport")
			}
		})
	}
}

func TestStreamAssetInspectionRetainsUnreadyPrivacyFacts(t *testing.T) {
	for _, state := range []string{"public", "processing"} {
		t.Run(state, func(t *testing.T) {
			video := streamTestVideo(streamTestRequest(t))
			video["status"] = map[string]any{"state": "ready", "pctComplete": "100"}
			if state == "public" {
				video["requireSignedURLs"] = false
			} else {
				video["status"] = map[string]any{"state": "inprogress", "pctComplete": "39"}
				video["readyToStream"] = false
			}
			raw := streamTestEnvelope(t, video)
			s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) { return streamTestReply(req, 200, raw, nil), nil }))
			out, err := s.InspectAsset(context.Background(), assetInspectionRequest(t))
			if err != nil || out.Asset.SignedOnly == nil || out.Asset.ReadyToStream == nil || state == "public" && *out.Asset.SignedOnly || state == "processing" && (*out.Asset.ReadyToStream || out.Asset.PctComplete != "39") {
				t.Fatal("observation hid current privacy or processing facts")
			}
		})
	}
}

func TestStreamAssetInspectionCancellationDuringFinalClock(t *testing.T) {
	for _, mode := range []string{"cancel", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			raw := streamTestEnvelope(t, streamTestVideo(streamTestRequest(t)))
			var bodies []*streamTestBody
			s := inspectionClient(t, streamTestTransport(func(req *http.Request) (*http.Response, error) {
				body := &streamTestBody{Reader: bytes.NewReader(raw)}
				bodies = append(bodies, body)
				return streamTestReply(req, 200, raw, body), nil
			}))
			entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			clocks := 0
			s.now = func() time.Time {
				clocks++
				if clocks == 3 {
					close(entered)
					<-release
				}
				return streamTestNow
			}
			parent, stop := context.WithTimeout(context.Background(), 3*time.Second)
			defer stop()
			ctx, cancel := context.WithCancel(parent)
			want := context.Canceled
			if mode == "deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(parent, 500*time.Millisecond)
				want = context.DeadlineExceeded
			}
			type result struct {
				out StreamAssetObservation
				err error
			}
			results := make(chan result, 1)
			request := assetInspectionRequest(t)
			go func() { defer close(done); out, err := s.InspectAsset(ctx, request); results <- result{out, err} }()
			defer func() {
				cancel()
				unblock()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("asset clock cleanup did not join")
				}
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("asset final clock not reached")
			}
			if len(bodies) != 1 || bodies[0].closed != 1 || len(s.slots) != 1 {
				t.Fatal("asset final clock lost owned response or slot")
			}
			if mode == "cancel" {
				cancel()
			}
			<-ctx.Done()
			unblock()
			select {
			case got := <-results:
				if !errors.Is(got.err, want) || !reflect.DeepEqual(got.out, StreamAssetObservation{}) {
					t.Fatal("canceled asset read returned an observation")
				}
			case <-parent.Done():
				t.Fatal("asset cancellation did not finish")
			}
			<-done
			if len(bodies) != 1 || bodies[0].closed != 1 || len(s.slots) != 0 {
				t.Fatal("asset cancellation repeated a read or retained resources")
			}
			if _, err := s.InspectAsset(parent, request); err != nil || len(bodies) != 2 || bodies[1].closed != 1 || len(s.slots) != 0 {
				t.Fatal("asset slot was not reusable")
			}
		})
	}
}
