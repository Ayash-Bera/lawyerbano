package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cloudflare/cloudflare-go/v7/option"
	cloudstream "github.com/cloudflare/cloudflare-go/v7/stream"
)

const streamResponseLimit = 4 << 20
const streamTimeout = 8 * time.Second

type StreamConfig struct {
	AccountID, Environment, SourceOrigin string
	APIToken                             string `json:"-"`
}

func (StreamConfig) String() string         { return "private stream configuration" }
func (v StreamConfig) GoString() string     { return v.String() }
func (v StreamConfig) LogValue() slog.Value { return slog.StringValue(v.String()) }

type Stream struct {
	account, environment, sourceOrigin string
	service                            *cloudstream.StreamService
	now                                func() time.Time
}

func (*Stream) String() string         { return "private stream provider" }
func (s *Stream) GoString() string     { return s.String() }
func (s *Stream) LogValue() slog.Value { return slog.StringValue(s.String()) }

var _ StreamProvider = (*Stream)(nil)

func NewStream(config StreamConfig, transport http.RoundTripper, now func() time.Time) (*Stream, error) {
	if !identifier(config.AccountID, 256) || !identifier(config.Environment, 64) || !opaque(config.APIToken, 8192) || !streamOrigin(config.SourceOrigin) || now == nil {
		return nil, ErrValidation
	}
	if transport == nil {
		transport = &http.Transport{DialContext: (&net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second}).DialContext, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 4 * time.Second, ResponseHeaderTimeout: 4 * time.Second, IdleConnTimeout: 30 * time.Second, MaxIdleConns: 10}
	} else if streamNil(transport) {
		return nil, ErrValidation
	}
	client := &http.Client{Transport: streamTransport{base: transport, account: config.AccountID}, Timeout: streamTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	service := cloudstream.NewStreamService(option.WithAPIToken(config.APIToken), option.WithBaseURL("https://api.cloudflare.com/client/v4/"), option.WithHTTPClient(client), option.WithMaxRetries(0))
	return &Stream{account: config.AccountID, environment: config.Environment, sourceOrigin: config.SourceOrigin, service: service, now: now}, nil
}

func StreamCopyMarker(account string, binding Binding, operation string) (string, error) {
	if !identifier(account, 256) || !validBinding(binding) || !canonicalID(operation) {
		return "", ErrValidation
	}
	raw, err := json.Marshal([10]string{"lb-stream-copy-v1", account, binding.Environment, binding.RecordingID, binding.PartID, binding.SourceKey, binding.SourceSHA256, strconv.FormatUint(binding.SourceGeneration, 10), strconv.FormatUint(binding.Generation, 10), operation})
	if err != nil {
		return "", ErrValidation
	}
	sum := sha256.Sum256(raw)
	return "lbm1_" + hex.EncodeToString(sum[:]), nil
}

