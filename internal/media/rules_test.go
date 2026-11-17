package media

import (
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

const (
	recordingID = "10000000-0000-4000-8000-000000000001"
	partID      = "10000000-0000-4000-8000-000000000002"
	operationID = "10000000-0000-4000-8000-000000000003"
)

var observed = time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)

func sourceFile(id, layout string, start time.Time) live.RecordingFile {
	return live.RecordingFile{Source: live.RecordingIdentity{AccountID: "zoom-account", OwnerID: "owner", MeetingID: "123456789", OccurrenceID: "occurrence+/=", FileID: id}, Layout: layout, Type: "MP4", Status: "completed", StartsAt: start, EndsAt: start.Add(time.Minute), Size: 1024, ObservedAt: observed}
}

func TestTransferBudgetCountsSharedJournalOperationsAndRecords(t *testing.T) {
	for _, tc := range []struct {
		name                                      string
		size                                      int64
		batches, checkpoints, operations, records int
	}{
		{"one_byte", 1, 1, 1, 11, 22},
		{"one_part", 8 << 20, 1, 1, 11, 22},
		{"readback_boundary", 64 << 20, 1, 1, 11, 22},
		{"next_readback", (64 << 20) + 1, 1, 2, 12, 24},
		{"one_batch", 256 << 20, 1, 4, 14, 28},
		{"next_batch", (256 << 20) + 1, 2, 5, 17, 34},
		{"maximum", 16 << 30, 64, 256, 392, 784},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EstimateTransferBudget(tc.size)
			want := TransferBudget{TransferBatches: tc.batches, ReadbackCheckpoints: tc.checkpoints, SetupOperations: 8, TotalOperations: tc.operations, JournalRecords: tc.records}
			if err != nil || got != want {
				t.Fatalf("budget: got %+v, err %v, want %+v", got, err, want)
			}
		})
	}
	for _, size := range []int64{0, -1, MaximumSourceBytes + 1, math.MaxInt64} {
		if got, err := EstimateTransferBudget(size); !errors.Is(err, ErrValidation) || got != (TransferBudget{}) {
			t.Fatal("invalid source acquired a budget")
		}
	}
	if MaximumTransferBatchParts != 32 || ReadbackReceiptBytes != 64<<20 || TransferPartBytes != 8<<20 || MaximumTransferParts != 2048 || MaximumSourceBytes != 16<<30 {
		t.Fatal("bounded preservation policy changed")
	}
}

func transferParts(object ObjectSpec, first, last int) []PartReceipt {
	parts := make([]PartReceipt, 0, max(0, last-first+1))
	for n := first; n <= last; n++ {
		offset := int64(n-1) * TransferPartBytes
		parts = append(parts, PartReceipt{Number: n, Offset: offset, Size: min(TransferPartBytes, object.Size-offset), SHA256: fmt.Sprintf("%064x", n), ETag: fmt.Sprintf("part-%d", n)})
	}
	return parts
}

