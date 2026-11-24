package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/cloudflare/cloudflare-go/v7/option"
	cloudstream "github.com/cloudflare/cloudflare-go/v7/stream"
)

type StreamInspectionConfig struct {
	AccountID, Environment string
	APIToken               string `json:"-"`
}

func (StreamInspectionConfig) String() string         { return "private stream inspection configuration" }
func (v StreamInspectionConfig) GoString() string     { return v.String() }
func (v StreamInspectionConfig) LogValue() slog.Value { return slog.StringValue(v.String()) }

// Raw observations require original authority and journal confirmation before use.
type StreamReadReceipt struct {
	Version                             int
	AccountID, Environment, Path, Query string
	RequestSHA256, ResponseSHA256       string
	StartedAt, ObservedAt               time.Time
	Response                            []byte `json:"-"`
}

func (StreamReadReceipt) String() string         { return "private stream read observation" }
func (v StreamReadReceipt) GoString() string     { return v.String() }
func (v StreamReadReceipt) LogValue() slog.Value { return slog.StringValue(v.String()) }

type StreamStorageObservation struct {
	Receipt                   StreamReadReceipt
	LimitMinutes, UsedMinutes string
	LimitMillis, UsedMillis   int64
	VideoCount                int
}

func (StreamStorageObservation) String() string         { return "private stream storage observation" }
func (v StreamStorageObservation) GoString() string     { return v.String() }
func (v StreamStorageObservation) LogValue() slog.Value { return slog.StringValue(v.String()) }

type StreamCopyInspection struct {
	AccountID, CopyOperationID string
	Binding                    Binding
}

type StreamCopyObservation struct {
	Receipt StreamReadReceipt
	Request StreamCopyInspection
	Marker  string
	Page    StreamPage
}

func (StreamCopyObservation) String() string         { return "private stream copy observation" }
func (v StreamCopyObservation) GoString() string     { return v.String() }
func (v StreamCopyObservation) LogValue() slog.Value { return slog.StringValue(v.String()) }

type StreamInspector struct {
	account, environment string
	service              *cloudstream.StreamService
	now                  func() time.Time
	slots                chan struct{}
}

func (*StreamInspector) String() string         { return "private stream inspector" }
func (v *StreamInspector) GoString() string     { return v.String() }
func (v *StreamInspector) LogValue() slog.Value { return slog.StringValue(v.String()) }

func NewStreamInspector(config StreamInspectionConfig, transport http.RoundTripper, now func() time.Time) (*StreamInspector, error) {
	if !identifier(config.AccountID, 256) || !identifier(config.Environment, 64) || !opaque(config.APIToken, 8192) || now == nil {
		return nil, ErrValidation
	}
	if transport == nil {
		transport = &http.Transport{DialContext: (&net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second}).DialContext, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 4 * time.Second, ResponseHeaderTimeout: 4 * time.Second, IdleConnTimeout: 30 * time.Second, MaxIdleConns: 2, MaxConnsPerHost: 2}
	} else if streamNil(transport) {
		return nil, ErrValidation
	}
	client := &http.Client{Transport: streamInspectionTransport{base: transport, account: config.AccountID}, Timeout: streamTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	service := cloudstream.NewStreamService(option.WithAPIToken(config.APIToken), option.WithBaseURL("https://api.cloudflare.com/client/v4/"), option.WithHTTPClient(client), option.WithMaxRetries(0))
	return &StreamInspector{account: config.AccountID, environment: config.Environment, service: service, now: now, slots: make(chan struct{}, 2)}, nil
}

func (s *StreamInspector) StorageUsage(ctx context.Context) (StreamStorageObservation, error) {
	release, err := s.acquire(ctx)
	if err != nil {
		return StreamStorageObservation{}, err
	}
	defer release()
	observation, receipt, err := s.read(ctx, "storage-usage", "", 16<<10, func(bounded context.Context) error {
		params := cloudstream.VideoStorageUsageParams{}
		params.AccountID.Value, params.AccountID.Present = s.account, true
		var raw []byte
		_, err := s.service.Videos.StorageUsage(bounded, params, option.WithResponseBodyInto(&raw))
		return err
	})
	if err != nil {
		return StreamStorageObservation{}, err
	}
	row, ok := observation.root["result"].(map[string]any)
	limit, limitOK := row["totalStorageMinutesLimit"].(json.Number)
	used, usedOK := row["totalStorageMinutes"].(json.Number)
	count, countErr := streamInspectionCount(row["videoCount"])
	if !ok || !limitOK || !usedOK || countErr != nil || row["creator"] != nil && row["creator"] != "" {
		return StreamStorageObservation{}, streamFailure(ctx, &observation.streamObservation, false, nil)
	}
	limitMillis, usedMillis, err := NormalizeEncodingMinutes(string(limit), string(used))
	if err != nil {
		return StreamStorageObservation{}, streamFailure(ctx, &observation.streamObservation, false, nil)
	}
	if err := s.current(ctx, receipt); err != nil {
		return StreamStorageObservation{}, err
	}
	return StreamStorageObservation{Receipt: receipt, LimitMinutes: string(limit), UsedMinutes: string(used), LimitMillis: limitMillis, UsedMillis: usedMillis, VideoCount: count}, nil
}

