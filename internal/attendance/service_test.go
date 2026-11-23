package attendance

import (
	"strings"
	"testing"
)

func TestCorrectionBodyBound(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	c := Correction{Expected: Expected{Revision: 1, SourceManifestSHA256: strings.Repeat("a", 64)}, EnrollmentID: id, Reason: "Check original identity", SourceRef: id, Change: CorrectionChange{Kind: "participant_binding"}}
	for i := 0; i < 500; i++ {
		c.Change.Rows = append(c.Change.Rows, RowBindingCorrection{Page: 1 + i/100, Row: i % 100, EventReceiptIDs: []string{id}})
	}
	if c.Change.Validate() != nil {
		t.Fatal("fixture must satisfy row and identity constraints")
	}
	if c.Validate() != ErrValidation {
		t.Fatal("oversized serialized body accepted")
	}
	c.Change.Rows = c.Change.Rows[:1]
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}