func transferBatchFixture(t *testing.T, count, first, last int) Work {
	t.Helper()
	w := workFixture(StageTransfer)
	w.Transfer.Object = objectSpec(int64(count)*TransferPartBytes - 1)
	w.Transfer.File.Size = w.Transfer.Object.Size
	w.Transfer.Step = TransferParts
	w.Transfer.Upload = &UploadCheckpoint{Object: w.Transfer.Object, Generation: w.Transfer.Object.Generation, UploadID: "upload-1"}
	w.Transfer.RetainedParts = transferParts(w.Transfer.Object, 1, first-1)
	prefix, err := PartPrefixDigest(w.Transfer.Object, w.Transfer.RetainedParts)
	if err != nil {
		t.Fatalf("batch prefix: %v", err)
	}
	w.Transfer.Batch = &PartBatch{FirstPart: first, LastPart: last, PrefixSHA256: prefix}
	w.RequestSHA256, err = WorkRequestDigest(w)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func transferBatchCheckpoint(t *testing.T, w Work, last int) TransferCheckpoint {
	t.Helper()
	parts := transferParts(w.Transfer.Object, w.Transfer.Batch.FirstPart, last)
	prefix := append(append([]PartReceipt{}, w.Transfer.RetainedParts...), parts...)
	hash, err := PartPrefixDigest(w.Transfer.Object, prefix)
	if err != nil {
		t.Fatal(err)
	}
	return TransferCheckpoint{TaskID: w.TaskID, OperationID: w.OperationID, Object: w.Transfer.Object, Step: TransferParts, Upload: *w.Transfer.Upload, Parts: parts, PrefixSHA256: hash, ObservedAt: observed}
}

func TestPartPrefixBindsExactObjectAndContiguousReceipts(t *testing.T) {
	object := objectSpec(33*TransferPartBytes - 1)
	empty, err := PartPrefixDigest(object, nil)
	if err != nil || len(empty) != 64 {
		t.Fatalf("empty prefix: %v", err)
	}
	if explicit, err := PartPrefixDigest(object, []PartReceipt{}); err != nil || explicit != empty {
		t.Fatal("empty prefix has two identities")
	}
	for _, count := range []int{1, 32, 33} {
		parts := transferParts(object, 1, count)
		hash, err := PartPrefixDigest(object, parts)
		if err != nil || hash == empty {
			t.Fatalf("valid prefix %d: %v", count, err)
		}
		parts[count-1].SHA256 = strings.Repeat("e", 64)
		if changed, err := PartPrefixDigest(object, parts); err != nil || changed == hash {
			t.Fatal("changed content reused prefix")
		}
	}
	for _, change := range []func(*ObjectSpec){
		func(o *ObjectSpec) { o.Generation++ },
		func(o *ObjectSpec) { o.SourceValidator = "other-validator" },
		func(o *ObjectSpec) { o.Bucket = "other-bucket" },
		func(o *ObjectSpec) { o.Key = "other-key" },
		func(o *ObjectSpec) { o.Size-- },
	} {
		other := object
		change(&other)
		if hash, err := PartPrefixDigest(other, nil); err != nil || hash == empty {
			t.Fatal("prefix failed to bind exact object")
		}
	}
	for name, change := range map[string]func([]PartReceipt) []PartReceipt{
		"gap":           func(p []PartReceipt) []PartReceipt { return p[1:] },
		"duplicate":     func(p []PartReceipt) []PartReceipt { p[1] = p[0]; return p },
		"order":         func(p []PartReceipt) []PartReceipt { p[0], p[1] = p[1], p[0]; return p },
		"offset":        func(p []PartReceipt) []PartReceipt { p[1].Offset++; return p },
		"size":          func(p []PartReceipt) []PartReceipt { p[1].Size--; return p },
		"hash":          func(p []PartReceipt) []PartReceipt { p[1].SHA256 = ""; return p },
		"etag":          func(p []PartReceipt) []PartReceipt { p[1].ETag = ""; return p },
		"beyond_source": func(p []PartReceipt) []PartReceipt { return transferParts(object, 1, 34) },
	} {
		t.Run(name, func(t *testing.T) {
			if hash, err := PartPrefixDigest(object, change(transferParts(object, 1, 2))); !errors.Is(err, ErrValidation) || hash != "" {
				t.Fatal("malformed prefix accepted")
			}
		})
	}
	if _, err := PartManifestDigest(object, transferParts(object, 1, 32)); !errors.Is(err, ErrValidation) {
		t.Fatal("partial prefix became complete manifest")
	}
	object.Generation = 0
	if _, err := PartPrefixDigest(object, nil); !errors.Is(err, ErrValidation) {
		t.Fatal("invalid object accepted with empty prefix")
	}
}

func TestTransferBatchWorkBindsRangePrefixAndOriginalClaim(t *testing.T) {
	for _, bounds := range [][3]int{{1, 1, 1}, {32, 1, 32}, {33, 33, 33}, {2048, 2017, 2048}} {
		w := transferBatchFixture(t, bounds[0], bounds[1], bounds[2])
		if err := ValidateWork(w, observed); err != nil {
			t.Fatalf("valid batch %v: %v", bounds, err)
		}
		claimed := w
		claimed.Dispatched = true
		if err := ValidateDispatch(w, Dispatch{Work: claimed, Claimed: true}, observed); err != nil {
			t.Fatalf("original batch claim: %v", err)
		}
		if ValidateDispatch(claimed, Dispatch{Work: claimed, Claimed: true}, observed) == nil {
			t.Fatal("batch claim repeated")
		}
		claimed.Reconciliation = true
		if hash, err := WorkRequestDigest(claimed); err != nil || hash != w.RequestSHA256 || ValidateDispatch(claimed, Dispatch{Work: claimed}, observed) != nil || ValidateDispatch(claimed, Dispatch{Work: claimed, Claimed: true}, observed) == nil {
			t.Fatal("restored claim changed identity or permitted writes")
		}
	}
	for name, change := range map[string]func(*TransferWork){
		"missing_batch":       func(w *TransferWork) { w.Batch = nil },
		"zero_first":          func(w *TransferWork) { w.Batch.FirstPart = 0 },
		"reversed":            func(w *TransferWork) { w.Batch.LastPart = 32 },
		"oversized":           func(w *TransferWork) { w.Batch.LastPart = 65 },
		"source_end":          func(w *TransferWork) { w.Batch.LastPart = 67 },
		"single_part_field":   func(w *TransferWork) { w.PartNumber = 33 },
		"missing_upload":      func(w *TransferWork) { w.Upload = nil },
		"foreign_upload":      func(w *TransferWork) { w.Upload.Object.Generation++ },
		"missing_prefix_part": func(w *TransferWork) { w.RetainedParts = w.RetainedParts[1:] },
		"extra_prefix_part":   func(w *TransferWork) { w.RetainedParts = append(w.RetainedParts, transferParts(w.Object, 33, 33)...) },
		"changed_receipt":     func(w *TransferWork) { w.RetainedParts[1].SHA256 = strings.Repeat("e", 64) },
		"wrong_prefix":        func(w *TransferWork) { w.Batch.PrefixSHA256 = strings.Repeat("e", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			w := transferBatchFixture(t, 66, 33, 64)
			change(w.Transfer)
			w.RequestSHA256, _ = WorkRequestDigest(w)
			if ValidateWork(w, observed) == nil {
				t.Fatal("invalid bound batch accepted")
			}
		})
	}
	w := transferBatchFixture(t, 64, 1, 31)
	w.Transfer.Batch.LastPart = 32
	if ValidateWork(w, observed) == nil {
		t.Fatal("batch grew under original request digest")
	}
	if hash, err := WorkRequestDigest(w); err != nil || hash == w.RequestSHA256 {
		t.Fatal("range missing from immutable request")
	}
}

func TestTransferBatchCheckpointIsProvisionalUntilFullResult(t *testing.T) {
	w := transferBatchFixture(t, 66, 33, 64)
	w.Dispatched = true
	for _, last := range []int{33, 63, 64} {
		cp := transferBatchCheckpoint(t, w, last)
		if err := ValidateCheckpoint(w, cp, observed); err != nil {
			t.Fatalf("valid provisional prefix through %d: %v", last, err)
		}
		r := resultFixture(w)
		r.Transfer = &cp
		err := ValidateResult(w, r, observed)
		if (last == 64) != (err == nil) {
			t.Fatalf("batch completion at %d: %v", last, err)
		}
	}
	for name, change := range map[string]func(*TransferCheckpoint){
		"empty":               func(c *TransferCheckpoint) { c.Parts = nil },
		"missing_first":       func(c *TransferCheckpoint) { c.Parts = c.Parts[1:] },
		"duplicate":           func(c *TransferCheckpoint) { c.Parts[1] = c.Parts[0] },
		"extra":               func(c *TransferCheckpoint) { c.Parts = append(c.Parts, transferParts(w.Transfer.Object, 65, 65)...) },
		"wrong_hash":          func(c *TransferCheckpoint) { c.Parts[0].SHA256 = strings.Repeat("e", 64) },
		"wrong_prefix":        func(c *TransferCheckpoint) { c.PrefixSHA256 = strings.Repeat("e", 64) },
		"single_part_payload": func(c *TransferCheckpoint) { c.Part = &c.Parts[0] },
		"completed_payload":   func(c *TransferCheckpoint) { c.Completed = &ObjectReceipt{} },
		"full_manifest":       func(c *TransferCheckpoint) { c.ManifestSHA256 = strings.Repeat("e", 64) },
		"foreign_task":        func(c *TransferCheckpoint) { c.TaskID = partID },
		"foreign_upload":      func(c *TransferCheckpoint) { c.Upload.UploadID = "other-upload" },
		"foreign_object":      func(c *TransferCheckpoint) { c.Object.Generation++ },
		"before_work":         func(c *TransferCheckpoint) { c.ObservedAt = observed.Add(-time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			cp := transferBatchCheckpoint(t, w, 64)
			change(&cp)
			if ValidateCheckpoint(w, cp, observed) == nil {
				t.Fatal("invalid provisional prefix accepted")
			}
		})
	}
}

func TestTransferBatchUnknownDoesNotConsumeConclusiveResult(t *testing.T) {
	w := transferBatchFixture(t, 32, 1, 32)
	w.Dispatched = true
	r := resultFixture(w)
	r.Transfer, r.Outcome, r.ReasonCode = nil, OutcomeUnknown, "provider_outcome_unknown"
	for _, outcome := range []Outcome{OutcomeUnknown, OutcomeHeld} {
		r.Outcome = outcome
		if err := ValidateTransferBatchObservation(w, r, observed); err != nil {
			t.Fatalf("provisional observation: %v", err)
		}
		if ValidateResult(w, r, observed) == nil {
			t.Fatal("provisional observation occupied conclusive result")
		}
	}
	for name, change := range map[string]func(*Result){
		"rejected":                  func(r *Result) { r.Outcome = OutcomeRejected },
		"observed":                  func(r *Result) { r.Outcome = OutcomeObserved },
		"unknown_kind":              func(r *Result) { r.Outcome = Outcome("other") },
		"foreign_task":              func(r *Result) { r.TaskID = partID },
		"foreign_plan":              func(r *Result) { r.OperationID = partID },
		"foreign_claim":             func(r *Result) { r.MutationOperationID = partID },
		"foreign_request":           func(r *Result) { r.RequestSHA256 = strings.Repeat("e", 64) },
		"foreign_stage":             func(r *Result) { r.Stage = StageVerification },
		"future":                    func(r *Result) { r.ObservedAt = observed.Add(time.Second) },
		"old":                       func(r *Result) { r.ObservedAt = observed.Add(-time.Second) },
		"missing_reason":            func(r *Result) { r.ReasonCode = "" },
		"capacity":                  func(r *Result) { r.Capacity = &CapacityEvidence{} },
		"capacity_without_evidence": func(r *Result) { r.ReasonCode = "capacity_blocked" },
		"success_payload":           func(r *Result) { cp := transferBatchCheckpoint(t, w, 32); r.Transfer = &cp },
	} {
		t.Run(name, func(t *testing.T) {
			bad := r
			change(&bad)
			if ValidateTransferBatchObservation(w, bad, observed) == nil || ValidateResult(w, bad, observed) == nil {
				t.Fatal("invalid observation gained authority")
			}
		})
	}
	before, _ := json.Marshal(r)
	w.Reconciliation = true
	if err := ValidateTransferBatchObservation(w, r, observed.Add(time.Minute)); err != nil {
		t.Fatal("original uncertain evidence lost during read-only reconciliation")
	}
	full := resultFixture(w)
	cp := transferBatchCheckpoint(t, w, 32)
	cp.ObservedAt, full.ObservedAt = observed.Add(time.Minute), observed.Add(time.Minute)
	full.Transfer = &cp
	if err := ValidateResult(w, full, full.ObservedAt); err != nil {
		t.Fatalf("conclusive readback after unknown: %v", err)
	}
	if err := ValidateResult(w, full, full.ObservedAt.Add(time.Minute)); err != nil {
		t.Fatal("exact conclusive evidence cannot be replayed")
	}
	after, _ := json.Marshal(r)
	if string(before) != string(after) || ValidateDispatch(w, Dispatch{Work: w, Claimed: true}, full.ObservedAt) == nil {
		t.Fatal("reconciliation rewrote observation or repeated dispatch")
	}
	w.Dispatched = false
	if ValidateTransferBatchObservation(w, r, full.ObservedAt) == nil || ValidateResult(w, full, full.ObservedAt) == nil {
		t.Fatal("unclaimed batch acquired evidence authority")
	}
}

func TestTransferBatchFieldsCannotChangeLegacyStages(t *testing.T) {
	w := workFixture(StageTransfer)
	w.Transfer.Batch = &PartBatch{FirstPart: 1, LastPart: 1, PrefixSHA256: strings.Repeat("a", 64)}
	w.RequestSHA256, _ = WorkRequestDigest(w)
	if ValidateWork(w, observed) == nil {
		t.Fatal("Begin silently accepted batch identity")
	}
	w = workFixture(StageTransfer)
	for _, change := range []func(*TransferCheckpoint){
		func(cp *TransferCheckpoint) { cp.Parts = transferParts(w.Transfer.Object, 1, 1) },
		func(cp *TransferCheckpoint) { cp.PrefixSHA256 = strings.Repeat("a", 64) },
	} {
		cp := *resultFixture(w).Transfer
		change(&cp)
		if ValidateCheckpoint(w, cp, observed) == nil {
			t.Fatal("Begin silently accepted batch receipt fields")
		}
	}
	r := resultFixture(w)
	r.Transfer, r.Outcome, r.ReasonCode = nil, OutcomeUnknown, "upload_unknown"
	if ValidateResult(w, r, observed) != nil || ValidateTransferBatchObservation(w, r, observed) == nil {
		t.Fatal("legacy Begin outcome routed through batch path")
	}
}

func TestTransferReadbackRetainsProvisionalAndFinalBoundaries(t *testing.T) {
	object := objectSpec(ReadbackReceiptBytes + 3)
	parts := transferParts(object, 1, partCount(object.Size))
	manifest, err := PartManifestDigest(object, parts)
	if err != nil {
		t.Fatal(err)
	}
	receipt := ObjectReceipt{Object: object, ETag: "whole-object", Size: object.Size, ObservedAt: observed}
	w := workFixture(StageVerification)
	w.Verification.Object, w.Verification.Parts, w.Verification.ManifestSHA256 = receipt, parts, manifest
	w.RequestSHA256, _ = WorkRequestDigest(w)
	h := sha256.New()
	buffer := make([]byte, 64<<10)
	var offset int64
	for _, boundary := range []int64{TransferPartBytes, ReadbackReceiptBytes, object.Size} {
		for offset < boundary {
			n := min(int64(len(buffer)), boundary-offset)
			_, _ = h.Write(buffer[:n])
			offset += n
		}
		state, err := h.(encoding.BinaryMarshaler).MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		stateHash := sha256.Sum256(state)
		cp := ReadbackCheckpoint{Object: receipt, ManifestSHA256: manifest, VerifiedOffset: offset, StateFormat: ReadbackStateFormat, SHA256State: state, StateSHA256: hex.EncodeToString(stateHash[:]), PrefixSHA256: hex.EncodeToString(h.Sum(nil)), ObservedAt: observed}
		if err := ValidateReadback(receipt, manifest, cp, observed.Add(time.Hour)); err != nil {
			t.Fatalf("historical hash checkpoint at %d: %v", offset, err)
		}
		r := resultFixture(w)
		r.Verification = &VerificationResult{Source: SourceObject{Receipt: receipt, SHA256: cp.PrefixSHA256, VerifiedAt: observed}, Checkpoint: cp}
		if err := ValidateResult(w, r, observed.Add(time.Hour)); (offset == object.Size) != (err == nil) {
			t.Fatalf("source verification at %d: %v", offset, err)
		}
		resumed := w
		v := *w.Verification
		v.Checkpoint = &cp
		resumed.Verification = &v
		if hash, err := WorkRequestDigest(resumed); err != nil || hash != w.RequestSHA256 {
			t.Fatal("readback progress rewrote immutable verification task")
		}
	}
}

func TestSourceIdentityAndDeterministicLayoutSelection(t *testing.T) {
	a := sourceFile("file-a", DefaultLayout, observed.Add(-2*time.Minute))
	b := sourceFile("file-b", DefaultLayout, observed.Add(-time.Minute))
	key, err := SourceKey("local", a.Source)
	if err != nil || len(key) != 64 {
		t.Fatalf("opaque source identity: %v", err)
	}
	same, err := SourceKey("local", a.Source)
	if err != nil || same != key {
		t.Fatal("source key is not stable")
	}
	for _, change := range []func(*live.RecordingIdentity){func(s *live.RecordingIdentity) { s.AccountID += "-other" }, func(s *live.RecordingIdentity) { s.OccurrenceID += "-other" }, func(s *live.RecordingIdentity) { s.FileID += "-other" }} {
		other := a.Source
		change(&other)
		if got, err := SourceKey("local", other); err != nil || got == key {
			t.Fatal("source association collapsed")
		}
	}
	if other, err := SourceKey("staging", a.Source); err != nil || other == key {
		t.Fatal("environment association collapsed")
	}
	for _, invalid := range []string{"", "\x00", strings.Repeat("x", 257)} {
		other := a.Source
		other.FileID = invalid
		if got, err := SourceKey("local", other); err == nil || got != "" {
			t.Fatal("invalid source accepted")
		}
	}
	alternate := sourceFile("alternate", "gallery_view", a.StartsAt)
	got, err := SelectParts([]live.RecordingFile{b, alternate, a, a}, DefaultLayout)
	if err != nil || len(got) != 2 || got[0].Source.FileID != "file-a" || got[1].Source.FileID != "file-b" {
		t.Fatalf("selected parts: %v", err)
	}
	if _, err = SelectParts([]live.RecordingFile{alternate}, DefaultLayout); !errors.Is(err, ErrNotReady) {
		t.Fatal("missing configured layout must hold")
	}
	tampered := a
	tampered.Size++
	if _, err = SelectParts([]live.RecordingFile{a, tampered}, DefaultLayout); !errors.Is(err, ErrConflict) {
		t.Fatal("contradictory source accepted")
	}
	foreign := b
	foreign.Source.OccurrenceID = "another-occurrence"
	if _, err = SelectParts([]live.RecordingFile{a, foreign}, DefaultLayout); err == nil {
		t.Fatal("mixed occurrence accepted")
	}
	oversized := a
	oversized.Size = MaximumSourceBytes + 1
	if _, err = SelectParts([]live.RecordingFile{oversized}, DefaultLayout); err == nil {
		t.Fatal("source bound ignored")
	}
	if _, err = SelectParts(make([]live.RecordingFile, MaximumParts+1), DefaultLayout); err == nil {
		t.Fatal("inventory bound ignored")
	}
}

func TestMediaMutationAndPlaybackInputBoundaries(t *testing.T) {
	visible := false
	valid := []ChangeRequest{
		{Action: "visibility", ExpectedRevision: 1, Reason: "Hide this recording", Visible: &visible},
		{Action: "retry", ExpectedRevision: 1, Reason: "Retry source transfer"},
		{Action: "recover", ExpectedRevision: 1, Reason: "Recover verified backup"},
		{Action: "remove", ExpectedRevision: 1, Reason: "Approved removal", RemedyReference: pointer("support-case-1")},
	}
	for _, c := range valid {
		if err := ValidateChange(recordingID, c); err != nil {
			t.Fatalf("valid %s: %v", c.Action, err)
		}
	}
	invalid := []ChangeRequest{
		{Action: "visibility", ExpectedRevision: 1, Reason: "Missing value"},
		{Action: "retry", ExpectedRevision: 1, Reason: "Unexpected value", Visible: &visible},
		{Action: "remove", ExpectedRevision: 1, Reason: "Missing remedy"},
		{Action: "remove", ExpectedRevision: 1, Reason: "Self replacement", RemedyReference: pointer("support-case-1"), ReplacementID: pointer(recordingID)},
		{Action: "recover", ExpectedRevision: 0, Reason: "Stale revision"},
		{Action: "publish", ExpectedRevision: 1, Reason: "Unknown action"},
		{Action: "retry", ExpectedRevision: 1, Reason: "unsafe\nreason"},
	}
	for _, c := range invalid {
		if !errors.Is(ValidateChange(recordingID, c), ErrValidation) {
			t.Fatalf("invalid %s accepted", c.Action)
		}
	}
	request := PlaybackRequest{ExpectedRevision: 1, PartID: partID, ExpectedGeneration: 1}
	if err := ValidatePlayback(request); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*PlaybackRequest){func(r *PlaybackRequest) { r.ExpectedRevision = 0 }, func(r *PlaybackRequest) { r.ExpectedGeneration = 0 }, func(r *PlaybackRequest) { r.PartID = "opaque-provider-id" }} {
		r := request
		change(&r)
		if !errors.Is(ValidatePlayback(r), ErrValidation) {
			t.Fatal("unbound playback request accepted")
		}
	}
}

