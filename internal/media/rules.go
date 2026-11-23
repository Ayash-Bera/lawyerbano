package media

import (
	"bytes"
	"crypto/sha256"
	"encoding"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
)

func SourceKey(environment string, source live.RecordingIdentity) (string, error) {
	if !identifier(environment, 64) || !sourceIdentity(source) {
		return "", ErrValidation
	}
	return digest([4]string{environment, source.AccountID, source.OccurrenceID, source.FileID})
}

func SelectParts(files []live.RecordingFile, layout string) ([]live.RecordingFile, error) {
	if len(files) > MaximumParts || !identifier(layout, 100) {
		return nil, ErrValidation
	}
	if len(files) == 0 {
		return nil, ErrNotReady
	}
	seen := make(map[string]live.RecordingFile, len(files))
	selected := make([]live.RecordingFile, 0, len(files))
	first := files[0].Source
	for _, file := range files {
		if !sourceIdentity(file.Source) || file.Source.AccountID != first.AccountID || file.Source.OwnerID != first.OwnerID || file.Source.MeetingID != first.MeetingID || file.Source.OccurrenceID != first.OccurrenceID {
			return nil, ErrConflict
		}
		if !identifier(file.Layout, 100) || !identifier(file.Type, 32) || !identifier(file.Status, 32) || !timestamp(file.ObservedAt) {
			return nil, ErrValidation
		}
		if previous, ok := seen[file.Source.FileID]; ok {
			previous.ObservedAt, file.ObservedAt = time.Time{}, time.Time{}
			if previous != file {
				return nil, ErrConflict
			}
			continue
		}
		seen[file.Source.FileID] = file
		if file.Layout != layout {
			continue
		}
		if file.Status != "completed" {
			return nil, ErrNotReady
		}
		if file.Type != "MP4" || file.Size <= 0 || file.Size > MaximumSourceBytes || !timestamp(file.StartsAt) || !timestamp(file.EndsAt) || !file.EndsAt.After(file.StartsAt) || file.EndsAt.Sub(file.StartsAt) > MaximumRecordingDuration {
			return nil, ErrValidation
		}
		selected = append(selected, file)
	}
	if len(selected) == 0 {
		return nil, ErrNotReady
	}
	slices.SortFunc(selected, func(a, b live.RecordingFile) int {
		if c := a.StartsAt.Compare(b.StartsAt); c != 0 {
			return c
		}
		if c := a.EndsAt.Compare(b.EndsAt); c != 0 {
			return c
		}
		return strings.Compare(a.Source.FileID, b.Source.FileID)
	})
	return selected, nil
}

func OperationKind(action string) (string, error) {
	switch action {
	case "visibility":
		return OperationVisibility, nil
	case "retry":
		return OperationRetry, nil
	case "recover":
		return OperationRecover, nil
	case "remove":
		return OperationRemove, nil
	default:
		return "", ErrValidation
	}
}

