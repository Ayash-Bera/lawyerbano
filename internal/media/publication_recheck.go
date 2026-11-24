package media

import "time"

// This checks consistency only; callers must authenticate receipts and current authority separately.
func ValidatePostProbeAsset(original PublicationInput, current StreamAsset, probeConfirmedAt, readStartedAt, now time.Time) error {
	if ValidatePublication(original, probeConfirmedAt) != nil || !timestamp(readStartedAt) || !timestamp(now) ||
		readStartedAt.Before(probeConfirmedAt) || !observedBy(readStartedAt, current.ObservedAt) ||
		!observedBy(current.ObservedAt, now) || !now.Before(readStartedAt.Add(streamTimeout)) {
		return ErrNotReady
	}
	previous := original.Asset
	if current.AccountID != previous.AccountID || current.UID != previous.UID || current.Marker != previous.Marker || current.Binding != previous.Binding ||
		current.State != "ready" || !completePercentage(current.PctComplete) || current.ReadyToStream == nil || !*current.ReadyToStream || current.SignedOnly == nil || !*current.SignedOnly ||
		!sameAssetValue(current.DurationSeconds, previous.DurationSeconds) || !sameAssetValue(current.Width, previous.Width) || !sameAssetValue(current.Height, previous.Height) {
		return ErrNotReady
	}
	return nil
}

func sameAssetValue[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