func TestPlaybackTimesCapCurrentTermAndRenewShortGrants(t *testing.T) {
	for _, remaining := range []time.Duration{time.Hour, 15 * time.Minute, time.Minute, time.Second, time.Nanosecond} {
		w, err := PlaybackTimes(observed, observed.Add(remaining))
		if err != nil {
			t.Fatal(err)
		}
		if !w.IssuedAt.Equal(observed) || w.ExpiresAt.After(observed.Add(PlaybackLifetime)) || w.ExpiresAt.After(observed.Add(remaining)) || !w.ExpiresAt.After(observed) || w.RenewAfter.Before(observed) || !w.RenewAfter.Before(w.ExpiresAt) {
			t.Fatal("invalid playback lifetime")
		}
	}
	for _, expiry := range []time.Time{time.Time{}, observed, observed.Add(-time.Second)} {
		if got, err := PlaybackTimes(observed, expiry); !errors.Is(err, ErrPlayback) || got != (PlaybackWindow{}) {
			t.Fatal("expired term minted a grant")
		}
	}
}

func TestRequiredSamplesAreDeterministicAndBounded(t *testing.T) {
	want := []SampleWindow{{Beginning, 0, 2000}, {Interior, 29000, 31000}, {End, 58000, 60000}}
	got, err := SampleWindows(60000)
	if err != nil || len(got) != len(want) {
		t.Fatalf("sample policy: %v", err)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatal("sample positions changed")
		}
	}
	for _, duration := range []int64{1, 999, 2000, MaximumRecordingDuration.Milliseconds()} {
		windows, err := SampleWindows(duration)
		if err != nil || len(windows) != 3 {
			t.Fatal("valid short/long source held")
		}
		for _, w := range windows {
			if w.StartMillis < 0 || w.EndMillis > duration || w.EndMillis <= w.StartMillis {
				t.Fatal("sample escaped content")
			}
		}
	}
	for _, duration := range []int64{-1, 0, MaximumRecordingDuration.Milliseconds() + 1} {
		if got, err := SampleWindows(duration); err == nil || got != nil {
			t.Fatal("invalid sample duration accepted")
		}
	}
}

