package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/go-chi/chi/v5"
)

type sourceHTTPRepository struct {
	material media.SourceGrantMaterial
	open     func(context.Context, int64, int64) (io.ReadCloser, error)
}

func (d sourceHTTPRepository) IssueSourceGrant(context.Context, media.SourceAccessRequest) (media.SourceGrantMaterial, error) {
	return d.material, nil
}
func (d sourceHTTPRepository) LoadSourceGrant(_ context.Context, hash string) (media.SourceGrant, error) {
	if hash != d.material.Grant.TokenSHA256 {
		return media.SourceGrant{}, media.ErrNotFound
	}
	return d.material.Grant, nil
}
func (sourceHTTPRepository) ConfirmSourceGrant(context.Context, media.SourceGrant) (time.Time, error) {
	return time.Now().UTC(), nil
}
func (sourceHTTPRepository) InspectSourceGrant(context.Context, media.SourceGrant) (time.Time, error) {
	return time.Now().UTC(), nil
}
func (d sourceHTTPRepository) ReadSourceGrantRange(ctx context.Context, _ media.SourceGrant, offset, length int64) (io.ReadCloser, error) {
	if d.open != nil {
		return d.open(ctx, offset, length)
	}
	return io.NopCloser(strings.NewReader("0123456789"[offset : offset+length])), nil
}

func sourceHTTPFixture(t *testing.T) (*media.SourceGateway, string) {
	t.Helper()
	return sourceHTTPFixtureWithOpen(t, nil)
}

func sourceHTTPFixtureWithOpen(t *testing.T, open func(context.Context, int64, int64) (io.ReadCloser, error)) (*media.SourceGateway, string) {
	t.Helper()
	now := time.Now().UTC()
	id := "10000000-0000-4000-8000-000000000001"
	source := live.RecordingIdentity{AccountID: "source-account", OwnerID: "owner", MeetingID: "123456789", OccurrenceID: "occurrence", FileID: "file"}
	key, err := media.SourceKey("test", source)
	if err != nil {
		t.Fatal(err)
	}
	h := strings.Repeat("a", 64)
	binding := media.Binding{Environment: "test", RecordingID: id, PartID: id, SourceKey: key, SourceSHA256: h, SourceGeneration: 1, Generation: 1}
	object := media.ObjectSpec{Environment: "test", SourceKey: key, Bucket: "source-bucket", Key: "private/source", Source: source, SourceValidator: "validator", Generation: 1, Size: 10}
	verified := media.SourceObject{Receipt: media.ObjectReceipt{Object: object, ETag: "etag", Version: "v1", Size: 10, ObservedAt: now.Add(-2 * time.Second)}, SHA256: h, VerifiedAt: now.Add(-time.Second)}
	request := media.SourceAccessRequest{Object: verified, AccountID: "stream-test", CopyOperationID: id, Binding: binding, ExpiresAt: now.Add(time.Minute)}
	token := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{37}, 32))
	digest := sha256.Sum256([]byte(token))
	d := sourceHTTPRepository{material: media.SourceGrantMaterial{Grant: media.SourceGrant{Version: 1, ID: id, OperationID: id, TokenSHA256: hex.EncodeToString(digest[:]), ClaimSHA256: h, CopyStepID: id, CopyStepSHA256: h,
		Source: media.SourceVerificationReference{TaskID: id, ResultOperationID: id, ResultSHA256: h, WriteOperationID: id, WriteReceiptSHA256: h}, Access: request, RecoveryEpoch: 1, IssuedAt: now, CopyStartedAt: now, CopyDeadline: now.Add(15 * time.Minute)}, Token: token}, open: open}
	gateway, err := media.NewSourceGateway(media.SourceGatewayConfig{Available: true, Origin: "https://fixed-source.example.test"}, d, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := gateway.Issue(context.Background(), request)
	if err != nil || grant.URL != "https://fixed-source.example.test"+media.SourceGatewayPath+token {
		t.Fatal("fixed private origin issuance failed", err)
	}
	return gateway, token
}