func (s *Stream) CreatePrivate(ctx context.Context, request StreamCreate) (StreamAsset, error) {
	if err := s.valid(ctx); err != nil {
		return StreamAsset{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, streamTimeout)
	defer cancel()
	marker, err := StreamCopyMarker(request.AccountID, request.Binding, request.OperationID)
	if err != nil || ValidatePrivateCreate(request, s.now()) != nil || request.AccountID != s.account || request.Binding.Environment != s.environment || request.Marker != marker || !s.sourceURL(request.Source.URL) {
		return StreamAsset{}, ErrValidation
	}
	meta := map[string]string{"name": marker, "lb_schema": "1", "lb_account_id": s.account, "lb_environment": request.Binding.Environment, "lb_recording_id": request.Binding.RecordingID, "lb_part_id": request.Binding.PartID, "lb_source_key": request.Binding.SourceKey, "lb_source_sha256": request.Binding.SourceSHA256, "lb_source_generation": strconv.FormatUint(request.Binding.SourceGeneration, 10), "lb_generation": strconv.FormatUint(request.Binding.Generation, 10), "lb_copy_operation_id": request.OperationID}
	observation, err := s.call(ctx, true, func(bounded context.Context) error {
		params := cloudstream.CopyNewParams{}
		params.AccountID.Value, params.AccountID.Present = s.account, true
		params.Input.Value, params.Input.Present = request.Source.URL, true
		params.RequireSignedURLs.Value, params.RequireSignedURLs.Present = true, true
		params.Meta.Value, params.Meta.Present = meta, true
		_, err := s.service.Copy.New(bounded, params)
		return err
	})
	if err != nil {
		return StreamAsset{}, err
	}
	asset, err := s.asset(observation.root["result"])
	if err != nil || asset.Binding != request.Binding || asset.Marker != request.Marker {
		return StreamAsset{}, streamFailure(ctx, observation, true, nil)
	}
	at, err := s.observed(ctx)
	if err != nil {
		return StreamAsset{}, streamFailure(ctx, observation, true, err)
	}
	asset.ObservedAt = at
	return asset, nil
}

func (s *Stream) ReadAsset(ctx context.Context, uid string) (StreamAsset, error) {
	if err := s.valid(ctx); err != nil {
		return StreamAsset{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, streamTimeout)
	defer cancel()
	if !hexString(uid, 32) {
		return StreamAsset{}, ErrValidation
	}
	observation, err := s.call(ctx, false, func(bounded context.Context) error {
		params := cloudstream.StreamGetParams{}
		params.AccountID.Value, params.AccountID.Present = s.account, true
		_, err := s.service.Get(bounded, uid, params)
		return err
	})
	if err != nil {
		return StreamAsset{}, err
	}
	asset, err := s.asset(observation.root["result"])
	if err != nil || asset.UID != uid {
		return StreamAsset{}, streamFailure(ctx, observation, false, nil)
	}
	at, err := s.observed(ctx)
	if err != nil {
		return StreamAsset{}, streamFailure(ctx, observation, false, err)
	}
	asset.ObservedAt = at
	return asset, nil
}

func (s *Stream) FindCopies(ctx context.Context, lookup StreamLookup) (StreamPage, error) {
	if err := s.valid(ctx); err != nil {
		return StreamPage{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, streamTimeout)
	defer cancel()
	_, fromOffset := lookup.From.Zone()
	_, untilOffset := lookup.Until.Zone()
	if lookup.AccountID != s.account || !streamMarker(lookup.Marker) || !timestamp(lookup.From) || !timestamp(lookup.Until) || fromOffset != 0 || untilOffset != 0 || !lookup.Until.After(lookup.From) || lookup.Until.After(lookup.From.AddDate(0, 1, 0)) {
		return StreamPage{}, ErrValidation
	}
	observation, err := s.call(ctx, false, func(bounded context.Context) error {
		params := cloudstream.StreamListParams{}
		params.AccountID.Value, params.AccountID.Present = s.account, true
		params.VideoName.Value, params.VideoName.Present = lookup.Marker, true
		params.Start.Value, params.Start.Present = lookup.From, true
		params.End.Value, params.End.Present = lookup.Until, true
		params.IncludeCounts.Value, params.IncludeCounts.Present = true, true
		params.Limit.Value, params.Limit.Present = 1000, true
		params.Asc.Value, params.Asc.Present = true, true
		// The SDK's typed time query encoding drops fractional seconds.
		_, err := s.service.List(bounded, params, option.WithQuery("start", lookup.From.Format(time.RFC3339Nano)), option.WithQuery("end", lookup.Until.Format(time.RFC3339Nano)))
		return err
	})
	if err != nil {
		return StreamPage{}, err
	}
	rows, ok := observation.root["result"].([]any)
	if !ok || len(rows) > 1000 {
		return StreamPage{}, streamFailure(ctx, observation, false, nil)
	}
	assets := make([]StreamAsset, 0, len(rows))
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		asset, err := s.asset(row)
		if err != nil || asset.Marker != lookup.Marker || seen[asset.UID] {
			return StreamPage{}, streamFailure(ctx, observation, false, nil)
		}
		seen[asset.UID] = true
		assets = append(assets, asset)
	}
	at, err := s.observed(ctx)
	if err != nil {
		return StreamPage{}, streamFailure(ctx, observation, false, err)
	}
	for i := range assets {
		assets[i].ObservedAt = at
	}
	return StreamPage{Assets: assets, ObservedAt: at}, nil
}

func (s *Stream) valid(ctx context.Context) error {
	if s == nil || s.service == nil || s.now == nil {
		return ErrUnavailable
	}
	if ctx == nil {
		return ErrValidation
	}
	return ctx.Err()
}

func (s *Stream) observed(ctx context.Context) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	now := s.now()
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	if !timestamp(now) {
		return time.Time{}, ErrUnavailable
	}
	return now.UTC(), nil
}

type streamObservation struct {
	attempted  bool
	status     int
	code       string
	retryAfter time.Duration
	root       map[string]any
}
type streamObservationKey struct{}

func (s *Stream) call(ctx context.Context, mutation bool, invoke func(context.Context) error) (*streamObservation, error) {
	observation := &streamObservation{}
	bounded := context.WithValue(ctx, streamObservationKey{}, observation)
	err := invoke(bounded)
	if err != nil || bounded.Err() != nil || observation.root == nil {
		return observation, streamFailure(bounded, observation, mutation, err)
	}
	return observation, nil
}

func streamFailure(ctx context.Context, observation *streamObservation, mutation bool, cause error) error {
	err := &ProviderError{HTTPStatus: observation.status, Code: observation.code, RetryAfter: observation.retryAfter, RetryableRead: !mutation, OutcomeUnknown: mutation && observation.attempted}
	if ctx != nil && ctx.Err() != nil {
		return errors.Join(ctx.Err(), err)
	}
	for _, sentinel := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(cause, sentinel) {
			return errors.Join(sentinel, err)
		}
	}
	return err
}