func publication() PublicationInput {
	binding := Binding{Environment: "local", RecordingID: recordingID, PartID: partID, SourceKey: objectSpec(1024).SourceKey, SourceSHA256: strings.Repeat("b", 64), Generation: 1, SourceGeneration: 1}
	asset := StreamAsset{AccountID: "stream-account", UID: strings.Repeat("c", 32), Marker: "saved-private-marker", Binding: binding, State: "ready", PctComplete: "100.00", ReadyToStream: pointer(true), SignedOnly: pointer(true), DurationSeconds: pointer(60.0), Width: pointer(320), Height: pointer(240), ObservedAt: observed}
	encoded, _ := json.Marshal(asset)
	digest := sha256.Sum256(encoded)
	input := ProbeInput{Binding: binding, AccountID: asset.AccountID, UID: asset.UID, AssetSHA256: hex.EncodeToString(digest[:]), ManifestSHA256: strings.Repeat("d", 64), SourceDurationMillis: 60000, DeliveryDurationMillis: 60000, PolicyVersion: ProbePolicyVersion}
	e := MediaEvidence{Input: input, Coverage: "sampled", VerifierVersion: "fixture-verifier-v1", ImageSHA256: strings.Repeat("e", 64)}
	for _, target := range []ProbeTarget{SourceTarget, DeliveryTarget} {
		for _, w := range []SampleWindow{{Beginning, 0, 2000}, {Interior, 29000, 31000}, {End, 58000, 60000}} {
			e.Samples = append(e.Samples, DecodedSample{Target: target, Window: w, BytesSHA256: strings.Repeat("f", 64), Video: TrackEvidence{State: TrackDecoded, Index: 0, Codec: "h264", InputSHA256: strings.Repeat("f", 64), Frames: 2, FirstFrameMillis: w.StartMillis, LastFrameMillis: w.EndMillis - 1, Width: 320, Height: 240}, Audio: TrackEvidence{State: TrackDecoded, Index: 1, Codec: "aac", InputSHA256: strings.Repeat("f", 64), Frames: 2, FirstFrameMillis: w.StartMillis, LastFrameMillis: w.EndMillis - 1, Channels: 2, SampleRate: 48000}, ObservedAt: observed})
		}
	}
	return PublicationInput{Asset: asset, ExpectedBinding: binding, ExpectedAccountID: asset.AccountID, ExpectedUID: asset.UID, ExpectedMarker: asset.Marker, SourceDurationMillis: 60000, Evidence: e, Visible: true}
}

func TestPublicationRequiresPrivateReadyBoundDecodedSamplesAndVisibility(t *testing.T) {
	if err := ValidatePublication(publication(), observed); err != nil {
		t.Fatalf("valid decoded private asset: %v", err)
	}
	cases := map[string]func(*PublicationInput){
		"hidden":                 func(p *PublicationInput) { p.Visible = false },
		"removed":                func(p *PublicationInput) { p.Removed = true },
		"public":                 func(p *PublicationInput) { p.Asset.SignedOnly = pointer(false) },
		"privacy_unknown":        func(p *PublicationInput) { p.Asset.SignedOnly = nil },
		"not_ready":              func(p *PublicationInput) { p.Asset.ReadyToStream = pointer(false) },
		"not_complete":           func(p *PublicationInput) { p.Asset.PctComplete = "99.99" },
		"wrong_state":            func(p *PublicationInput) { p.Asset.State = "inprogress" },
		"nan_duration":           func(p *PublicationInput) { p.Asset.DurationSeconds = pointer(math.NaN()) },
		"implausible_duration":   func(p *PublicationInput) { p.Asset.DurationSeconds = pointer(1.0) },
		"foreign_asset":          func(p *PublicationInput) { p.Asset.UID = strings.Repeat("a", 32) },
		"foreign_environment":    func(p *PublicationInput) { p.Asset.Binding.Environment = "production" },
		"replacement_generation": func(p *PublicationInput) { p.Asset.Binding.Generation++ },
		"wrong_manifest":         func(p *PublicationInput) { p.Evidence.Input.ManifestSHA256 = "" },
		"wrong_asset_receipt":    func(p *PublicationInput) { p.Evidence.Input.AssetSHA256 = strings.Repeat("0", 64) },
		"wrong_source":           func(p *PublicationInput) { p.Evidence.Input.Binding.SourceSHA256 = strings.Repeat("0", 64) },
		"wrong_policy":           func(p *PublicationInput) { p.Evidence.Input.PolicyVersion = "unknown-v2" },
		"full_coverage_claim":    func(p *PublicationInput) { p.Evidence.Coverage = "complete" },
		"missing_sample":         func(p *PublicationInput) { p.Evidence.Samples = p.Evidence.Samples[:5] },
		"duplicate_sample":       func(p *PublicationInput) { p.Evidence.Samples[5] = p.Evidence.Samples[4] },
		"unknown_audio":          func(p *PublicationInput) { p.Evidence.Samples[3].Audio.State = TrackUnknown },
		"missing_audio":          func(p *PublicationInput) { p.Evidence.Samples[3].Audio.State = TrackAbsent },
		"no_audio_frames":        func(p *PublicationInput) { p.Evidence.Samples[3].Audio.Frames = 0 },
		"no_video_frames":        func(p *PublicationInput) { p.Evidence.Samples[0].Video.Frames = 0 },
		"cover_art":              func(p *PublicationInput) { p.Evidence.Samples[1].Video.CoverArt = true },
		"missing_channels":       func(p *PublicationInput) { p.Evidence.Samples[0].Audio.Channels = 0 },
		"missing_rate":           func(p *PublicationInput) { p.Evidence.Samples[0].Audio.SampleRate = 0 },
		"range_not_covered":      func(p *PublicationInput) { p.Evidence.Samples[0].Window.EndMillis-- },
		"frames_outside_sample": func(p *PublicationInput) {
			p.Evidence.Samples[1].Video.FirstFrameMillis = 0
			p.Evidence.Samples[1].Video.LastFrameMillis = 1000
		},
		"missing_byte_hash": func(p *PublicationInput) { p.Evidence.Samples[0].BytesSHA256 = "" },
		"future_evidence":   func(p *PublicationInput) { p.Evidence.Samples[0].ObservedAt = observed.Add(time.Second) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			p := publication()
			change(&p)
			if err := ValidatePublication(p, observed); err == nil {
				t.Fatal("unproven asset published")
			}
		})
	}
	// No amplitude claim is required: decoded silent audio is still an audio track.
	if err := ValidatePublication(publication(), observed.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
}

func objectSpec(size int64) ObjectSpec {
	source := sourceFile("source-file", DefaultLayout, observed.Add(-time.Minute)).Source
	body, _ := json.Marshal([4]string{"local", source.AccountID, source.OccurrenceID, source.FileID})
	sum := sha256.Sum256(body)
	return ObjectSpec{Environment: "local", SourceKey: hex.EncodeToString(sum[:]), Bucket: "private-source", Key: "local/source/object", Source: source, SourceValidator: "source-etag", Generation: 1, Size: size}
}

func privateCreate() StreamCreate {
	p := publication()
	object := SourceObject{Receipt: ObjectReceipt{Object: objectSpec(1024), ETag: "object-etag", Size: 1024, ObservedAt: observed}, SHA256: p.ExpectedBinding.SourceSHA256, VerifiedAt: observed}
	return StreamCreate{Binding: p.ExpectedBinding, AccountID: p.ExpectedAccountID, OperationID: operationID, Marker: p.Asset.Marker, RequireSignedURLs: true, Source: PrivateSourceURL{URL: "https://private-source.invalid/object?signature=synthetic", Object: object, Binding: p.ExpectedBinding, AccountID: p.ExpectedAccountID, CopyOperationID: operationID, ExpiresAt: observed.Add(time.Minute)}}
}

func TestPrivateCopyRequiresVerifiedSourceAndPrivateFirstRequest(t *testing.T) {
	if err := ValidatePrivateCreate(privateCreate(), observed); err != nil {
		t.Fatalf("private request: %v", err)
	}
	for name, change := range map[string]func(*StreamCreate){
		"public":            func(c *StreamCreate) { c.RequireSignedURLs = false },
		"download":          func(c *StreamCreate) { c.AllowDownload = true },
		"expired":           func(c *StreamCreate) { c.Source.ExpiresAt = observed },
		"long_url":          func(c *StreamCreate) { c.Source.ExpiresAt = observed.Add(SourceURLLifetime + time.Second) },
		"unverified":        func(c *StreamCreate) { c.Source.Object.VerifiedAt = time.Time{} },
		"wrong_source":      func(c *StreamCreate) { c.Source.Object.SHA256 = strings.Repeat("a", 64) },
		"wrong_environment": func(c *StreamCreate) { c.Source.Object.Receipt.Object.Environment = "other" },
		"insecure_url":      func(c *StreamCreate) { c.Source.URL = "http://private-source.invalid/object" },
		"userinfo":          func(c *StreamCreate) { c.Source.URL = "https://secret@private-source.invalid/object" },
		"missing_marker":    func(c *StreamCreate) { c.Marker = "" },
		"bad_operation":     func(c *StreamCreate) { c.OperationID = "provider-id" },
	} {
		t.Run(name, func(t *testing.T) {
			c := privateCreate()
			change(&c)
			if err := ValidatePrivateCreate(c, observed); err == nil {
				t.Fatal("unsafe create accepted")
			}
		})
	}
}

