package attachments

import (
	"strings"
	"testing"
	"time"
)

func TestUploadQuotaBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name       string
		purpose    Purpose
		count      int
		used, size int64
		allowed    bool
	}{
		{"material maximum", Material, 19, 774 << 20, 250 << 20, true},
		{"material per file", Material, 0, 0, 250<<20 + 1, false},
		{"material total", Material, 19, 774<<20 + 1, 250 << 20, false},
		{"material count", Material, 20, 0, 1, false},
		{"submission maximum", Submission, 19, 400 << 20, 100 << 20, true},
		{"submission per file", Submission, 0, 0, 100<<20 + 1, false},
		{"submission total", Submission, 19, 400<<20 + 1, 100 << 20, false},
		{"zero file", Material, 0, 0, 0, false},
		{"negative reservation", Material, 1, -1, 1, false},
		{"overflow", Material, 1, 1<<63 - 1, 1, false},
		{"unknown purpose", Purpose("recording"), 0, 0, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CheckQuota(tc.purpose, tc.count, tc.used, tc.size); (got == nil) != tc.allowed {
				t.Fatalf("allowed=%v error=%v", tc.allowed, got)
			}
		})
	}
}

func testBinding() Binding {
	return Binding{Purpose: Material, OwnerID: "10000000-0000-4000-8000-000000000001", BatchID: "10000000-0000-4000-8000-000000000002", MaterialID: "10000000-0000-4000-8000-000000000003"}
}

func TestReceiptCannotChangeParentOrIdentity(t *testing.T) {
	now := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	receipt := Receipt{ID: "10000000-0000-4000-8000-000000000004", UploadID: "10000000-0000-4000-8000-000000000005", Binding: testBinding(), ReceivedAt: now,
		Object: FrozenObject{Key: "frozen/10000000-0000-4000-8000-000000000005/1", ETag: "opaque", Bytes: 3, SHA256: "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"}}
	if err := receipt.ValidateFor(testBinding()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Receipt)
	}{
		{"owner", func(r *Receipt) { r.Binding.OwnerID = "10000000-0000-4000-8000-000000000009" }},
		{"batch", func(r *Receipt) { r.Binding.BatchID = "10000000-0000-4000-8000-000000000009" }},
		{"resource", func(r *Receipt) { r.Binding.MaterialID = "10000000-0000-4000-8000-000000000009" }},
		{"purpose", func(r *Receipt) { r.Binding.Purpose = Submission }},
		{"two parents", func(r *Receipt) { r.Binding.AssignmentID = r.Binding.MaterialID }},
		{"mutable staging", func(r *Receipt) { r.Object.Key = "staging/object" }},
		{"etag as digest", func(r *Receipt) { r.Object.SHA256 = "multipart-etag-4" }},
		{"no time", func(r *Receipt) { r.ReceivedAt = time.Time{} }},
		{"empty", func(r *Receipt) { r.Object.Bytes = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := receipt
			tc.change(&changed)
			if changed.ValidateFor(testBinding()) == nil {
				t.Fatal("accepted foreign or invalid receipt")
			}
		})
	}
}

func TestReleaseRequiresExactPositiveInspectionEvidence(t *testing.T) {
	now := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	object := FrozenObject{Key: "frozen/object/1", ETag: "version", Bytes: 3, SHA256: strings.Repeat("a", 64)}
	evidence := ScanEvidence{SHA256: object.SHA256, Bytes: 3, Malware: "clean", Coverage: "complete", Format: "text/plain", EngineVersion: "1.4.3", SignatureVersion: "123", SignatureUpdatedAt: now.Add(-time.Hour), ConfigVersion: "test-config", ParserPolicyVersion: "text-v1", FinishedAt: now}
	policy := ScanPolicy{ConfigVersion: "test-config", ParserPolicyVersion: "text-v1", MaxSignatureAge: 24 * time.Hour, Formats: []string{"text/plain"}}
	if got := EvaluateScan(object, evidence, policy, now); got != Released {
		t.Fatalf("complete supported content held: %s", got)
	}
	for _, tc := range []struct {
		name   string
		change func(*ScanEvidence)
		want   State
	}{
		{"generic OK", func(e *ScanEvidence) { e.Coverage = "" }, InspectionRequired},
		{"unsupported", func(e *ScanEvidence) { e.Coverage = "unsupported" }, InspectionRequired},
		{"unknown format", func(e *ScanEvidence) { e.Format = "application/unknown" }, InspectionRequired},
		{"encrypted", func(e *ScanEvidence) { e.Coverage = "encrypted" }, InspectionRequired},
		{"incomplete", func(e *ScanEvidence) { e.Coverage = "incomplete" }, InspectionRequired},
		{"wrong digest", func(e *ScanEvidence) { e.SHA256 = strings.Repeat("b", 64) }, ScanError},
		{"wrong length", func(e *ScanEvidence) { e.Bytes++ }, ScanError},
		{"stale", func(e *ScanEvidence) { e.SignatureUpdatedAt = now.Add(-24 * time.Hour) }, ScanError},
		{"future signature", func(e *ScanEvidence) { e.SignatureUpdatedAt = now.Add(time.Second) }, ScanError},
		{"unversioned parser", func(e *ScanEvidence) { e.ParserPolicyVersion = "" }, InspectionRequired},
		{"different config", func(e *ScanEvidence) { e.ConfigVersion = "other" }, InspectionRequired},
		{"no engine", func(e *ScanEvidence) { e.EngineVersion = "" }, ScanError},
		{"timeout", func(e *ScanEvidence) { e.Malware = "timeout" }, ScanError},
		{"infected", func(e *ScanEvidence) { e.Malware = "infected" }, Blocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := evidence
			tc.change(&changed)
			if got := EvaluateScan(object, changed, policy, now); got != tc.want {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}