func sourceHTTPServer(t *testing.T, options *MediaSourceOptions, log *bytes.Buffer) *httptest.Server {
	t.Helper()
	router := chi.NewRouter()
	if log != nil {
		router.Use(requestID, recoverJSON(slog.New(slog.NewTextHandler(log, nil))), requestLog(slog.New(slog.NewTextHandler(log, nil))))
	}
	MountMediaSource(router, options)
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	return server
}

func TestMediaSourceHTTPUsesGatewayAndPrivateRangeHeaders(t *testing.T) {
	gateway, token := sourceHTTPFixture(t)
	var log bytes.Buffer
	server := sourceHTTPServer(t, &MediaSourceOptions{Available: true, Gateway: gateway}, &log)
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		request, _ := http.NewRequest(method, server.URL+media.SourceGatewayPath+token, nil)
		request.Host = "untrusted-host.example.test"
		request.Header.Set("X-Forwarded-Host", "untrusted-proxy.example.test")
		request.Header.Set("Range", "bytes=2-5")
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil || response.StatusCode != 206 || response.ContentLength != 4 || response.Header.Get("Content-Range") != "bytes 2-5/10" || response.Header.Get("Cache-Control") != "private, no-store" || response.Header.Get("Referrer-Policy") != "no-referrer" || !sourceETag(response.Header.Get("ETag")) {
			t.Fatal("private range response mismatch")
		}
		if method == http.MethodGet && string(raw) != "2345" || method == http.MethodHead && len(raw) != 0 {
			t.Fatal("HEAD or range body mismatch")
		}
	}
	if strings.Contains(log.String(), token) || strings.Contains(log.String(), "untrusted-") {
		t.Fatal("source capability or host escaped route logging")
	}
}

func TestMediaSourceHTTPRefusesInvalidRequestAndMissingDeadline(t *testing.T) {
	gateway, token := sourceHTTPFixture(t)
	server := sourceHTTPServer(t, &MediaSourceOptions{Available: true, Gateway: gateway}, nil)
	for _, kind := range []string{"method", "query", "encoded", "body", "duplicate_range", "multi_range", "precondition", "if_range", "invalid_token"} {
		t.Run(kind, func(t *testing.T) {
			path, method, body, want := media.SourceGatewayPath+token, http.MethodGet, "", 400
			switch kind {
			case "method":
				method, want = http.MethodPost, 405
			case "query":
				path += "?token=ignored"
			case "encoded":
				path = media.SourceGatewayPath + "%4a" + token[1:]
			case "body":
				body = "x"
			case "invalid_token":
				path += "="
			}
			request, _ := http.NewRequest(method, server.URL+path, strings.NewReader(body))
			switch kind {
			case "duplicate_range":
				request.Header["Range"] = []string{"bytes=0-1", "bytes=2-3"}
			case "multi_range":
				request.Header.Set("Range", "bytes=0-1,2-3")
				want = 416
			case "precondition":
				request.Header.Set("If-Match", `"changed"`)
				want = 412
			case "if_range":
				request.Header.Set("If-Range", `"changed"`)
			}
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != want || strings.Contains(string(raw), token) || response.Header.Get("Cache-Control") != "private, no-store" {
				t.Fatalf("invalid request status=%d want=%d", response.StatusCode, want)
			}
		})
	}
	router := chi.NewRouter()
	MountMediaSource(router, &MediaSourceOptions{Available: true, Gateway: gateway})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, media.SourceGatewayPath+token, nil))
	if response.Code != 503 {
		t.Fatal("missing response deadline support accepted")
	}
	server = sourceHTTPServer(t, &MediaSourceOptions{Gateway: gateway}, nil)
	responseHTTP, err := server.Client().Get(server.URL + media.SourceGatewayPath + token)
	if err != nil {
		t.Fatal(err)
	}
	responseHTTP.Body.Close()
	if responseHTTP.StatusCode != 503 {
		t.Fatal("gateway enabled without release")
	}
}

type sourceHTTPFetchFunc func(context.Context, string, string, bool) (media.SourceFetch, error)

func (f sourceHTTPFetchFunc) Fetch(ctx context.Context, token, selected string, head bool) (media.SourceFetch, error) {
	return f(ctx, token, selected, head)
}