func (s *StreamInspector) InspectCopies(ctx context.Context, request StreamCopyInspection) (StreamCopyObservation, error) {
	if err := s.valid(ctx); err != nil {
		return StreamCopyObservation{}, err
	}
	marker, err := StreamCopyMarker(request.AccountID, request.Binding, request.CopyOperationID)
	if err != nil || request.AccountID != s.account || request.Binding.Environment != s.environment {
		return StreamCopyObservation{}, ErrValidation
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return StreamCopyObservation{}, err
	}
	defer release()
	query := url.Values{"video_name": {marker}, "include_counts": {"true"}, "limit": {"1000"}, "asc": {"true"}}.Encode()
	observation, receipt, err := s.read(ctx, "", query, streamResponseLimit, func(bounded context.Context) error {
		params := cloudstream.StreamListParams{}
		params.AccountID.Value, params.AccountID.Present = s.account, true
		params.VideoName.Value, params.VideoName.Present = marker, true
		params.IncludeCounts.Value, params.IncludeCounts.Present = true, true
		params.Limit.Value, params.Limit.Present = 1000, true
		params.Asc.Value, params.Asc.Present = true, true
		_, err := s.service.List(bounded, params)
		return err
	})
	if err != nil {
		return StreamCopyObservation{}, err
	}
	refuse := func() (StreamCopyObservation, error) {
		return StreamCopyObservation{}, streamFailure(ctx, &observation.streamObservation, false, nil)
	}
	rows, ok := observation.root["result"].([]any)
	if !ok || len(rows) > 1000 {
		return refuse()
	}
	page := StreamPage{Assets: make([]StreamAsset, 0, len(rows)), ObservedAt: receipt.ObservedAt}
	if total, exists := observation.root["total"]; exists {
		count, err := streamInspectionCount(total)
		if err != nil || count < len(rows) {
			return refuse()
		}
		page.Total, page.Complete = &count, count == len(rows)
	}
	seen := make(map[string]bool, len(rows))
	parser := &Stream{account: s.account, environment: s.environment}
	for _, row := range rows {
		asset, err := parser.asset(row)
		if err != nil || asset.Marker != marker || asset.Binding != request.Binding || seen[asset.UID] {
			return refuse()
		}
		asset.ObservedAt = receipt.ObservedAt
		seen[asset.UID] = true
		page.Assets = append(page.Assets, asset)
	}
	if err := s.current(ctx, receipt); err != nil {
		return StreamCopyObservation{}, err
	}
	// Even complete absence cannot authorize repeating an uncertain create.
	return StreamCopyObservation{Receipt: receipt, Request: request, Marker: marker, Page: page}, nil
}

func (s *StreamInspector) valid(ctx context.Context) error {
	if s == nil || s.service == nil || s.now == nil || s.slots == nil || ctx == nil {
		return ErrUnavailable
	}
	return ctx.Err()
}

func (s *StreamInspector) read(ctx context.Context, suffix, query string, limit int64, invoke func(context.Context) error) (*streamInspectionResponse, StreamReadReceipt, error) {
	if err := s.valid(ctx); err != nil {
		return nil, StreamReadReceipt{}, err
	}
	start := s.now().UTC()
	if !timestamp(start) {
		return nil, StreamReadReceipt{}, ErrUnavailable
	}
	bounded, cancel := context.WithTimeout(ctx, streamTimeout)
	defer cancel()
	path := "/client/v4/accounts/" + s.account + "/stream"
	if suffix != "" {
		path += "/" + suffix
	}
	observation := &streamInspectionResponse{path: path, query: query, limit: limit}
	bounded = context.WithValue(bounded, streamInspectionKey{}, observation)
	err := invoke(bounded)
	at := s.now().UTC()
	if err != nil || bounded.Err() != nil || observation.root == nil || !timestamp(at) || !observedBy(start, at) || !at.Before(start.Add(streamTimeout)) {
		return nil, StreamReadReceipt{}, streamFailure(bounded, &observation.streamObservation, false, err)
	}
	requestRaw, err := json.Marshal([6]string{"stream-read-v1", s.account, s.environment, "GET https://api.cloudflare.com", path, query})
	if err != nil {
		return nil, StreamReadReceipt{}, ErrUnavailable
	}
	requestSum, responseSum := sha256.Sum256(requestRaw), sha256.Sum256(observation.raw)
	receipt := StreamReadReceipt{Version: 1, AccountID: s.account, Environment: s.environment, Path: path, Query: query, RequestSHA256: hex.EncodeToString(requestSum[:]), ResponseSHA256: hex.EncodeToString(responseSum[:]), StartedAt: start, ObservedAt: at, Response: append([]byte(nil), observation.raw...)}
	return observation, receipt, nil
}

func (s *StreamInspector) acquire(ctx context.Context) (func(), error) {
	if err := s.valid(ctx); err != nil {
		return nil, err
	}
	select {
	case s.slots <- struct{}{}:
		return func() { <-s.slots }, nil
	default:
		return nil, ErrUnavailable
	}
}

func (s *StreamInspector) current(ctx context.Context, receipt StreamReadReceipt) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	at := s.now().UTC()
	if err := ctx.Err(); err != nil {
		return err
	}
	if !timestamp(at) || !observedBy(receipt.ObservedAt, at) || !at.Before(receipt.StartedAt.Add(streamTimeout)) {
		return ErrUnavailable
	}
	return nil
}

func streamInspectionCount(value any) (int, error) {
	n, ok := value.(json.Number)
	if !ok {
		return 0, ErrValidation
	}
	count, err := strconv.Atoi(string(n))
	if err != nil || count < 0 || strconv.Itoa(count) != string(n) {
		return 0, ErrValidation
	}
	return count, nil
}