func TestRetentionTracksLatestTermAndSuspendedObligation(t *testing.T) {
	first := time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC)
	second := first.AddDate(1, 0, 0)
	firstExpiry, _ := entitlements.AccessExpiresAt(first)
	secondExpiry, _ := entitlements.AccessExpiresAt(second)
	terms := []PurchaseTerm{{OrderID: recordingID, PurchaseConfirmedAt: first, ExpiresAt: firstExpiry, State: "active"}, {OrderID: partID, PurchaseConfirmedAt: second, ExpiresAt: secondExpiry, State: "suspended"}}
	r, err := RetentionFloor(observed, terms, false)
	if err != nil || r.LatestExpiry == nil || !r.LatestExpiry.Equal(secondExpiry) || !r.Owed {
		t.Fatalf("latest suspended obligation: %v", err)
	}
	r, err = RetentionFloor(secondExpiry, terms, true)
	if err != nil || r.Owed || !r.LegalHold {
		t.Fatal("expiry must preserve legal hold")
	}
	terms[1].State = "revoked"
	r, err = RetentionFloor(observed, terms, false)
	if err != nil || r.LatestExpiry == nil || !r.LatestExpiry.Equal(firstExpiry) {
		t.Fatal("revoked term changed retained term")
	}
	terms[0].ExpiresAt = terms[0].ExpiresAt.Add(time.Second)
	if _, err = RetentionFloor(observed, terms, false); err == nil {
		t.Fatal("mutable expiry accepted")
	}
	if _, err = RetentionFloor(observed, []PurchaseTerm{{OrderID: operationID, PurchaseConfirmedAt: observed.Add(time.Second), State: "active"}}, false); err == nil {
		t.Fatal("future purchase accepted")
	}
	if got, err := RetentionFloor(observed, nil, false); err != nil || got.LatestExpiry != nil || got.Owed {
		t.Fatal("empty obligation must remain distinct")
	}
}

func TestReconciliationRetainsBoundedUnresolvedSchedule(t *testing.T) {
	var last time.Time
	for attempt, delay := range []time.Duration{15 * time.Minute, time.Hour, 6 * time.Hour, 24 * time.Hour, 48 * time.Hour, 72 * time.Hour, 96 * time.Hour, 120 * time.Hour, 144 * time.Hour, 168 * time.Hour} {
		due, err := ReconcileAt(observed, attempt)
		if err != nil || due == nil || !due.Equal(observed.Add(delay)) || !due.After(last) {
			t.Fatalf("attempt %d: %v", attempt, err)
		}
		last = *due
	}
	if due, err := ReconcileAt(observed, 10); err != nil || due != nil {
		t.Fatal("exhausted reconciliation must leave unresolved, not retry forever")
	}
	if _, err := ReconcileAt(observed, -1); !errors.Is(err, ErrValidation) {
		t.Fatal("negative attempt accepted")
	}
}

func multipartInventory(t *testing.T, count int) (UploadCheckpoint, []PartReceipt, []PartPage) {
	t.Helper()
	upload := UploadCheckpoint{Object: objectSpec(int64(count) * TransferPartBytes), UploadID: "upload-1", Generation: 1}
	var retained []PartReceipt
	var pages []PartPage
	cursor := ""
	for start := 1; start <= count; start += 1000 {
		end := min(start+999, count)
		page := PartPage{Upload: upload, Cursor: cursor, Terminal: end == count}
		for number := start; number <= end; number++ {
			part := PartReceipt{Number: number, Offset: int64(number-1) * TransferPartBytes, Size: TransferPartBytes, SHA256: strings.Repeat("b", 64), ETag: fmt.Sprintf("part-%d", number)}
			retained = append(retained, part)
			page.Parts = append(page.Parts, ListedPart{Number: number, Size: part.Size, ETag: part.ETag})
		}
		if !page.Terminal {
			var err error
			page.NextCursor, err = PartCursor(upload, end)
			if err != nil {
				t.Fatal(err)
			}
		}
		cursor = page.NextCursor
		pages = append(pages, page)
	}
	return upload, retained, pages
}

func TestMultipartInventoryRequiresEveryBoundContiguousPage(t *testing.T) {
	for _, count := range []int{1, 1000, 1001, 2048} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			upload, retained, pages := multipartInventory(t, count)
			parts, err := ReconcileParts(upload, retained, pages)
			if err != nil || len(parts) != count || parts[len(parts)-1].Number != count {
				t.Fatalf("complete inventory rejected: %v", err)
			}
		})
	}
	upload, retained, pages := multipartInventory(t, 2048)
	cursor := pages[0].NextCursor
	if marker, err := ParsePartCursor(upload, cursor); err != nil || marker != 1000 {
		t.Fatal("cursor lost marker")
	}
	for _, change := range []func(*UploadCheckpoint){
		func(u *UploadCheckpoint) { u.Generation++; u.Object.Generation++ },
		func(u *UploadCheckpoint) { u.UploadID = "upload-2" },
		func(u *UploadCheckpoint) { u.Object.SourceValidator = "other-source-etag" },
		func(u *UploadCheckpoint) { u.Object = objectSpec(TransferPartBytes) },
	} {
		foreign := upload
		change(&foreign)
		if _, err := ParsePartCursor(foreign, cursor); err == nil {
			t.Fatal("foreign cursor accepted")
		}
	}
	for _, bad := range []string{"not/base64", strings.Repeat("x", 2049)} {
		if _, err := ParsePartCursor(upload, bad); err == nil {
			t.Fatal("malformed cursor accepted")
		}
	}
	if marker, err := ParsePartCursor(upload, ""); err != nil || marker != 0 {
		t.Fatal("initial cursor rejected")
	}
	for name, change := range map[string]func([]PartPage) []PartPage{
		"partial":            func(p []PartPage) []PartPage { return p[:1] },
		"missing_marker":     func(p []PartPage) []PartPage { p[0].NextCursor = ""; return p },
		"repeated_marker":    func(p []PartPage) []PartPage { p[1].NextCursor = p[0].NextCursor; return p },
		"foreign_page":       func(p []PartPage) []PartPage { p[1].Upload.Generation++; return p },
		"missing_page":       func(p []PartPage) []PartPage { return append(p[:1], p[2:]...) },
		"premature_terminal": func(p []PartPage) []PartPage { p[0].Terminal = true; p[0].NextCursor = ""; return p[:1] },
		"wrong_part":         func(p []PartPage) []PartPage { p[1].Parts[0].Number = 1000; return p },
		"wrong_size":         func(p []PartPage) []PartPage { p[2].Parts[0].Size--; return p },
		"changed_etag":       func(p []PartPage) []PartPage { p[2].Parts[0].ETag = "changed"; return p },
		"wrong_checksum":     func(p []PartPage) []PartPage { p[2].Parts[0].SHA256 = pointer(strings.Repeat("a", 64)); return p },
		"malformed_checksum": func(p []PartPage) []PartPage { p[2].Parts[0].SHA256 = pointer(""); return p },
	} {
		t.Run(name, func(t *testing.T) {
			u, r, p := multipartInventory(t, 2048)
			if got, err := ReconcileParts(u, r, change(p)); err == nil || got != nil {
				t.Fatal("incomplete inventory accepted")
			}
		})
	}
	pages[0].Parts[0].SHA256 = pointer(retained[0].SHA256)
	if _, err := ReconcileParts(upload, retained, pages); err != nil {
		t.Fatal("matching optional provider checksum rejected")
	}
	for _, change := range []func([]PartReceipt){
		func(p []PartReceipt) { p[0].SHA256 = "" },
		func(p []PartReceipt) { p[0].Offset++ },
		func(p []PartReceipt) { p[0].Number++ },
	} {
		u, r, p := multipartInventory(t, 1)
		change(r)
		if got, err := ReconcileParts(u, r, p); err == nil || got != nil {
			t.Fatal("unbound retained receipt accepted")
		}
	}
}

func pointer[T any](value T) *T { return &value }

