package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type streamInspectionResponse struct {
	streamObservation
	path, query string
	limit       int64
	raw         []byte
}

type streamInspectionKey struct{}

type streamInspectionTransport struct {
	base    http.RoundTripper
	account string
}

func (t streamInspectionTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	observation, ok := request.Context().Value(streamInspectionKey{}).(*streamInspectionResponse)
	path := "/client/v4/accounts/" + t.account + "/stream"
	assetPath := strings.HasPrefix(request.URL.Path, path+"/") && hexString(strings.TrimPrefix(request.URL.Path, path+"/"), 32)
	if !ok || observation == nil || observation.attempted || request.Context().Err() != nil ||
		request.Method != http.MethodGet || request.URL.Scheme != "https" || request.URL.Host != "api.cloudflare.com" ||
		request.URL.User != nil || request.URL.RawPath != "" || request.URL.Fragment != "" || request.URL.ForceQuery ||
		request.URL.Opaque != "" || request.URL.Path != observation.path || request.URL.RawQuery != observation.query ||
		request.Host != "" && request.Host != "api.cloudflare.com" || request.Body != nil && request.Body != http.NoBody ||
		!(observation.path == path && observation.limit == streamResponseLimit || observation.path == path+"/storage-usage" && observation.query == "" && observation.limit == 16<<10 || assetPath && observation.query == "" && observation.limit == streamResponseLimit) {
		return nil, ErrUnavailable
	}
	observation.attempted = true
	response, err := t.base.RoundTrip(request)
	if response != nil && response.Body != nil && !streamNil(response.Body) {
		body := &streamInspectionBody{ReadCloser: response.Body}
		response.Body = body
		done := make(chan struct{})
		stop := context.AfterFunc(request.Context(), func() { _ = body.Close(); close(done) })
		defer func() {
			if !stop() {
				<-done
			}
			_ = body.Close()
		}()
	}
	if err != nil {
		return nil, streamContextFailure(request.Context(), err)
	}
	if response == nil || response.Body == nil || streamNil(response.Body) {
		return nil, ErrUnavailable
	}
	observation.status = response.StatusCode
	if seconds, err := strconv.ParseInt(response.Header.Get("Retry-After"), 10, 64); err == nil && seconds > 0 {
		observation.retryAfter = time.Duration(min(seconds, 3600)) * time.Second
	}
	reader := streamContextReader{ctx: request.Context(), reader: response.Body}
	raw, readErr := io.ReadAll(io.LimitReader(reader, observation.limit+1))
	closeErr := response.Body.Close()
	if request.Context().Err() != nil || readErr != nil || closeErr != nil || int64(len(raw)) > observation.limit {
		return nil, streamContextFailure(request.Context(), errors.Join(readErr, closeErr))
	}
	root, err := streamJSONObject(raw)
	if err != nil {
		return nil, ErrUnavailable
	}
	if list, ok := root["errors"].([]any); ok && len(list) > 0 {
		if first, ok := list[0].(map[string]any); ok {
			code, ok := first["code"].(json.Number)
			if count, err := streamInspectionCount(code); ok && err == nil {
				observation.code = strconv.Itoa(count)
			}
		}
	}
	success, successOK := root["success"].(bool)
	providerErrors, errorsOK := root["errors"].([]any)
	if response.StatusCode != http.StatusOK || !successOK || !success || !errorsOK || len(providerErrors) != 0 {
		return nil, ErrUnavailable
	}
	observation.root, observation.raw = root, raw
	response.Body = io.NopCloser(bytes.NewReader(raw))
	response.ContentLength = int64(len(raw))
	return response, nil
}

type streamInspectionBody struct {
	io.ReadCloser
	once sync.Once
	err  error
}

func (b *streamInspectionBody) Close() error {
	b.once.Do(func() { b.err = b.ReadCloser.Close() })
	return b.err
}