func ValidateChange(recordingID string, request ChangeRequest) error {
	if !canonicalID(recordingID) || !revision(request.ExpectedRevision) || !prose(request.Reason, 3, 500) {
		return ErrValidation
	}
	switch request.Action {
	case "visibility":
		if request.Visible == nil || request.RemedyReference != nil || request.ReplacementID != nil {
			return ErrValidation
		}
	case "retry", "recover":
		if request.Visible != nil || request.RemedyReference != nil || request.ReplacementID != nil {
			return ErrValidation
		}
	case "remove":
		if request.Visible != nil || request.RemedyReference == nil || !identifier(*request.RemedyReference, 128) {
			return ErrValidation
		}
		if request.ReplacementID != nil && (!canonicalID(*request.ReplacementID) || *request.ReplacementID == recordingID) {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return nil
}

func ValidatePlayback(request PlaybackRequest) error {
	if !revision(request.ExpectedRevision) || !revision(request.ExpectedGeneration) || !canonicalID(request.PartID) {
		return ErrValidation
	}
	return nil
}

func PlaybackTimes(now, accessExpiry time.Time) (PlaybackWindow, error) {
	if !timestamp(now) || !timestamp(accessExpiry) || !accessExpiry.After(now) {
		return PlaybackWindow{}, ErrPlayback
	}
	expires := now.Add(PlaybackLifetime)
	if accessExpiry.Before(expires) {
		expires = accessExpiry
	}
	if !timestamp(expires) {
		return PlaybackWindow{}, ErrPlayback
	}
	lifetime := expires.Sub(now)
	renew := expires.Add(-time.Minute)
	if lifetime <= 2*time.Minute {
		renew = now.Add(lifetime / 2)
	}
	return PlaybackWindow{IssuedAt: now.UTC(), ExpiresAt: expires.UTC(), RenewAfter: renew.UTC()}, nil
}

func SampleWindows(durationMillis int64) ([]SampleWindow, error) {
	if durationMillis <= 0 || durationMillis > MaximumRecordingDuration.Milliseconds() {
		return nil, ErrValidation
	}
	width := min(int64(2000), durationMillis)
	middle := (durationMillis - width) / 2
	return []SampleWindow{{Beginning, 0, width}, {Interior, middle, middle + width}, {End, durationMillis - width, durationMillis}}, nil
}

func AssetDigest(asset StreamAsset) (string, error) {
	if !validBinding(asset.Binding) || !opaque(asset.AccountID, 256) || !hexString(asset.UID, 32) || !identifier(asset.Marker, 256) || !identifier(asset.State, 32) || !opaque(asset.PctComplete, 32) || !timestamp(asset.ObservedAt) {
		return "", ErrValidation
	}
	if asset.DurationSeconds != nil && (math.IsNaN(*asset.DurationSeconds) || math.IsInf(*asset.DurationSeconds, 0) || *asset.DurationSeconds < 0) {
		return "", ErrValidation
	}
	return digest(asset)
}

func ValidatePrivateCreate(request StreamCreate, now time.Time) error {
	if !timestamp(now) || !validBinding(request.Binding) || !canonicalID(request.OperationID) || !opaque(request.AccountID, 256) || !identifier(request.Marker, 256) || !request.RequireSignedURLs || request.AllowDownload {
		return ErrValidation
	}
	grant := SourceAccessRequest{Object: request.Source.Object, AccountID: request.Source.AccountID, CopyOperationID: request.Source.CopyOperationID, Binding: request.Source.Binding, ExpiresAt: request.Source.ExpiresAt}
	if ValidateSourceAccess(grant, now) != nil {
		return ErrValidation
	}
	if request.Source.Binding != request.Binding || request.Source.AccountID != request.AccountID || request.Source.CopyOperationID != request.OperationID {
		return ErrValidation
	}
	if !request.Source.ExpiresAt.After(now) || request.Source.ExpiresAt.After(now.Add(SourceURLLifetime)) || !timestamp(request.Source.ExpiresAt) || !opaque(request.Source.URL, 8192) {
		return ErrValidation
	}
	u, err := url.Parse(request.Source.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return ErrValidation
	}
	return nil
}

func ValidateSourceAccess(request SourceAccessRequest, now time.Time) error {
	if !timestamp(now) || !validBinding(request.Binding) || !verifiedSource(request.Object, now) || !objectBinds(request.Object, request.Binding) || !opaque(request.AccountID, 256) || !canonicalID(request.CopyOperationID) || !timestamp(request.ExpiresAt) || !request.ExpiresAt.After(now) || request.ExpiresAt.After(now.Add(SourceURLLifetime)) {
		return ErrValidation
	}
	return nil
}

func ValidatePublication(input PublicationInput, now time.Time) error {
	a, e := input.Asset, input.Evidence
	if !timestamp(now) || !input.Visible || input.Removed || !validBinding(input.ExpectedBinding) || a.Binding != input.ExpectedBinding || a.AccountID != input.ExpectedAccountID || a.UID != input.ExpectedUID || a.Marker != input.ExpectedMarker {
		return ErrNotReady
	}
	if a.ReadyToStream == nil || !*a.ReadyToStream || a.SignedOnly == nil || !*a.SignedOnly || a.State != "ready" || !completePercentage(a.PctComplete) || !observedBy(a.ObservedAt, now) || a.DurationSeconds == nil {
		return ErrNotReady
	}
	duration := *a.DurationSeconds
	if math.IsNaN(duration) || math.IsInf(duration, 0) || duration <= 0 || duration > MaximumRecordingDuration.Seconds() {
		return ErrNotReady
	}
	deliveryMillis := int64(math.Round(duration * 1000))
	sourceWindows, err := SampleWindows(input.SourceDurationMillis)
	if err != nil {
		return ErrNotReady
	}
	deliveryWindows, err := SampleWindows(deliveryMillis)
	if err != nil || math.Abs(float64(deliveryMillis-input.SourceDurationMillis)) > math.Max(5000, float64(input.SourceDurationMillis)*0.05) {
		return ErrNotReady
	}
	assetHash, err := AssetDigest(a)
	if err != nil || e.Input.Binding != a.Binding || e.Input.AccountID != a.AccountID || e.Input.UID != a.UID || e.Input.AssetSHA256 != assetHash || !hexString(e.Input.ManifestSHA256, 64) || e.Input.SourceDurationMillis != input.SourceDurationMillis || e.Input.DeliveryDurationMillis != deliveryMillis || e.Input.PolicyVersion != ProbePolicyVersion {
		return ErrNotReady
	}
	if e.Coverage != "sampled" || !identifier(e.VerifierVersion, 128) || !hexString(e.ImageSHA256, 64) || len(e.Samples) != 6 {
		return ErrNotReady
	}
	seen := make(map[[2]string]bool, 6)
	for _, sample := range e.Samples {
		windows := sourceWindows
		switch sample.Target {
		case SourceTarget:
		case DeliveryTarget:
			windows = deliveryWindows
		default:
			return ErrNotReady
		}
		key := [2]string{string(sample.Target), string(sample.Window.Position)}
		if seen[key] || !slices.Contains(windows, sample.Window) || !hexString(sample.BytesSHA256, 64) || !observedBy(sample.ObservedAt, now) {
			return ErrNotReady
		}
		if sample.Target == DeliveryTarget && sample.ObservedAt.Before(a.ObservedAt) {
			return ErrNotReady
		}
		if !decodedTrack(sample.Video, sample.Window, true) || !decodedTrack(sample.Audio, sample.Window, false) {
			return ErrNotReady
		}
		if sample.Audio.InputSHA256 == sample.Video.InputSHA256 && sample.Audio.Index == sample.Video.Index {
			return ErrNotReady
		}
		seen[key] = true
	}
	return nil
}

func RetentionFloor(now time.Time, terms []PurchaseTerm, legalHold bool) (Retention, error) {
	if !timestamp(now) || len(terms) > 500 {
		return Retention{}, ErrValidation
	}
	out := Retention{LegalHold: legalHold}
	seen := make(map[string]PurchaseTerm, len(terms))
	for _, term := range terms {
		expiry, err := entitlements.AccessExpiresAt(term.PurchaseConfirmedAt)
		if err != nil || !canonicalID(term.OrderID) || term.PurchaseConfirmedAt.After(now) || !term.ExpiresAt.Equal(expiry) {
			return Retention{}, ErrValidation
		}
		if previous, exists := seen[term.OrderID]; exists && previous != term {
			return Retention{}, ErrConflict
		}
		seen[term.OrderID] = term
		switch entitlements.State(term.State) {
		case entitlements.Revoked:
			continue
		case entitlements.Active, entitlements.Suspended, entitlements.PendingAdmission:
		case entitlements.Expired:
			if now.Before(expiry) {
				return Retention{}, ErrValidation
			}
		default:
			return Retention{}, ErrValidation
		}
		if out.LatestExpiry == nil || expiry.After(*out.LatestExpiry) {
			value := expiry
			out.LatestExpiry = &value
		}
		out.Owed = out.Owed || now.Before(expiry)
	}
	return out, nil
}

func ReconcileAt(endedAt time.Time, attempt int) (*time.Time, error) {
	if !timestamp(endedAt) || attempt < 0 {
		return nil, ErrValidation
	}
	delays := [...]time.Duration{15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour, 48 * time.Hour, 72 * time.Hour, 96 * time.Hour, 120 * time.Hour, 144 * time.Hour, 168 * time.Hour}
	if attempt >= len(delays) {
		return nil, nil
	}
	due := endedAt.Add(delays[attempt]).UTC()
	if !timestamp(due) {
		return nil, ErrValidation
	}
	return &due, nil
}

type partCursor struct {
	Binding string
	After   int
}

func PartCursor(upload UploadCheckpoint, after int) (string, error) {
	if !validUpload(upload) || after <= 0 || after >= partCount(upload.Object.Size) {
		return "", ErrValidation
	}
	binding, err := digest(upload)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(partCursor{Binding: binding, After: after})
	if err != nil {
		return "", ErrValidation
	}
	return base64.RawURLEncoding.EncodeToString(body), nil
}

func ParsePartCursor(upload UploadCheckpoint, cursor string) (int, error) {
	if !validUpload(upload) {
		return 0, ErrValidation
	}
	if cursor == "" {
		return 0, nil
	}
	if len(cursor) > 1024 {
		return 0, ErrValidation
	}
	body, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil {
		return 0, ErrValidation
	}
	var value partCursor
	if json.Unmarshal(body, &value) != nil {
		return 0, ErrValidation
	}
	expected, err := PartCursor(upload, value.After)
	// Exact re-encoding excludes unknown fields, duplicate keys and alternate forms.
	if err != nil || expected != cursor {
		return 0, ErrValidation
	}
	return value.After, nil
}

func ReconcileParts(upload UploadCheckpoint, retained []PartReceipt, pages []PartPage) ([]PartReceipt, error) {
	if !validUpload(upload) || len(retained) != partCount(upload.Object.Size) || len(pages) == 0 || len(pages) > MaximumTransferParts {
		return nil, ErrValidation
	}
	for i, part := range retained {
		if !validPart(upload.Object, part) || part.Number != i+1 {
			return nil, ErrValidation
		}
	}
	next, number := "", 0
	for i, page := range pages {
		if page.Upload != upload || page.Cursor != next || len(page.Parts) == 0 || len(page.Parts) > MaximumListedParts {
			return nil, ErrConflict
		}
		if marker, err := ParsePartCursor(upload, page.Cursor); err != nil || marker != number {
			return nil, ErrConflict
		}
		for _, observed := range page.Parts {
			if number >= len(retained) {
				return nil, ErrConflict
			}
			expected := retained[number]
			if observed.Number != expected.Number || observed.Size != expected.Size || observed.ETag != expected.ETag || (observed.SHA256 != nil && *observed.SHA256 != expected.SHA256) {
				return nil, ErrConflict
			}
			number++
		}
		if page.Terminal {
			if i != len(pages)-1 || page.NextCursor != "" || number != len(retained) {
				return nil, ErrConflict
			}
			return slices.Clone(retained), nil
		}
		expected, err := PartCursor(upload, number)
		if err != nil || page.NextCursor != expected {
			return nil, ErrConflict
		}
		next = page.NextCursor
	}
	return nil, ErrNotReady
}

func canonicalID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}
func revision(value uint64) bool { return value > 0 && value <= MaximumSafeRevision }
func timestamp(value time.Time) bool {
	return !value.IsZero() && value.Year() >= 1 && value.Year() <= 9999
}
func observedBy(value, now time.Time) bool { return timestamp(value) && !value.After(now) }
func opaque(value string, limit int) bool {
	if len(value) == 0 || len(value) > limit || !utf8.ValidString(value) || strings.TrimSpace(value) == "" {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
func prose(value string, minimum, maximum int) bool {
	return opaque(value, maximum*4) && utf8.RuneCountInString(value) >= minimum && utf8.RuneCountInString(value) <= maximum
}
func identifier(value string, limit int) bool {
	if value == "" || len(value) > limit {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}
func hexString(value string, length int) bool {
	if len(value) != length {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}
func sourceIdentity(source live.RecordingIdentity) bool {
	return opaque(source.AccountID, 256) && opaque(source.OwnerID, 256) && opaque(source.MeetingID, 256) && opaque(source.OccurrenceID, 2048) && opaque(source.FileID, 256)
}
func validBinding(b Binding) bool {
	return identifier(b.Environment, 64) && canonicalID(b.RecordingID) && canonicalID(b.PartID) && hexString(b.SourceKey, 64) && hexString(b.SourceSHA256, 64) && revision(b.Generation) && revision(b.SourceGeneration)
}
func validObject(o ObjectSpec) bool {
	key, err := SourceKey(o.Environment, o.Source)
	return err == nil && key == o.SourceKey && revision(o.Generation) && identifier(o.Bucket, 63) && opaque(o.Key, 1024) && opaque(o.SourceValidator, 1024) && o.Size > 0 && o.Size <= MaximumSourceBytes
}
func validUpload(u UploadCheckpoint) bool {
	return validObject(u.Object) && opaque(u.UploadID, 1024) && u.Generation == u.Object.Generation
}
func validReceipt(o ObjectReceipt, now time.Time) bool {
	return validObject(o.Object) && o.Size == o.Object.Size && opaque(o.ETag, 1024) && (o.Version == "" || opaque(o.Version, 1024)) && observedBy(o.ObservedAt, now)
}
func verifiedSource(o SourceObject, now time.Time) bool {
	return validReceipt(o.Receipt, now) && hexString(o.SHA256, 64) && observedBy(o.VerifiedAt, now) && !o.VerifiedAt.Before(o.Receipt.ObservedAt)
}
func partCount(size int64) int { return int((size + TransferPartBytes - 1) / TransferPartBytes) }
func validPart(o ObjectSpec, p PartReceipt) bool {
	return p.Number > 0 && p.Number <= partCount(o.Size) && p.Offset == int64(p.Number-1)*TransferPartBytes && p.Size == min(TransferPartBytes, o.Size-p.Offset) && hexString(p.SHA256, 64) && opaque(p.ETag, 1024)
}
func completePercentage(value string) bool {
	if value == "100" {
		return true
	}
	if !strings.HasPrefix(value, "100.") || len(value) < 5 || len(value) > 32 {
		return false
	}
	for _, r := range value[4:] {
		if r != '0' {
			return false
		}
	}
	return true
}
func decodedTrack(t TrackEvidence, w SampleWindow, video bool) bool {
	if t.State != TrackDecoded || t.Index < 0 || t.Index > 255 || !identifier(t.Codec, 64) || !hexString(t.InputSHA256, 64) || t.Frames == 0 || t.CoverArt || t.FirstFrameMillis < w.StartMillis || t.LastFrameMillis >= w.EndMillis || t.LastFrameMillis < t.FirstFrameMillis {
		return false
	}
	if video {
		return t.Frames >= 2 && t.LastFrameMillis > t.FirstFrameMillis && t.Width > 0 && t.Height > 0 && t.Width <= 16384 && t.Height <= 16384
	}
	return t.Channels > 0 && t.Channels <= 64 && t.SampleRate > 0 && t.SampleRate <= 768000
}
func digest(value any) (string, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return "", ErrValidation
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

func PartManifestDigest(object ObjectSpec, parts []PartReceipt) (string, error) {
	if !validObject(object) || len(parts) != partCount(object.Size) {
		return "", ErrValidation
	}
	for i, part := range parts {
		if part.Number != i+1 || !validPart(object, part) {
			return "", ErrValidation
		}
	}
	return digest(parts)
}

func PartPrefixDigest(object ObjectSpec, parts []PartReceipt) (string, error) {
	if !validObject(object) || len(parts) > partCount(object.Size) {
		return "", ErrValidation
	}
	for i, part := range parts {
		if part.Number != i+1 || !validPart(object, part) {
			return "", ErrValidation
		}
	}
	// Empty prefixes have one identity regardless of their slice representation.
	ordered := make([]PartReceipt, len(parts))
	copy(ordered, parts)
	return digest(struct {
		Object ObjectSpec
		Parts  []PartReceipt
	}{object, ordered})
}

// This normal-path estimate does not reserve the journal shared with other work.
func EstimateTransferBudget(size int64) (TransferBudget, error) {
	if size <= 0 || size > MaximumSourceBytes {
		return TransferBudget{}, ErrValidation
	}
	batches := (partCount(size) + MaximumTransferBatchParts - 1) / MaximumTransferBatchParts
	checkpoints := int((size + ReadbackReceiptBytes - 1) / ReadbackReceiptBytes)
	operations := 2*batches + checkpoints + TransferSetupOperations
	return TransferBudget{TransferBatches: batches, ReadbackCheckpoints: checkpoints, SetupOperations: TransferSetupOperations, TotalOperations: operations, JournalRecords: 2 * operations}, nil
}

// Provisional observations never consume the batch's conclusive result identity.
func ValidateTransferBatchObservation(work Work, result Result, now time.Time) error {
	if !resultBound(work, result, now) || work.Transfer == nil || work.Transfer.Step != TransferParts || !work.Dispatched || (result.Outcome != OutcomeUnknown && result.Outcome != OutcomeHeld) || !identifier(result.ReasonCode, 64) || result.ReasonCode == "capacity_blocked" {
		return ErrValidation
	}
	if result.Discovery != nil || result.SourceInventory != nil || result.Transfer != nil || result.Verification != nil || result.Asset != nil || result.Reconcile != nil || result.Probe != nil || result.Retention != nil || result.Capacity != nil {
		return ErrValidation
	}
	return nil
}

func InspectObject(expected ObjectSpec, inspection ObjectInspection, now time.Time) (*ObjectReceipt, error) {
	if !validObject(expected) || inspection.Object != expected || !observedBy(inspection.ObservedAt, now) {
		return nil, ErrValidation
	}
	if inspection.Exists == nil {
		return nil, ErrProviderUncertain
	}
	if !*inspection.Exists {
		if inspection.Receipt != nil {
			return nil, ErrConflict
		}
		return nil, ErrNotFound
	}
	if inspection.Receipt == nil || inspection.Receipt.Object != expected || !validReceipt(*inspection.Receipt, now) || !inspection.Receipt.ObservedAt.Equal(inspection.ObservedAt) {
		return nil, ErrConflict
	}
	result := *inspection.Receipt
	return &result, nil
}

func WorkRequestDigest(work Work) (string, error) {
	work.RequestSHA256 = ""
	work.CheckedAt = time.Time{}
	work.Dispatched, work.Reconciliation = false, false
	work.CurrentRetention = nil
	if work.Verification != nil {
		v := *work.Verification
		v.Checkpoint = nil
		work.Verification = &v
	}
	return digest(work)
}

func ValidateWork(work Work, now time.Time) error {
	if !timestamp(now) || !canonicalID(work.TaskID) || !canonicalID(work.OperationID) || !canonicalID(work.MutationOperationID) || !canonicalID(work.ClassID) || !canonicalID(work.BatchID) || !revision(work.ClassRevision) || !revision(work.Revision) || !authority(work.Authority) || !observedBy(work.CheckedAt, now) {
		return ErrValidation
	}
	count := 0
	for _, present := range []bool{work.Discovery != nil, work.Transfer != nil, work.Verification != nil, work.Encoding != nil, work.Reconcile != nil, work.Probe != nil, work.Retention != nil} {
		if present {
			count++
		}
	}
	hash, err := WorkRequestDigest(work)
	if count != 1 || err != nil || hash != work.RequestSHA256 {
		return ErrValidation
	}
	if work.Stage != StageRetention && work.CurrentRetention != nil {
		return ErrValidation
	}
	switch work.Stage {
	case StageDiscovery:
		d := work.Discovery
		if d == nil || !identifier(d.Environment, 64) || !opaque(d.AccountID, 256) || !opaque(d.OwnerID, 256) || !opaque(d.MeetingID, 256) || !opaque(d.OccurrenceID, 2048) || !window(d.Window) || !identifier(d.LayoutPolicy, 100) {
			return ErrValidation
		}
		if d.Cursor == "" {
			if d.CursorObservedAt != nil {
				return ErrValidation
			}
		} else if !opaque(d.Cursor, 2048) || d.CursorObservedAt == nil || !observedBy(*d.CursorObservedAt, now) {
			return ErrValidation
		}
	case StageTransfer:
		t := work.Transfer
		if t == nil || !canonicalID(t.RecordingID) || !canonicalID(t.PartID) || !validObject(t.Object) || t.File.Source != t.Object.Source || t.File.Size != t.Object.Size {
			return ErrValidation
		}
		if _, err := SelectParts([]live.RecordingFile{t.File}, t.File.Layout); err != nil || !observedBy(t.File.ObservedAt, now) {
			return ErrValidation
		}
		if t.Step != TransferParts && t.Batch != nil {
			return ErrValidation
		}
		switch t.Step {
		case TransferBegin:
			if t.Upload != nil || t.PartNumber != 0 || len(t.RetainedParts) != 0 {
				return ErrValidation
			}
		case TransferPart:
			if t.Upload == nil || !validUpload(*t.Upload) || t.Upload.Object != t.Object || t.PartNumber < 1 || t.PartNumber > partCount(t.Object.Size) || len(t.RetainedParts) != t.PartNumber-1 {
				return ErrValidation
			}
			for i, p := range t.RetainedParts {
				if p.Number != i+1 || !validPart(t.Object, p) {
					return ErrValidation
				}
			}
		case TransferParts:
			b := t.Batch
			if b == nil || t.Upload == nil || !validUpload(*t.Upload) || t.Upload.Object != t.Object || t.PartNumber != 0 || b.FirstPart < 1 || b.LastPart < b.FirstPart || b.LastPart > partCount(t.Object.Size) || b.LastPart-b.FirstPart+1 > MaximumTransferBatchParts || len(t.RetainedParts) != b.FirstPart-1 {
				return ErrValidation
			}
			hash, err := PartPrefixDigest(t.Object, t.RetainedParts)
			if err != nil || b.PrefixSHA256 != hash {
				return ErrValidation
			}
		case TransferComplete:
			if t.Upload == nil || !validUpload(*t.Upload) || t.Upload.Object != t.Object || t.PartNumber != 0 {
				return ErrValidation
			}
			if _, err := PartManifestDigest(t.Object, t.RetainedParts); err != nil {
				return err
			}
		default:
			return ErrValidation
		}
	case StageVerification:
		v := work.Verification
		if v == nil || !canonicalID(v.RecordingID) || !canonicalID(v.PartID) || !validReceipt(v.Object, now) {
			return ErrValidation
		}
		hash, err := PartManifestDigest(v.Object.Object, v.Parts)
		if err != nil || hash != v.ManifestSHA256 {
			return ErrValidation
		}
		if v.Checkpoint != nil {
			return ValidateReadback(v.Object, v.ManifestSHA256, *v.Checkpoint, now)
		}
	case StageEncoding:
		if work.Encoding == nil || !encodingWork(*work.Encoding, now) {
			return ErrValidation
		}
	case StageReconciliation:
		r := work.Reconcile
		if r == nil || !work.Reconciliation || !encodingWork(r.Encoding, now) || r.Lookup.AccountID != r.Encoding.AccountID || r.Lookup.Marker != r.Encoding.Marker || !window(live.RecordingWindow{From: r.Lookup.From, Until: r.Lookup.Until}) {
			return ErrValidation
		}
		if r.UID != nil && !hexString(*r.UID, 32) {
			return ErrValidation
		}
	case StageProbe:
		p := work.Probe
		if p == nil || !verifiedSource(p.Source, now) || !revision(p.VisibilityRevision) || !validBinding(p.Input.Binding) || !objectBinds(p.Source, p.Input.Binding) || p.Input.AccountID != p.Asset.AccountID || p.Input.UID != p.Asset.UID || p.Input.Binding != p.Asset.Binding || p.Input.PolicyVersion != ProbePolicyVersion || !hexString(p.Input.ManifestSHA256, 64) {
			return ErrValidation
		}
		hash, err := AssetDigest(p.Asset)
		if err != nil || hash != p.Input.AssetSHA256 || !observedBy(p.Asset.ObservedAt, now) {
			return ErrValidation
		}
		if _, err := SampleWindows(p.Input.SourceDurationMillis); err != nil {
			return err
		}
		if _, err := SampleWindows(p.Input.DeliveryDurationMillis); err != nil {
			return err
		}
	case StageRetention:
		if work.Retention == nil || !retentionWork(*work.Retention, work, now) {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return nil
}

func ValidateDispatch(before Work, dispatch Dispatch, now time.Time) error {
	if ValidateWork(before, now) != nil || ValidateWork(dispatch.Work, now) != nil || before.RequestSHA256 != dispatch.Work.RequestSHA256 {
		return ErrValidation
	}
	if !dispatch.Claimed {
		return nil
	}
	if before.Dispatched || before.Reconciliation || !dispatch.Work.Dispatched || dispatch.Work.Reconciliation {
		return ErrConflict
	}
	switch before.Stage {
	case StageTransfer, StageEncoding:
		return nil
	case StageRetention:
		if before.CurrentRetention.State != DeletionApproved || dispatch.Work.CurrentRetention.State != DeletionClaimed || dispatch.Work.CurrentRetention.ClaimedAt.Before(before.CheckedAt) {
			return ErrConflict
		}
		return nil
	default:
		return ErrConflict
	}
}

func ValidateCheckpoint(work Work, checkpoint TransferCheckpoint, now time.Time) error {
	if ValidateWork(work, now) != nil || work.Transfer == nil || !observedBy(checkpoint.ObservedAt, now) || checkpoint.ObservedAt.Before(work.CheckedAt) || checkpoint.TaskID != work.TaskID || checkpoint.OperationID != work.OperationID || checkpoint.Object != work.Transfer.Object || checkpoint.Step != work.Transfer.Step || !validUpload(checkpoint.Upload) || checkpoint.Upload.Object != checkpoint.Object {
		return ErrValidation
	}
	t := work.Transfer
	if t.Upload != nil && *t.Upload != checkpoint.Upload {
		return ErrConflict
	}
	if checkpoint.Step != TransferParts && (len(checkpoint.Parts) != 0 || checkpoint.PrefixSHA256 != "") {
		return ErrValidation
	}
	switch checkpoint.Step {
	case TransferBegin:
		if checkpoint.Part != nil || checkpoint.Completed != nil || checkpoint.ManifestSHA256 != "" {
			return ErrValidation
		}
	case TransferPart:
		if checkpoint.Part == nil || checkpoint.Completed != nil || checkpoint.ManifestSHA256 != "" || checkpoint.Part.Number != t.PartNumber || !validPart(t.Object, *checkpoint.Part) {
			return ErrValidation
		}
	case TransferParts:
		b := t.Batch
		if checkpoint.Part != nil || checkpoint.Completed != nil || checkpoint.ManifestSHA256 != "" || len(checkpoint.Parts) == 0 || len(checkpoint.Parts) > b.LastPart-b.FirstPart+1 {
			return ErrValidation
		}
		for i, part := range checkpoint.Parts {
			if part.Number != b.FirstPart+i || !validPart(t.Object, part) {
				return ErrValidation
			}
		}
		hash, err := PartPrefixDigest(t.Object, slices.Concat(t.RetainedParts, checkpoint.Parts))
		if err != nil || checkpoint.PrefixSHA256 != hash {
			return ErrValidation
		}
	case TransferComplete:
		hash, err := PartManifestDigest(t.Object, t.RetainedParts)
		if err != nil || checkpoint.ManifestSHA256 != hash || checkpoint.Part != nil || checkpoint.Completed == nil || checkpoint.Completed.Object != t.Object || !validReceipt(*checkpoint.Completed, now) {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return nil
}

func ValidateReadback(object ObjectReceipt, manifest string, checkpoint ReadbackCheckpoint, now time.Time) error {
	if !validReceipt(object, now) || !hexString(manifest, 64) || checkpoint.Object != object || checkpoint.ManifestSHA256 != manifest || !observedBy(checkpoint.ObservedAt, now) || checkpoint.ObservedAt.Before(object.ObservedAt) || checkpoint.VerifiedOffset <= 0 || checkpoint.VerifiedOffset > object.Size || checkpoint.VerifiedOffset != object.Size && checkpoint.VerifiedOffset%TransferPartBytes != 0 {
		return ErrValidation
	}
	if checkpoint.StateFormat != ReadbackStateFormat || len(checkpoint.SHA256State) != 108 || !hexString(checkpoint.PrefixSHA256, 64) {
		return ErrValidation
	}
	stateHash := sha256.Sum256(checkpoint.SHA256State)
	if hex.EncodeToString(stateHash[:]) != checkpoint.StateSHA256 {
		return ErrValidation
	}
	h := sha256.New()
	if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(checkpoint.SHA256State); err != nil {
		return ErrValidation
	}
	// This versioned Go state ends with the number of bytes hashed, not the resume offset.
	if binary.BigEndian.Uint64(checkpoint.SHA256State[100:]) != uint64(checkpoint.VerifiedOffset) || hex.EncodeToString(h.Sum(nil)) != checkpoint.PrefixSHA256 {
		return ErrValidation
	}
	canonical, err := h.(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil || !bytes.Equal(canonical, checkpoint.SHA256State) {
		return ErrValidation
	}
	return nil
}

func resultBound(work Work, result Result, now time.Time) bool {
	return ValidateWork(work, now) == nil && result.TaskID == work.TaskID && result.OperationID == work.OperationID && result.MutationOperationID == work.MutationOperationID && result.RequestSHA256 == work.RequestSHA256 && result.Stage == work.Stage && observedBy(result.ObservedAt, now) && !result.ObservedAt.Before(work.CheckedAt)
}

func ValidateResult(work Work, result Result, now time.Time) error {
	if !resultBound(work, result, now) {
		return ErrValidation
	}
	if result.SourceInventory != nil && (work.Stage != StageDiscovery || result.Outcome != OutcomeObserved || ValidateSourceInventoryResult(work, result) != nil) {
		return ErrValidation
	}
	count := 0
	for _, present := range []bool{result.Discovery != nil, result.Transfer != nil, result.Verification != nil, result.Asset != nil, result.Reconcile != nil, result.Probe != nil, result.Retention != nil} {
		if present {
			count++
		}
	}
	if result.Outcome != OutcomeObserved {
		if work.Transfer != nil && work.Transfer.Step == TransferParts {
			return ErrValidation
		}
		switch result.Outcome {
		case OutcomeUnknown, OutcomeHeld, OutcomeRejected:
		default:
			return ErrValidation
		}
		if count != 0 || !identifier(result.ReasonCode, 64) {
			return ErrValidation
		}
		if result.ReasonCode == "capacity_blocked" {
			if result.Outcome != OutcomeHeld || work.Encoding == nil || !capacityEvidence(result.Capacity, *work.Encoding, work.MutationOperationID, work.CheckedAt, result.ObservedAt) {
				return ErrValidation
			}
		} else if result.Capacity != nil {
			return ErrValidation
		}
		return nil
	}
	if count != 1 || result.ReasonCode != "" || result.Capacity != nil {
		return ErrValidation
	}
	switch work.Stage {
	case StageDiscovery:
		if result.Discovery == nil || !recordingPage(*result.Discovery, *work.Discovery, result.ObservedAt) {
			return ErrValidation
		}
	case StageTransfer:
		if result.Transfer == nil {
			return ErrValidation
		}
		if err := ValidateCheckpoint(work, *result.Transfer, result.ObservedAt); err != nil {
			return err
		}
		if work.Transfer.Step == TransferParts && (!work.Dispatched || len(result.Transfer.Parts) != work.Transfer.Batch.LastPart-work.Transfer.Batch.FirstPart+1) {
			return ErrValidation
		}
	case StageVerification:
		v := result.Verification
		if v == nil || v.Source.Receipt != work.Verification.Object || !verifiedSource(v.Source, result.ObservedAt) || v.Checkpoint.VerifiedOffset != v.Source.Receipt.Size || v.Source.SHA256 != v.Checkpoint.PrefixSHA256 || !v.Source.VerifiedAt.Equal(v.Checkpoint.ObservedAt) {
			return ErrValidation
		}
		return ValidateReadback(work.Verification.Object, work.Verification.ManifestSHA256, v.Checkpoint, result.ObservedAt)
	case StageEncoding:
		if result.Asset == nil || !assetBinds(*result.Asset, *work.Encoding, result.ObservedAt) {
			return ErrValidation
		}
	case StageReconciliation:
		r := result.Reconcile
		if r == nil || (r.Asset == nil) == (r.Search == nil) {
			return ErrValidation
		}
		if r.Asset != nil {
			if work.Reconcile.UID == nil || r.Asset.UID != *work.Reconcile.UID || !assetBinds(*r.Asset, work.Reconcile.Encoding, result.ObservedAt) {
				return ErrValidation
			}
		} else {
			if work.Reconcile.UID != nil || !streamPage(*r.Search, work.Reconcile.Encoding, result.ObservedAt) {
				return ErrValidation
			}
		}
	case StageProbe:
		if result.Probe == nil || result.Probe.Input != work.Probe.Input {
			return ErrValidation
		}
		p := work.Probe
		// Evidence validation does not establish current visibility or playback authority.
		return ValidatePublication(PublicationInput{Asset: p.Asset, ExpectedBinding: p.Input.Binding, ExpectedAccountID: p.Input.AccountID, ExpectedUID: p.Input.UID, ExpectedMarker: p.Asset.Marker, SourceDurationMillis: p.Input.SourceDurationMillis, Evidence: *result.Probe, Visible: true}, result.ObservedAt)
	case StageRetention:
		if result.Retention == nil || !sameTarget(result.Retention.Target, work.Retention.Target) || result.Retention.Exists == nil || !observedBy(result.Retention.ObservedAt, result.ObservedAt) {
			return ErrValidation
		}
		if !work.Dispatched || work.CurrentRetention.ClaimedAt == nil || result.Retention.ObservedAt.Before(*work.CurrentRetention.ClaimedAt) || result.Retention.ObservedAt.Before(work.Retention.Plan.ApprovedAt) {
			return ErrValidation
		}
		if source := work.Retention.Target.Source; source != nil && result.Retention.ObservedAt.Before(source.VerifiedAt) {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return nil
}

func authority(a live.Authority) bool {
	return canonicalID(a.AccountID) && opaque(a.Issuer, 1024) && opaque(a.Subject, 256) && (a.PasswordReset == "" || opaque(a.PasswordReset, 256))
}
func window(w live.RecordingWindow) bool {
	return timestamp(w.From) && timestamp(w.Until) && w.Until.After(w.From) && !w.Until.After(w.From.AddDate(0, 1, 0))
}
func objectBinds(o SourceObject, b Binding) bool {
	return o.Receipt.Object.Environment == b.Environment && o.Receipt.Object.SourceKey == b.SourceKey && o.Receipt.Object.Generation == b.SourceGeneration && o.SHA256 == b.SourceSHA256
}
func encodingWork(e EncodingWork, now time.Time) bool {
	return validBinding(e.Binding) && verifiedSource(e.Source, now) && objectBinds(e.Source, e.Binding) && opaque(e.AccountID, 256) && identifier(e.Marker, 256) && revision(e.VisibilityRevision)
}
func assetBinds(a StreamAsset, e EncodingWork, now time.Time) bool {
	_, err := AssetDigest(a)
	return err == nil && a.AccountID == e.AccountID && a.Marker == e.Marker && a.Binding == e.Binding && observedBy(a.ObservedAt, now)
}
func recordingPage(p live.RecordingPage, w DiscoveryWork, now time.Time) bool {
	if len(p.Files) > MaximumParts || !observedBy(p.ObservedAt, now) || p.Total != nil && (*p.Total < len(p.Files) || *p.Total > 100000) || p.Terminal && p.NextPageToken != "" || !p.Terminal && !opaque(p.NextPageToken, 2048) {
		return false
	}
	for _, f := range p.Files {
		if !sourceIdentity(f.Source) || f.Source.AccountID != w.AccountID || f.Source.OwnerID != w.OwnerID || f.Source.MeetingID != w.MeetingID || f.Source.OccurrenceID != w.OccurrenceID || !observedBy(f.ObservedAt, now) {
			return false
		}
	}
	return true
}
func streamPage(p StreamPage, e EncodingWork, now time.Time) bool {
	if !observedBy(p.ObservedAt, now) || len(p.Assets) > 1000 || p.Total != nil && *p.Total < len(p.Assets) || p.Complete && (p.Total == nil || *p.Total != len(p.Assets) || len(p.Assets) == 1000) {
		return false
	}
	seen := make(map[string]bool, len(p.Assets))
	for _, a := range p.Assets {
		if seen[a.UID] || !assetBinds(a, e, now) {
			return false
		}
		seen[a.UID] = true
	}
	return true
}
func sameTarget(a, b DeletionTarget) bool {
	x, err := digest(a)
	if err != nil {
		return false
	}
	y, err := digest(b)
	return err == nil && x == y
}
func retentionWork(r RetentionWork, w Work, now time.Time) bool {
	if w.CurrentRetention == nil {
		return false
	}
	a, p, target := *w.CurrentRetention, r.Plan, r.Target
	if r.Anchor.State != DeletionApproved || r.Anchor.ClaimOperationID != nil || r.Anchor.ClaimedAt != nil || r.Anchor.ID != a.ID || r.Anchor.BatchID != a.BatchID || r.Anchor.SourceKey != a.SourceKey || r.Anchor.Generation != a.Generation || r.Anchor.HoldRevision != p.ExpectedHoldRevision || r.Anchor.ObligationRevision != p.ExpectedObligationRevision {
		return false
	}
	if !canonicalID(a.ID) || a.BatchID != w.BatchID || !hexString(a.SourceKey, 64) || !revision(a.Generation) || !revision(a.HoldRevision) || !revision(a.ObligationRevision) || !canonicalID(p.OperationID) || p.OperationID != w.MutationOperationID || p.AnchorID != a.ID || !hexString(p.EvidenceSHA256, 64) || !authority(p.ApprovedBy) || !observedBy(p.ApprovedAt, now) || !hexString(r.ObligationsSHA256, 64) || !hexString(r.HoldsSHA256, 64) {
		return false
	}
	if !revision(p.ExpectedGeneration) || !revision(p.ExpectedHoldRevision) || !revision(p.ExpectedObligationRevision) || p.ExpectedGeneration != a.Generation || !validBinding(target.Binding) || target.Binding.SourceKey != a.SourceKey {
		return false
	}
	if a.ReplacementSourceKey != nil && (!hexString(*a.ReplacementSourceKey, 64) || *a.ReplacementSourceKey == a.SourceKey) {
		return false
	}
	if w.Dispatched {
		if a.ClaimedAt == nil || !observedBy(*a.ClaimedAt, now) || a.ClaimedAt.Before(p.ApprovedAt) {
			return false
		}
	} else if a.ClaimedAt != nil {
		return false
	}
	if w.Reconciliation {
		if !w.Dispatched || (a.State != DeletionClaimed && a.State != DeletionUnknown && a.State != DeletionConfirmed) || a.ClaimOperationID == nil || *a.ClaimOperationID != p.OperationID || a.HoldRevision < p.ExpectedHoldRevision || a.ObligationRevision < p.ExpectedObligationRevision {
			return false
		}
	} else {
		if a.State != DeletionApproved && !(w.Dispatched && a.State == DeletionClaimed) || p.ExpectedHoldRevision != a.HoldRevision || p.ExpectedObligationRevision != a.ObligationRevision {
			return false
		}
		if w.Dispatched {
			if a.ClaimOperationID == nil || *a.ClaimOperationID != p.OperationID {
				return false
			}
		} else if a.ClaimOperationID != nil {
			return false
		}
	}
	switch target.Kind {
	case DeleteStreamAsset:
		return opaque(target.AccountID, 256) && hexString(target.UID, 32) && target.Source == nil
	case DeleteSourceObject:
		return target.AccountID == "" && target.UID == "" && target.Source != nil && verifiedSource(*target.Source, now) && !p.ApprovedAt.Before(target.Source.VerifiedAt) && objectBinds(*target.Source, target.Binding)
	default:
		return false
	}
}

func capacityEvidence(c *CapacityEvidence, work EncodingWork, operation string, checked, now time.Time) bool {
	if c == nil || c.AccountID != work.AccountID || c.Environment != work.Binding.Environment || c.CopyOperationID != operation || !hexString(c.ObservationSHA256, 64) || !observedBy(c.ObservedAt, now) || c.ObservedAt.Before(checked) || c.Limit < 0 || c.Used < 0 || c.Required <= 0 {
		return false
	}
	if c.Resource != "storage_bytes" && c.Resource != "encoding_slots" {
		return false
	}
	return c.Used >= c.Limit || c.Required > c.Limit-c.Used
}