func TestSafeRevisionsSourceGrantAndPartialFinalPart(t *testing.T) {
	request := PlaybackRequest{PartID: partID, ExpectedRevision: MaximumSafeRevision, ExpectedGeneration: MaximumSafeRevision}
	if ValidatePlayback(request) != nil {
		t.Fatal("safe integer boundary rejected")
	}
	request.ExpectedGeneration++
	if !errors.Is(ValidatePlayback(request), ErrValidation) {
		t.Fatal("unsafe generation accepted")
	}
	for action, want := range map[string]string{"visibility": OperationVisibility, "retry": OperationRetry, "recover": OperationRecover, "remove": OperationRemove} {
		if got, err := OperationKind(action); err != nil || got != want {
			t.Fatal("operation vocabulary changed")
		}
	}
	for _, change := range []func(*StreamCreate){
		func(c *StreamCreate) { c.Source.CopyOperationID = partID },
		func(c *StreamCreate) { c.Source.AccountID = "foreign-account" },
		func(c *StreamCreate) { c.Source.Binding.Generation++ },
		func(c *StreamCreate) { c.Source.Object.Receipt.ETag = "" },
		func(c *StreamCreate) { c.Source.Object.Receipt.Size-- },
		func(c *StreamCreate) { c.Source.Object.Receipt.Object.Generation++ },
	} {
		c := privateCreate()
		change(&c)
		if ValidatePrivateCreate(c, observed) == nil {
			t.Fatal("foreign or unverified source grant accepted")
		}
	}
	u, retained, pages := multipartInventory(t, 1)
	u.Object.Size = 123
	pages[0].Upload = u
	retained[0].Size, pages[0].Parts[0].Size = 123, 123
	if _, err := ReconcileParts(u, retained, pages); err != nil {
		t.Fatal("short final part rejected")
	}
	u.Object.Generation++
	if _, err := ReconcileParts(u, retained, pages); err == nil {
		t.Fatal("adapter invented generation accepted")
	}
}

func TestExactObjectInspectionDoesNotInventVerification(t *testing.T) {
	object := objectSpec(1024)
	receipt := ObjectReceipt{Object: object, ETag: "immutable-object-etag", Size: 1024, ObservedAt: observed}
	inspection := ObjectInspection{Object: object, Exists: pointer(true), Receipt: &receipt, ObservedAt: observed}
	got, err := InspectObject(object, inspection, observed)
	if err != nil || got == nil || *got != receipt {
		t.Fatal("read-only completed object not recovered")
	}
	inspection.Exists, inspection.Receipt = pointer(false), nil
	if got, err := InspectObject(object, inspection, observed); !errors.Is(err, ErrNotFound) || got != nil {
		t.Fatal("conclusive absence lost")
	}
	inspection.Exists = nil
	if got, err := InspectObject(object, inspection, observed); !errors.Is(err, ErrProviderUncertain) || got != nil {
		t.Fatal("unknown inspection treated as absent")
	}
	inspection.Exists, inspection.Receipt = pointer(true), &receipt
	receipt.Object.Generation++
	if got, err := InspectObject(object, inspection, observed); err == nil || got != nil {
		t.Fatal("foreign object adopted")
	}
}

func TestPublicationSeparatesTrackInputsAndRejectsFalseProgress(t *testing.T) {
	p := publication()
	p.Evidence.Samples[3].Audio.Index = 0
	p.Evidence.Samples[3].Audio.InputSHA256 = strings.Repeat("e", 64)
	if err := ValidatePublication(p, observed); err != nil {
		t.Fatal("separate audio input rejected")
	}
	p.Evidence.Samples[3].Audio.InputSHA256 = p.Evidence.Samples[3].Video.InputSHA256
	if ValidatePublication(p, observed) == nil {
		t.Fatal("one decoded stream counted twice")
	}
	for _, pct := range []string{"1e2", "100.", "100.001", "+100", " 100", "NaN"} {
		p := publication()
		p.Asset.PctComplete = pct
		if ValidatePublication(p, observed) == nil {
			t.Fatal("nonexact completion accepted")
		}
	}
}

func workFixture(stage Stage) Work {
	c := privateCreate()
	e := EncodingWork{Binding: c.Binding, Source: c.Source.Object, AccountID: c.AccountID, Marker: c.Marker, VisibilityRevision: 1}
	w := Work{TaskID: "10000000-0000-4000-8000-000000000006", OperationID: operationID, MutationOperationID: operationID, ClassID: "10000000-0000-4000-8000-000000000004", BatchID: "10000000-0000-4000-8000-000000000005", ClassRevision: 1, Revision: 1, Authority: live.Authority{AccountID: recordingID, Issuer: "https://identity.invalid", Subject: "synthetic-subject"}, CheckedAt: observed, Stage: stage}
	switch stage {
	case StageDiscovery:
		w.Discovery = &DiscoveryWork{Environment: "local", AccountID: "zoom-account", OwnerID: "owner", MeetingID: "123456789", OccurrenceID: "occurrence+/=", Window: live.RecordingWindow{From: observed.Add(-24 * time.Hour), Until: observed}, LayoutPolicy: DefaultLayout}
	case StageTransfer:
		w.Transfer = &TransferWork{RecordingID: recordingID, PartID: partID, File: sourceFile("source-file", DefaultLayout, observed.Add(-time.Minute)), Object: objectSpec(1024), Step: TransferBegin}
	case StageVerification:
		bytesHash := sha256.Sum256(make([]byte, 1024))
		parts := []PartReceipt{{Number: 1, Offset: 0, Size: 1024, SHA256: hex.EncodeToString(bytesHash[:]), ETag: "part-1"}}
		manifest, _ := PartManifestDigest(objectSpec(1024), parts)
		w.Verification = &VerificationWork{RecordingID: recordingID, PartID: partID, Object: c.Source.Object.Receipt, Parts: parts, ManifestSHA256: manifest}
	case StageEncoding:
		w.Encoding = &e
	case StageReconciliation:
		w.Dispatched, w.Reconciliation = true, true
		w.Reconcile = &ReconciliationWork{Encoding: e, Lookup: StreamLookup{AccountID: e.AccountID, Marker: e.Marker, From: observed.Add(-time.Hour), Until: observed}}
	case StageProbe:
		p := publication()
		w.Probe = &ProbeWork{Source: c.Source.Object, Asset: p.Asset, Input: p.Evidence.Input, VisibilityRevision: 1}
	case StageRetention:
		w.Retention = &RetentionWork{Anchor: RetentionAnchor{ID: recordingID, BatchID: w.BatchID, SourceKey: c.Binding.SourceKey, Generation: 1, HoldRevision: 1, ObligationRevision: 1, State: DeletionApproved}, Plan: DeletionPlan{OperationID: operationID, AnchorID: recordingID, EvidenceSHA256: strings.Repeat("a", 64), ExpectedGeneration: 1, ExpectedHoldRevision: 1, ExpectedObligationRevision: 1, ApprovedBy: w.Authority, ApprovedAt: observed}, Target: DeletionTarget{Kind: DeleteStreamAsset, Binding: c.Binding, AccountID: c.AccountID, UID: strings.Repeat("c", 32)}, ObligationsSHA256: strings.Repeat("b", 64), HoldsSHA256: strings.Repeat("d", 64)}
		anchor := w.Retention.Anchor
		w.CurrentRetention = &anchor
	}
	w.RequestSHA256, _ = WorkRequestDigest(w)
	return w
}

func readbackFixture(w Work) ReadbackCheckpoint {
	h := sha256.New()
	_, _ = h.Write(make([]byte, 1024))
	state, _ := h.(encoding.BinaryMarshaler).MarshalBinary()
	sum := sha256.Sum256(state)
	return ReadbackCheckpoint{Object: w.Verification.Object, ManifestSHA256: w.Verification.ManifestSHA256, VerifiedOffset: 1024, StateFormat: ReadbackStateFormat, SHA256State: state, StateSHA256: hex.EncodeToString(sum[:]), PrefixSHA256: hex.EncodeToString(h.Sum(nil)), ObservedAt: observed}
}

func resultFixture(w Work) Result {
	r := Result{TaskID: w.TaskID, OperationID: w.OperationID, MutationOperationID: w.MutationOperationID, RequestSHA256: w.RequestSHA256, Stage: w.Stage, Outcome: OutcomeObserved, ObservedAt: observed}
	switch w.Stage {
	case StageDiscovery:
		r.Discovery = &live.RecordingPage{Files: []live.RecordingFile{sourceFile("source-file", DefaultLayout, observed.Add(-time.Minute))}, Terminal: true, Total: pointer(1), ObservedAt: observed}
	case StageTransfer:
		r.Transfer = &TransferCheckpoint{TaskID: w.TaskID, OperationID: w.OperationID, Object: w.Transfer.Object, Step: TransferBegin, Upload: UploadCheckpoint{Object: w.Transfer.Object, Generation: 1, UploadID: "upload-1"}, ObservedAt: observed}
	case StageVerification:
		cp := readbackFixture(w)
		r.Verification = &VerificationResult{Source: SourceObject{Receipt: w.Verification.Object, SHA256: cp.PrefixSHA256, VerifiedAt: observed}, Checkpoint: cp}
	case StageEncoding:
		p := publication()
		r.Asset = &p.Asset
	case StageReconciliation:
		p := publication()
		r.Reconcile = &ReconciliationResult{Search: &StreamPage{Assets: []StreamAsset{p.Asset}, Complete: true, Total: pointer(1), ObservedAt: observed}}
	case StageProbe:
		p := publication()
		r.Probe = &p.Evidence
	case StageRetention:
		r.Retention = &DeletionObservation{Target: w.Retention.Target, Exists: pointer(false), ObservedAt: observed}
	}
	return r
}