type streamTransport struct {
	base    http.RoundTripper
	account string
}

func (t streamTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	observation, ok := request.Context().Value(streamObservationKey{}).(*streamObservation)
	path := "/client/v4/accounts/" + t.account + "/stream"
	allowed := request.Method == http.MethodPost && request.URL.Path == path+"/copy" || request.Method == http.MethodGet && (request.URL.Path == path || strings.HasPrefix(request.URL.Path, path+"/") && hexString(strings.TrimPrefix(request.URL.Path, path+"/"), 32))
	if !ok || observation.attempted || !allowed || request.URL.Scheme != "https" || request.URL.Host != "api.cloudflare.com" || request.URL.User != nil || request.URL.RawPath != "" || request.URL.Fragment != "" || request.Context().Err() != nil {
		return nil, ErrUnavailable
	}
	observation.attempted = true
	response, err := t.base.RoundTrip(request)
	if err != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		return nil, streamContextFailure(request.Context(), err)
	}
	if response == nil || response.Body == nil {
		return nil, ErrUnavailable
	}
	observation.status = response.StatusCode
	if seconds, e := strconv.ParseInt(response.Header.Get("Retry-After"), 10, 64); e == nil && seconds > 0 {
		observation.retryAfter = time.Duration(min(seconds, 3600)) * time.Second
	}
	reader := streamContextReader{ctx: request.Context(), reader: response.Body}
	raw, readErr := io.ReadAll(io.LimitReader(reader, streamResponseLimit+1))
	closeErr := response.Body.Close()
	if request.Context().Err() != nil || readErr != nil || closeErr != nil || len(raw) > streamResponseLimit {
		return nil, streamContextFailure(request.Context(), errors.Join(readErr, closeErr))
	}
	root, err := streamJSONObject(raw)
	if err != nil {
		return nil, ErrUnavailable
	}
	if list, ok := root["errors"].([]any); ok && len(list) > 0 {
		if first, ok := list[0].(map[string]any); ok {
			text := ""
			switch code := first["code"].(type) {
			case json.Number:
				text = string(code)
			case string:
				text = code
			}
			if value, e := strconv.ParseUint(text, 10, 64); e == nil && strconv.FormatUint(value, 10) == text {
				observation.code = text
			}
		}
	}
	success, successOK := root["success"].(bool)
	errorsList, errorsOK := root["errors"].([]any)
	if response.StatusCode < 200 || response.StatusCode >= 300 || !successOK || !success || !errorsOK || len(errorsList) != 0 {
		return nil, ErrUnavailable
	}
	observation.root = root
	response.Body = io.NopCloser(bytes.NewReader(raw))
	response.ContentLength = int64(len(raw))
	return response, nil
}

type streamContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r streamContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.reader.Read(p)
	if contextErr := r.ctx.Err(); contextErr != nil {
		return 0, contextErr
	}
	return n, err
}

func streamContextFailure(ctx context.Context, cause error) error {
	if ctx.Err() != nil {
		return errors.Join(ctx.Err(), ErrUnavailable)
	}
	for _, sentinel := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(cause, sentinel) {
			return errors.Join(sentinel, ErrUnavailable)
		}
	}
	return ErrUnavailable
}

func streamJSONObject(raw []byte) (map[string]any, error) {
	if len(raw) == 0 || !utf8.Valid(raw) {
		return nil, ErrValidation
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	budget := 100000
	value, err := streamJSONValue(decoder, 0, &budget)
	if err != nil {
		return nil, ErrValidation
	}
	if _, err = decoder.Token(); err != io.EOF {
		return nil, ErrValidation
	}
	root, ok := value.(map[string]any)
	if !ok {
		return nil, ErrValidation
	}
	return root, nil
}

func streamJSONValue(decoder *json.Decoder, depth int, budget *int) (any, error) {
	*budget = *budget - 1
	if depth > 64 || *budget < 0 {
		return nil, ErrValidation
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, ErrValidation
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delimiter {
	case '{':
		object := make(map[string]any)
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return nil, ErrValidation
			}
			name, ok := key.(string)
			if !ok {
				return nil, ErrValidation
			}
			if _, exists := object[name]; exists {
				return nil, ErrValidation
			}
			value, err := streamJSONValue(decoder, depth+1, budget)
			if err != nil {
				return nil, err
			}
			object[name] = value
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return nil, ErrValidation
		}
		return object, nil
	case '[':
		array := make([]any, 0)
		for decoder.More() {
			value, err := streamJSONValue(decoder, depth+1, budget)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return nil, ErrValidation
		}
		return array, nil
	default:
		return nil, ErrValidation
	}
}

func (s *Stream) asset(value any) (StreamAsset, error) {
	row, ok := value.(map[string]any)
	if !ok {
		return StreamAsset{}, ErrValidation
	}
	uid, ok := row["uid"].(string)
	if !ok || !hexString(uid, 32) {
		return StreamAsset{}, ErrValidation
	}
	rawMeta, ok := row["meta"].(map[string]any)
	if !ok || len(rawMeta) > 32 {
		return StreamAsset{}, ErrValidation
	}
	meta := make(map[string]string, len(rawMeta))
	for key, value := range rawMeta {
		text, ok := value.(string)
		if !ok || !identifier(key, 64) || !opaque(text, 2048) {
			return StreamAsset{}, ErrValidation
		}
		meta[key] = text
	}
	binding := Binding{Environment: meta["lb_environment"], RecordingID: meta["lb_recording_id"], PartID: meta["lb_part_id"], SourceKey: meta["lb_source_key"], SourceSHA256: meta["lb_source_sha256"]}
	binding.SourceGeneration = streamGeneration(meta["lb_source_generation"])
	binding.Generation = streamGeneration(meta["lb_generation"])
	marker, err := StreamCopyMarker(s.account, binding, meta["lb_copy_operation_id"])
	if err != nil || meta["lb_schema"] != "1" || meta["lb_account_id"] != s.account || binding.Environment != s.environment || meta["name"] != marker {
		return StreamAsset{}, ErrValidation
	}
	status, ok := row["status"].(map[string]any)
	if !ok {
		return StreamAsset{}, ErrValidation
	}
	state, ok := status["state"].(string)
	if !ok || !identifier(state, 32) {
		return StreamAsset{}, ErrValidation
	}
	pct := ""
	switch v := status["pctComplete"].(type) {
	case string:
		pct = v
	case json.Number:
		pct = string(v)
	}
	if !streamPercentage(pct) {
		return StreamAsset{}, ErrValidation
	}
	ready, err := streamNullableBool(row["readyToStream"])
	if err != nil {
		return StreamAsset{}, err
	}
	private, err := streamNullableBool(row["requireSignedURLs"])
	if err != nil {
		return StreamAsset{}, err
	}
	duration, err := streamNullableFloat(row["duration"])
	if err != nil {
		return StreamAsset{}, err
	}
	var width, height *int
	if row["input"] != nil {
		input, ok := row["input"].(map[string]any)
		if !ok {
			return StreamAsset{}, ErrValidation
		}
		width, err = streamNullableInt(input["width"])
		if err != nil {
			return StreamAsset{}, err
		}
		height, err = streamNullableInt(input["height"])
		if err != nil {
			return StreamAsset{}, err
		}
	}
	return StreamAsset{AccountID: s.account, UID: uid, Marker: marker, Binding: binding, State: state, PctComplete: pct, ReadyToStream: ready, SignedOnly: private, DurationSeconds: duration, Width: width, Height: height}, nil
}

