package certificates

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
)

func testID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }
func testJournal() attendance.JournalRef {
	return attendance.JournalRef{OperationID: testID(90), IntentSHA256: strings.Repeat("a", 64), ReceiptSHA256: strings.Repeat("b", 64), SourceEpoch: 1}
}
func acceptanceFixture(n, p int) (Enrollment, FinalizationSnapshot, []attendance.FinalAttendanceRef, attendance.CurrentFence) {
	e := Enrollment{ID: testID(1), OrderID: testID(1), StudentID: testID(2), BatchID: testID(3), CaptureSHA256: strings.Repeat("c", 64)}
	f := FinalizationSnapshot{ID: testID(4), BatchID: e.BatchID, CourseID: testID(5), Revision: 1, FinalizedAt: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC), Journal: testJournal()}
	fence := attendance.CurrentFence{BatchID: e.BatchID, CurriculumRevision: 1, VerificationEpoch: 2}
	refs := []attendance.FinalAttendanceRef{}
	for i := 0; i < n; i++ {
		c := attendance.ClassDisposition{Kind: attendance.DispositionHeld, BatchID: e.BatchID, LogicalClassID: testID(100 + i), ClassID: testID(100 + i), ClassRevision: 1, SourceManifestSHA256: strings.Repeat("d", 64), Journal: testJournal(), ReplacementClassIDs: []string{}}
		r := attendance.FinalAttendanceRef{EvaluationID: testID(1000 + i), Revision: 1, EvaluationSHA256: strings.Repeat("e", 64), BatchID: e.BatchID, LogicalClassID: c.LogicalClassID, ClassID: c.ClassID, EnrollmentID: e.ID, StudentID: e.StudentID, ClassRevision: 1, Status: attendance.Absent, TeachingMS: 100, RequiredMS: 45, PolicyVersion: EvaluatorVersion, SourceManifestSHA256: c.SourceManifestSHA256, ReviewRevision: 1, Journal: testJournal()}
		if i < p {
			r.Status = attendance.Present
			r.AttendedMS = 45
		}
		f.Classes = append(f.Classes, c)
		refs = append(refs, r)
		fence.Classes = append(fence.Classes, attendance.ClassFence{LogicalClassID: c.LogicalClassID, ClassID: c.ClassID, ClassRevision: 1, SourceManifestSHA256: c.SourceManifestSHA256, Disposition: c.Kind, Heads: []attendance.HeadFence{{EnrollmentID: e.ID, EvaluationID: r.EvaluationID, EvaluationSHA256: r.EvaluationSHA256, Revision: 1, ReviewRevision: 1}}})
	}
	f.CurriculumSHA256, _ = CurriculumHash(e.BatchID, f.Classes)
	fence.CurriculumSHA256 = f.CurriculumSHA256
	f.Fence = fence
	return e, f, refs, fence
}
func TestAcceptExactBoundaries(t *testing.T) {
	for _, n := range []int{1, 2, 3, 10, 20} {
		needed := (45*n + 99) / 100
		for _, p := range []int{needed - 1, needed} {
			t.Run(fmt.Sprintf("%d/%d", p, n), func(t *testing.T) {
				e, f, refs, fence := acceptanceFixture(n, p)
				a, err := Accept(testID(7), e, f, refs, fence)
				if err != nil {
					t.Fatal(err)
				}
				want := NotQualifying
				if p == needed {
					want = Qualifying
				}
				if a.Outcome.Status != want || a.Outcome.Required != needed {
					t.Fatalf("%+v", a.Outcome)
				}
			})
		}
	}
}
func TestAcceptRejectsCrossResourceAndCurrentMismatch(t *testing.T) {
	for _, change := range []string{"student", "batch", "enrollment", "class", "hash", "review", "extra", "count", "policy", "epoch", "curriculum"} {
		t.Run(change, func(t *testing.T) {
			e, f, refs, fence := acceptanceFixture(2, 1)
			switch change {
			case "student":
				refs[0].StudentID = testID(77)
			case "batch":
				refs[0].BatchID = testID(77)
			case "enrollment":
				refs[0].EnrollmentID = testID(77)
			case "class":
				refs[0].ClassID = testID(77)
			case "hash":
				refs[0].EvaluationSHA256 = strings.Repeat("f", 64)
			case "review":
				fence.Classes[0].Heads[0].ReviewRevision++
			case "extra":
				refs = append(refs, refs[0])
			case "count":
				refs[0].AttendedMS = 44
			case "policy":
				refs[0].PolicyVersion = "grades"
			case "epoch":
				fence.VerificationEpoch = 0
			case "curriculum":
				fence.CurriculumSHA256 = strings.Repeat("f", 64)
			}
			if _, err := Accept(testID(7), e, f, refs, fence); err == nil {
				t.Fatal("invalid reference accepted")
			}
		})
	}
}
func TestAcceptPendingReviewAndCanceled(t *testing.T) {
	e, f, refs, fence := acceptanceFixture(2, 1)
	fence.Classes[0].Heads[0].PendingReview = true
	a, err := Accept(testID(7), e, f, refs, fence)
	if err != nil || a.Outcome.Status != Pending {
		t.Fatalf("%+v %v", a, err)
	}
	fence.Classes[0].Heads[0].PendingReview = false
	f.Classes[1].Kind = attendance.DispositionCanceled
	fence.Classes[1].Disposition = attendance.DispositionCanceled
	fence.Classes[1].Heads = nil
	refs = refs[:1]
	f.CurriculumSHA256, _ = CurriculumHash(e.BatchID, f.Classes)
	fence.CurriculumSHA256 = f.CurriculumSHA256
	a, err = Accept(testID(7), e, f, refs, fence)
	if err != nil || a.Outcome.Total != 1 || a.Outcome.Status != Qualifying {
		t.Fatalf("%+v %v", a, err)
	}
	f.Classes[0].Kind = attendance.DispositionCanceled
	fence.Classes[0].Disposition = attendance.DispositionCanceled
	fence.Classes[0].Heads = nil
	f.CurriculumSHA256, _ = CurriculumHash(e.BatchID, f.Classes)
	fence.CurriculumSHA256 = f.CurriculumSHA256
	a, err = Accept(testID(7), e, f, nil, fence)
	if err != nil || a.Outcome.Total != 0 || a.Outcome.Status != NotQualifying {
		t.Fatalf("%+v %v", a, err)
	}
}
func TestPublicVerificationIsMinimal(t *testing.T) {
	b, err := json.Marshal(PublicVerification{Name: "Approved", Course: "Course", Batch: "Batch", IssuedAt: time.Now(), Status: "valid"})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if json.Unmarshal(b, &fields) != nil || len(fields) != 5 {
		t.Fatal("public field expansion")
	}
	for _, key := range []string{"name", "course", "batch", "issued_at", "status"} {
		if _, ok := fields[key]; !ok {
			t.Fatal(key)
		}
	}
}