func TestWorkAndResultRequireOneExactBoundStage(t *testing.T) {
	stages := []Stage{StageDiscovery, StageTransfer, StageVerification, StageEncoding, StageReconciliation, StageProbe, StageRetention}
	for _, stage := range stages {
		t.Run(string(stage), func(t *testing.T) {
			w := workFixture(stage)
			if stage == StageRetention {
				w.Dispatched = true
				w.CurrentRetention.State = DeletionClaimed
				w.CurrentRetention.ClaimOperationID = pointer(operationID)
				w.CurrentRetention.ClaimedAt = pointer(observed)
			}
			if err := ValidateWork(w, observed); err != nil {
				t.Fatalf("valid work: %v", err)
			}
			r := resultFixture(w)
			if err := ValidateResult(w, r, observed); err != nil {
				t.Fatalf("valid result: %v", err)
			}
			r.MutationOperationID = partID
			if ValidateResult(w, r, observed) == nil {
				t.Fatal("foreign mutation result accepted")
			}
			w.RequestSHA256 = strings.Repeat("0", 64)
			if ValidateWork(w, observed) == nil {
				t.Fatal("unbound task accepted")
			}
		})
	}
	for _, change := range []func(*Work){
		func(w *Work) { w.Stage = Stage("unknown") },
		func(w *Work) { w.Encoding = nil },
		func(w *Work) { w.Transfer = workFixture(StageTransfer).Transfer },
		func(w *Work) { w.Revision = MaximumSafeRevision + 1 },
		func(w *Work) { w.Encoding.Source.Receipt.Object.Generation++ },
	} {
		w := workFixture(StageEncoding)
		change(&w)
		w.RequestSHA256, _ = WorkRequestDigest(w)
		if ValidateWork(w, observed) == nil {
			t.Fatal("invalid discriminated work accepted")
		}
	}
	w := workFixture(StageEncoding)
	r := resultFixture(w)
	r.Transfer = resultFixture(workFixture(StageTransfer)).Transfer
	if ValidateResult(w, r, observed) == nil {
		t.Fatal("multiple result branches accepted")
	}
	r = resultFixture(w)
	r.Outcome = OutcomeUnknown
	if ValidateResult(w, r, observed) == nil {
		t.Fatal("unknown result carrying success evidence accepted")
	}
	r.Asset, r.ReasonCode = nil, "provider_outcome_unknown"
	if ValidateResult(w, r, observed) != nil {
		t.Fatal("bound unknown outcome rejected")
	}
}

func TestDispatchAndLateHoldNeverGrantAnotherMutation(t *testing.T) {
	w := workFixture(StageEncoding)
	claimed := w
	claimed.Dispatched = true
	if ValidateDispatch(w, Dispatch{Work: claimed, Claimed: true}, observed) != nil {
		t.Fatal("initial bound claim rejected")
	}
	if ValidateDispatch(claimed, Dispatch{Work: claimed, Claimed: true}, observed) == nil {
		t.Fatal("already dispatched work gained another permission")
	}
	w = workFixture(StageReconciliation)
	if ValidateDispatch(w, Dispatch{Work: w, Claimed: true}, observed) == nil {
		t.Fatal("read-only reconciliation gained mutation")
	}
	r := workFixture(StageRetention)
	r.Dispatched, r.Reconciliation = true, true
	r.CurrentRetention.State = DeletionUnknown
	r.CurrentRetention.ClaimOperationID = pointer(operationID)
	r.CurrentRetention.ClaimedAt = pointer(observed)
	r.CurrentRetention.HoldRevision++
	if ValidateWork(r, observed) != nil {
		t.Fatal("late hold erased original unknown operation")
	}
	if ValidateDispatch(r, Dispatch{Work: r, Claimed: true}, observed) == nil {
		t.Fatal("late hold allowed repeat deletion")
	}
	r.Reconciliation, r.Dispatched = false, false
	r.CurrentRetention.State, r.CurrentRetention.ClaimOperationID = DeletionApproved, nil
	r.CurrentRetention.ClaimedAt = nil
	if ValidateWork(r, observed) == nil {
		t.Fatal("changed hold did not invalidate undispatched plan")
	}
}

func TestReadbackCheckpointPinsStateOffsetManifestAndObject(t *testing.T) {
	w := workFixture(StageVerification)
	cp := readbackFixture(w)
	if ValidateReadback(w.Verification.Object, w.Verification.ManifestSHA256, cp, observed) != nil {
		t.Fatal("real standard-library hash state rejected")
	}
	for _, change := range []func(*ReadbackCheckpoint){
		func(c *ReadbackCheckpoint) { c.Object.ETag = "changed" },
		func(c *ReadbackCheckpoint) { c.Object.Object.Generation++ },
		func(c *ReadbackCheckpoint) { c.ManifestSHA256 = strings.Repeat("f", 64) },
		func(c *ReadbackCheckpoint) { c.VerifiedOffset-- },
		func(c *ReadbackCheckpoint) { c.StateFormat = "unknown" },
		func(c *ReadbackCheckpoint) { c.StateSHA256 = strings.Repeat("0", 64) },
		func(c *ReadbackCheckpoint) { c.PrefixSHA256 = strings.Repeat("0", 64) },
		func(c *ReadbackCheckpoint) {
			c.SHA256State[107]++
			sum := sha256.Sum256(c.SHA256State)
			c.StateSHA256 = hex.EncodeToString(sum[:])
		},
	} {
		c := readbackFixture(w)
		change(&c)
		if ValidateReadback(w.Verification.Object, w.Verification.ManifestSHA256, c, observed) == nil {
			t.Fatal("changed checkpoint accepted")
		}
	}
	r := resultFixture(w)
	r.Verification.Source.SHA256 = strings.Repeat("0", 64)
	if ValidateResult(w, r, observed) == nil {
		t.Fatal("partial/mismatched readback promoted source")
	}
}

func TestRecoveryKeepsSourceGenerationAndOriginalRetentionRequest(t *testing.T) {
	c := privateCreate()
	c.Binding.Generation = 2
	c.Source.Binding = c.Binding
	if err := ValidatePrivateCreate(c, observed); err != nil {
		t.Fatalf("replacement with original verified source: %v", err)
	}
	c.Source.Binding.SourceGeneration++
	if ValidatePrivateCreate(c, observed) == nil {
		t.Fatal("foreign source generation accepted")
	}
	w := workFixture(StageRetention)
	claimed := w
	a := *w.CurrentRetention
	a.State, a.ClaimOperationID = DeletionClaimed, pointer(operationID)
	a.ClaimedAt = pointer(observed)
	claimed.CurrentRetention, claimed.Dispatched = &a, true
	if err := ValidateDispatch(w, Dispatch{Work: claimed, Claimed: true}, observed); err != nil {
		t.Fatalf("guarded deletion claim: %v", err)
	}
	a.HoldRevision++
	if ValidateDispatch(w, Dispatch{Work: claimed, Claimed: true}, observed) == nil {
		t.Fatal("late hold became new permission")
	}
	claimed.Reconciliation = true
	if err := ValidateWork(claimed, observed); err != nil {
		t.Fatalf("original request retained after late hold: %v", err)
	}
	hash, _ := WorkRequestDigest(claimed)
	if hash != w.RequestSHA256 {
		t.Fatal("current claim rewrote original request")
	}
	v := workFixture(StageVerification)
	cp := readbackFixture(v)
	v.Verification.Checkpoint = &cp
	if err := ValidateWork(v, observed); err != nil {
		t.Fatalf("resumed hash state changed request: %v", err)
	}
}

func TestTransferPartAndCompleteRequireExactRetainedProgress(t *testing.T) {
	for _, step := range []TransferStep{TransferPart, TransferComplete} {
		w := workFixture(StageTransfer)
		w.Transfer.Step = step
		u := UploadCheckpoint{Object: w.Transfer.Object, Generation: 1, UploadID: "upload-1"}
		w.Transfer.Upload = &u
		part := PartReceipt{Number: 1, Offset: 0, Size: 1024, SHA256: strings.Repeat("b", 64), ETag: "part-1"}
		if step == TransferPart {
			w.Transfer.PartNumber = 1
		} else {
			w.Transfer.RetainedParts = []PartReceipt{part}
		}
		w.RequestSHA256, _ = WorkRequestDigest(w)
		cp := TransferCheckpoint{TaskID: w.TaskID, OperationID: w.OperationID, Object: u.Object, Step: step, Upload: u, ObservedAt: observed}
		if step == TransferPart {
			cp.Part = &part
		} else {
			cp.Completed = &ObjectReceipt{Object: u.Object, ETag: "whole-etag", Size: 1024, ObservedAt: observed}
			cp.ManifestSHA256, _ = PartManifestDigest(u.Object, w.Transfer.RetainedParts)
		}
		if err := ValidateCheckpoint(w, cp, observed); err != nil {
			t.Fatalf("%s checkpoint: %v", step, err)
		}
		cp.Upload.UploadID = "foreign"
		if ValidateCheckpoint(w, cp, observed) == nil {
			t.Fatal("foreign upload checkpoint accepted")
		}
	}
	w := workFixture(StageTransfer)
	w.Dispatched, w.Reconciliation = true, true
	if ValidateDispatch(w, Dispatch{Work: w, Claimed: true}, observed) == nil {
		t.Fatal("unknown Begin became new mutation")
	}
	r := Result{TaskID: w.TaskID, OperationID: w.OperationID, MutationOperationID: w.MutationOperationID, RequestSHA256: w.RequestSHA256, Stage: w.Stage, Outcome: OutcomeUnknown, ReasonCode: "upload_unknown", ObservedAt: observed}
	if ValidateResult(w, r, observed) != nil {
		t.Fatal("unknown Begin cannot remain unresolved")
	}
}

