package media

import (
	"context"
	"log/slog"

	"github.com/cloudflare/cloudflare-go/v7/option"
	cloudstream "github.com/cloudflare/cloudflare-go/v7/stream"
)

type StreamAssetInspection struct {
	AccountID, UID, CopyOperationID string
	Binding                         Binding
}

type StreamAssetObservation struct {
	Receipt StreamReadReceipt
	Request StreamAssetInspection
	Asset   StreamAsset
}

func (StreamAssetObservation) String() string         { return "private stream asset observation" }
func (v StreamAssetObservation) GoString() string     { return v.String() }
func (v StreamAssetObservation) LogValue() slog.Value { return slog.StringValue(v.String()) }

func (s *StreamInspector) InspectAsset(ctx context.Context, request StreamAssetInspection) (StreamAssetObservation, error) {
	if err := s.valid(ctx); err != nil {
		return StreamAssetObservation{}, err
	}
	marker, err := StreamCopyMarker(request.AccountID, request.Binding, request.CopyOperationID)
	if err != nil || !hexString(request.UID, 32) || request.AccountID != s.account || request.Binding.Environment != s.environment {
		return StreamAssetObservation{}, ErrValidation
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return StreamAssetObservation{}, err
	}
	defer release()
	observation, receipt, err := s.read(ctx, request.UID, "", streamResponseLimit, func(bounded context.Context) error {
		params := cloudstream.StreamGetParams{}
		params.AccountID.Value, params.AccountID.Present = s.account, true
		var raw []byte
		_, err := s.service.Get(bounded, request.UID, params, option.WithResponseBodyInto(&raw))
		return err
	})
	if err != nil {
		return StreamAssetObservation{}, err
	}
	parser := &Stream{account: s.account, environment: s.environment}
	asset, err := parser.asset(observation.root["result"])
	if err != nil || asset.UID != request.UID || asset.Marker != marker || asset.Binding != request.Binding {
		return StreamAssetObservation{}, streamFailure(ctx, &observation.streamObservation, false, nil)
	}
	asset.ObservedAt = receipt.ObservedAt
	if err := s.current(ctx, receipt); err != nil {
		return StreamAssetObservation{}, err
	}
	return StreamAssetObservation{Receipt: receipt, Request: request, Asset: asset}, nil
}