type sourceHTTPBlocked struct {
	closed chan struct{}
	once   sync.Once
}

func (b *sourceHTTPBlocked) Read([]byte) (int, error) { <-b.closed; return 0, context.Canceled }
func (b *sourceHTTPBlocked) Close() error             { b.once.Do(func() { close(b.closed) }); return nil }

func TestMediaSourceHTTPStopsTruncationExcessAndExpiredRead(t *testing.T) {
	for _, kind := range []string{"short", "long", "expires"} {
		t.Run(kind, func(t *testing.T) {
			closed := &sourceHTTPBlocked{closed: make(chan struct{})}
			fetch := sourceHTTPFetchFunc(func(context.Context, string, string, bool) (media.SourceFetch, error) {
				r := media.SourceFetch{Range: media.SourceByteRange{Length: 10}, Total: 10, ETag: `"sha256-` + strings.Repeat("a", 64) + `"`, ExpiresAt: time.Now().Add(time.Minute)}
				switch kind {
				case "short":
					r.Body = io.NopCloser(strings.NewReader("01234"))
				case "long":
					r.Body = io.NopCloser(strings.NewReader("01234567890"))
				case "expires":
					r.Body, r.ExpiresAt = closed, time.Now().Add(30*time.Millisecond)
				}
				return r, nil
			})
			server := sourceHTTPServer(t, &MediaSourceOptions{Available: true, Gateway: fetch}, nil)
			client := server.Client()
			client.Timeout = time.Second
			token := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{37}, 32))
			response, err := client.Get(server.URL + media.SourceGatewayPath + token)
			if kind == "expires" {
				select {
				case <-closed.closed:
				case <-time.After(time.Second):
					t.Fatal("deadline did not close blocked source read")
				}
			}
			if err == nil {
				raw, readErr := io.ReadAll(response.Body)
				response.Body.Close()
				if kind == "short" && (readErr == nil || len(raw) != 5) || kind != "short" && response.StatusCode == 200 {
					t.Fatal("invalid body completed successfully")
				}
			} else if kind != "expires" {
				t.Fatal(err)
			}
		})
	}
}

type sourceHTTPGatedRead struct {
	reader  io.Reader
	release <-chan struct{}
	closed  chan struct{}
	entered chan struct{}
	entry   sync.Once
	once    sync.Once
}

func (b *sourceHTTPGatedRead) Read(p []byte) (int, error) {
	b.entry.Do(func() { close(b.entered) })
	select {
	case <-b.closed:
		return 0, context.Canceled
	case <-b.release:
		return b.reader.Read(p)
	}
}

func (b *sourceHTTPGatedRead) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}

func TestMediaSourceHTTP1RangeOutlivesAcquisitionDeadline(t *testing.T) {
	release := make(chan struct{})
	opened := make(chan *sourceHTTPGatedRead, 2)
	gateway, token := sourceHTTPFixtureWithOpen(t, func(_ context.Context, offset, length int64) (io.ReadCloser, error) {
		body := &sourceHTTPGatedRead{reader: strings.NewReader("0123456789"[offset : offset+length]), release: release, closed: make(chan struct{}), entered: make(chan struct{})}
		opened <- body
		return body, nil
	})
	router := chi.NewRouter()
	MountMediaSource(router, &MediaSourceOptions{Available: true, Gateway: gateway})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(300 * time.Millisecond):
			router.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 8 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for attempt := 0; attempt < 2; attempt++ {
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+media.SourceGatewayPath+token, nil)
		request.Header.Set("Range", "bytes=2-5")
		type outcome struct {
			response *http.Response
			err      error
		}
		done := make(chan outcome, 1)
		go func() {
			response, err := client.Do(request)
			done <- outcome{response, err}
		}()
		var body *sourceHTTPGatedRead
		select {
		case body = <-opened:
		case <-ctx.Done():
			t.Fatal("completed fetch has no source reader")
		}
		select {
		case <-body.entered:
		case <-ctx.Done():
			t.Fatal("source read did not begin")
		}
		started := time.Now()
		if attempt == 0 {
			timer := time.AfterFunc(5200*time.Millisecond, func() { close(release) })
			defer timer.Stop()
		}
		var result outcome
		select {
		case result = <-done:
		case <-ctx.Done():
			t.Fatal("source response exceeded test deadline")
		}
		if result.err != nil {
			t.Fatal("valid original grant terminated during body phase", result.err)
		}
		response := result.response
		raw, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil || response.ProtoMajor != 1 || response.StatusCode != 206 || response.ContentLength != 4 || string(raw) != "2345" {
			t.Fatal("original range did not complete exactly", readErr)
		}
		if attempt == 0 && time.Since(started) < 5*time.Second {
			t.Fatal("body did not cross acquisition deadline")
		}
		select {
		case <-body.closed:
		case <-time.After(time.Second):
			t.Fatal("completed body retained source reader")
		}
	}
}