func TestCapacityHoldNeedsBoundNumericEvidence(t *testing.T) {
	w := workFixture(StageEncoding)
	r := Result{TaskID: w.TaskID, OperationID: w.OperationID, MutationOperationID: w.MutationOperationID, RequestSHA256: w.RequestSHA256, Stage: w.Stage, Outcome: OutcomeHeld, ReasonCode: "capacity_blocked", ObservedAt: observed}
	if ValidateResult(w, r, observed) == nil {
		t.Fatal("status-only capacity assertion accepted")
	}
	c := CapacityEvidence{AccountID: w.Encoding.AccountID, Environment: w.Encoding.Binding.Environment, CopyOperationID: w.MutationOperationID, ObservationSHA256: strings.Repeat("a", 64), Resource: "storage_bytes", Limit: 100, Used: 90, Required: 11, ObservedAt: observed}
	r.Capacity = &c
	if ValidateResult(w, r, observed) != nil {
		t.Fatal("bound shortage evidence rejected")
	}
	c.Required = 10
	if ValidateResult(w, r, observed) == nil {
		t.Fatal("available capacity called blocked")
	}
	c.Required, c.AccountID = 11, "foreign"
	if ValidateResult(w, r, observed) == nil {
		t.Fatal("foreign capacity evidence accepted")
	}
}

func TestCappedStreamInventoryCannotClaimCompleteness(t *testing.T) {
	w := workFixture(StageReconciliation)
	r := resultFixture(w)
	asset := r.Reconcile.Search.Assets[0]
	r.Reconcile.Search.Assets = make([]StreamAsset, 1000)
	for i := range r.Reconcile.Search.Assets {
		a := asset
		a.UID = fmt.Sprintf("%032x", i+1)
		r.Reconcile.Search.Assets[i] = a
	}
	r.Reconcile.Search.Total = pointer(1000)
	r.Reconcile.Search.Complete = false
	if err := ValidateResult(w, r, observed); err != nil {
		t.Fatalf("bounded incomplete observation: %v", err)
	}
	r.Reconcile.Search.Complete = true
	if ValidateResult(w, r, observed) == nil {
		t.Fatal("capped list claimed completeness")
	}
}

func deletionAttemptFixture(kind DeletionKind) (Work, Result, time.Time) {
	w := workFixture(StageRetention)
	w.Retention.Plan.ApprovedAt = observed.Add(-time.Minute)
	w.CheckedAt = observed.Add(3 * time.Second)
	w.Dispatched = true
	w.CurrentRetention.State = DeletionClaimed
	w.CurrentRetention.ClaimOperationID = pointer(operationID)
	w.CurrentRetention.ClaimedAt = pointer(observed)
	if kind == DeleteSourceObject {
		source := privateCreate().Source.Object
		source.Receipt.ObservedAt = observed.Add(-3 * time.Minute)
		source.VerifiedAt = observed.Add(-2 * time.Minute)
		w.Retention.Target.Kind, w.Retention.Target.Source = kind, &source
		w.Retention.Target.AccountID, w.Retention.Target.UID = "", ""
	}
	w.RequestSHA256, _ = WorkRequestDigest(w)
	r := resultFixture(w)
	r.ObservedAt = observed.Add(4 * time.Second)
	r.Retention.ObservedAt = observed.Add(time.Second)
	return w, r, r.ObservedAt
}

func TestDeletionReadbackUsesOriginalAttempt(t *testing.T) {
	for _, kind := range []DeletionKind{DeleteStreamAsset, DeleteSourceObject} {
		t.Run(string(kind), func(t *testing.T) {
			w, r, now := deletionAttemptFixture(kind)
			if err := ValidateResult(w, r, now); err != nil {
				t.Fatalf("current readback before final authority reload: %v", err)
			}
			r.Retention.ObservedAt = *w.CurrentRetention.ClaimedAt
			if err := ValidateResult(w, r, now); err != nil {
				t.Fatalf("exact claim boundary: %v", err)
			}
			for name, earlier := range map[string]time.Time{
				"before_approval":            w.Retention.Plan.ApprovedAt.Add(-time.Nanosecond),
				"before_claim":               w.CurrentRetention.ClaimedAt.Add(-time.Nanosecond),
				"before_source_verification": observed.Add(-2*time.Minute - time.Nanosecond),
			} {
				t.Run(name, func(t *testing.T) {
					w, r, now := deletionAttemptFixture(kind)
					r.Retention.ObservedAt = earlier
					if err := ValidateResult(w, r, now); err == nil {
						t.Fatal("fresh wrapper settled stale deletion absence")
					}
					if !r.Retention.ObservedAt.Equal(earlier) {
						t.Fatal("readback observation was restamped")
					}
				})
			}
			w, r, _ = deletionAttemptFixture(kind)
			w.Reconciliation = true
			w.CurrentRetention.State = DeletionUnknown
			w.CurrentRetention.HoldRevision++
			w.CheckedAt = observed.Add(24 * time.Hour)
			r.ObservedAt = w.CheckedAt.Add(time.Second)
			actualObservation := r.Retention.ObservedAt
			if err := ValidateResult(w, r, r.ObservedAt); err != nil {
				t.Fatalf("original attempt reconciliation: %v", err)
			}
			if !r.Retention.ObservedAt.Equal(actualObservation) {
				t.Fatal("reconciliation rewrote observation")
			}
			r.Retention.ObservedAt = w.CheckedAt.Add(500 * time.Millisecond)
			if err := ValidateResult(w, r, r.ObservedAt); err != nil {
				t.Fatalf("new readback for original unknown attempt: %v", err)
			}
			if ValidateDispatch(w, Dispatch{Work: w, Claimed: true}, r.ObservedAt) == nil {
				t.Fatal("unknown deletion gained another dispatch")
			}
		})
	}
}

func TestDeletionClaimBoundaryCannotMove(t *testing.T) {
	w := workFixture(StageRetention)
	w.Retention.Plan.ApprovedAt = observed.Add(-time.Minute)
	w.RequestSHA256, _ = WorkRequestDigest(w)
	claimed := w
	a := *w.CurrentRetention
	a.State, a.ClaimOperationID = DeletionClaimed, pointer(operationID)
	a.ClaimedAt = pointer(observed.Add(-time.Nanosecond))
	claimed.CurrentRetention, claimed.Dispatched = &a, true
	if ValidateWork(claimed, observed) != nil {
		t.Fatal("old retained claim is not structurally valid")
	}
	if ValidateDispatch(w, Dispatch{Work: claimed, Claimed: true}, observed) == nil {
		t.Fatal("new permission used a claim preceding current authorization")
	}
	for name, change := range map[string]func(*Work){
		"missing": func(w *Work) { w.CurrentRetention.ClaimedAt = nil },
		"zero":    func(w *Work) { w.CurrentRetention.ClaimedAt = pointer(time.Time{}) },
		"future":  func(w *Work) { w.CurrentRetention.ClaimedAt = pointer(observed.Add(time.Hour)) },
		"before_approval": func(w *Work) {
			w.CurrentRetention.ClaimedAt = pointer(w.Retention.Plan.ApprovedAt.Add(-time.Nanosecond))
		},
		"before_source_verification": func(w *Work) { w.Retention.Target.Source.VerifiedAt = observed.Add(2 * time.Second) },
		"undispatched": func(w *Work) {
			w.Dispatched = false
			w.CurrentRetention.State = DeletionApproved
			w.CurrentRetention.ClaimOperationID = nil
			w.CurrentRetention.ClaimedAt = nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, r, now := deletionAttemptFixture(DeleteSourceObject)
			change(&w)
			w.RequestSHA256, _ = WorkRequestDigest(w)
			r.RequestSHA256 = w.RequestSHA256
			if ValidateResult(w, r, now) == nil {
				t.Fatal("absence accepted without valid original claim boundary")
			}
		})
	}
}

func TestDeletionFixPreservesImmutableSourceCheckpointReplay(t *testing.T) {
	w := workFixture(StageVerification)
	r := resultFixture(w)
	w.CheckedAt = observed.Add(time.Hour)
	r.ObservedAt = w.CheckedAt.Add(time.Second)
	if err := ValidateResult(w, r, r.ObservedAt); err != nil {
		t.Fatalf("historical verified source/hash checkpoint replay: %v", err)
	}
	if !r.Verification.Source.VerifiedAt.Equal(observed) || !r.Verification.Checkpoint.ObservedAt.Equal(observed) {
		t.Fatal("immutable source/checkpoint observation changed")
	}
}