func streamGeneration(text string) uint64 {
	value, err := strconv.ParseUint(text, 10, 64)
	if err != nil || !revision(value) || strconv.FormatUint(value, 10) != text {
		return 0
	}
	return value
}
func streamMarker(text string) bool {
	return strings.HasPrefix(text, "lbm1_") && hexString(strings.TrimPrefix(text, "lbm1_"), 64)
}
func streamPercentage(text string) bool {
	if len(text) == 0 || len(text) > 32 {
		return false
	}
	dots := 0
	digits := 0
	for _, r := range text {
		if r == '.' {
			dots++
			if dots > 1 || digits == 0 {
				return false
			}
			digits = 0
		} else if r >= '0' && r <= '9' {
			digits++
		} else {
			return false
		}
	}
	return digits > 0
}
func streamNullableBool(value any) (*bool, error) {
	if value == nil {
		return nil, nil
	}
	v, ok := value.(bool)
	if !ok {
		return nil, ErrValidation
	}
	return &v, nil
}
func streamNullableFloat(value any) (*float64, error) {
	if value == nil {
		return nil, nil
	}
	n, ok := value.(json.Number)
	if !ok {
		return nil, ErrValidation
	}
	v, err := n.Float64()
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) || v < 0 && v != -1 {
		return nil, ErrValidation
	}
	if v == -1 {
		return nil, nil
	}
	return &v, nil
}
func streamNullableInt(value any) (*int, error) {
	if value == nil {
		return nil, nil
	}
	n, ok := value.(json.Number)
	if !ok {
		return nil, ErrValidation
	}
	v, err := strconv.ParseInt(string(n), 10, 64)
	if err != nil || v < -1 || int64(int(v)) != v {
		return nil, ErrValidation
	}
	if v == -1 {
		return nil, nil
	}
	result := int(v)
	return &result, nil
}
func streamNil(value any) bool {
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	}
	return false
}
func streamOrigin(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.Host == u.Hostname() && u.Host == strings.ToLower(u.Host) && u.User == nil && u.Path == "" && u.RawPath == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && u.RawFragment == "" && u.Opaque == "" && u.String() == raw
}
func (s *Stream) sourceURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme+"://"+u.Host != s.sourceOrigin || u.User != nil || u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || u.Opaque != "" || !strings.HasPrefix(u.Path, "/v1/media/source/") || u.String() != raw {
		return false
	}
	grant := strings.TrimPrefix(u.Path, "/v1/media/source/")
	return opaque(grant, 8192) && !strings.Contains(grant, "/") && grant != "." && grant != ".."
}