func TestMediaSourceHTTP1ClientCancellationReleasesGateway(t *testing.T) {
	opened := make(chan *sourceHTTPGatedRead, 1)
	gateway, token := sourceHTTPFixtureWithOpen(t, func(_ context.Context, offset, length int64) (io.ReadCloser, error) {
		if offset != 0 {
			return io.NopCloser(strings.NewReader("0123456789"[offset : offset+length])), nil
		}
		body := &sourceHTTPGatedRead{reader: strings.NewReader("0123"), release: make(chan struct{}), closed: make(chan struct{}), entered: make(chan struct{})}
		opened <- body
		return body, nil
	})
	router := chi.NewRouter()
	MountMediaSource(router, &MediaSourceOptions{Available: true, Gateway: gateway})
	finished := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		router.ServeHTTP(w, r)
		once.Do(func() { close(finished) })
	}))
	t.Cleanup(server.Close)
	client := server.Client()
	client.Timeout = 3 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+media.SourceGatewayPath+token, nil)
	request.Header.Set("Range", "bytes=0-3")
	done := make(chan error, 1)
	go func() {
		response, err := client.Do(request)
		if response != nil {
			response.Body.Close()
		}
		done <- err
	}()
	var body *sourceHTTPGatedRead
	select {
	case body = <-opened:
	case <-time.After(time.Second):
		t.Fatal("request did not acquire source body")
	}
	select {
	case <-body.entered:
	case <-time.After(time.Second):
		t.Fatal("source reader did not block before cancellation")
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled fetch succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("client cancellation did not finish")
	}
	for _, stopped := range []<-chan struct{}{body.closed, finished} {
		select {
		case <-stopped:
		case <-time.After(time.Second):
			t.Fatal("cancellation retained source reader or handler")
		}
	}
	request, _ = http.NewRequest(http.MethodGet, server.URL+media.SourceGatewayPath+token, nil)
	request.Header.Set("Range", "bytes=4-7")
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	raw, readErr := io.ReadAll(response.Body)
	response.Body.Close()
	if readErr != nil || response.StatusCode != 206 || string(raw) != "4567" {
		t.Fatal("cancellation did not release gateway slot", readErr)
	}
}

func TestMediaSourceHTTPAcquisitionStillExpires(t *testing.T) {
	canceled := make(chan struct{})
	fetch := sourceHTTPFetchFunc(func(ctx context.Context, _, _ string, _ bool) (media.SourceFetch, error) {
		<-ctx.Done()
		close(canceled)
		return media.SourceFetch{}, ctx.Err()
	})
	server := sourceHTTPServer(t, &MediaSourceOptions{Available: true, Gateway: fetch}, nil)
	client := server.Client()
	client.Timeout = 7 * time.Second
	token := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{37}, 32))
	started := time.Now()
	response, err := client.Get(server.URL + media.SourceGatewayPath + token)
	if response != nil {
		raw, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != 503 || len(raw) != 0 {
			t.Fatal("expired acquisition returned data")
		}
	} else if err == nil {
		t.Fatal("expired acquisition succeeded")
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("slow acquisition ignored cancellation")
	}
	if elapsed := time.Since(started); elapsed < 5*time.Second || elapsed >= 7*time.Second {
		t.Fatal("acquisition budget changed", elapsed)
	}
}
