package attendance

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
)

func finalChangeSelectionFixture(t *testing.T) FinalChangeSelection {
	t.Helper()
	source, pages, now := reconcileFixture(t, 54*time.Minute)
	values := ReconcileSource(source, pages, now)
	if len(values) != 1 || !values[0].Final || values[0].Result.Status != Present {
		t.Fatal("original report prerequisite", values)
	}
	evaluation := values[0]
	raw, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	ref := FinalAttendanceRef{EvaluationID: uuid.NewString(), Revision: 1, EvaluationSHA256: live.AttendanceDigest([]byte("evaluation")), BatchID: source.Class.BatchID, LogicalClassID: source.Class.LogicalClassID, ClassID: source.Class.ClassID, EnrollmentID: source.Enrollments[0].EnrollmentID, StudentID: source.Enrollments[0].StudentID, ClassRevision: source.Class.ClassRevision, Status: evaluation.Result.Status, AttendedMS: evaluation.Result.AttendedMS, TeachingMS: evaluation.Result.TeachingMS, RequiredMS: evaluation.RequiredMS, PolicyVersion: PolicyVersion, SourceManifestSHA256: live.AttendanceDigest(raw), Journal: testRef()}
	event := FinalChangeEvent{Version: 1, ID: uuid.NewString(), EvaluationID: ref.EvaluationID, BatchID: ref.BatchID, LogicalClassID: ref.LogicalClassID, EnrollmentID: ref.EnrollmentID, StudentID: ref.StudentID, Revision: ref.Revision, SourceManifestSHA256: ref.SourceManifestSHA256}
	return FinalChangeSelection{Change: ConfirmedFinalChange{Event: event, Journal: ref.Journal}, Historical: ref, HistoricalFinal: true, Current: ref, CurrentFinal: true, Head: HeadFence{EnrollmentID: ref.EnrollmentID, EvaluationID: ref.EvaluationID, EvaluationSHA256: ref.EvaluationSHA256, Revision: ref.Revision}}
}

func correctedFinalChange(s FinalChangeSelection) FinalChangeSelection {
	s.Current.EvaluationID = uuid.NewString()
	s.Current.EvaluationSHA256 = live.AttendanceDigest([]byte("corrected evaluation"))
	s.Current.SourceManifestSHA256 = live.AttendanceDigest([]byte("corrected source"))
	s.Current.Revision++
	s.Current.ReviewRevision++
	s.Current.CorrectionRevision++
	s.Current.Journal = testRef()
	s.Head = HeadFence{EnrollmentID: s.Current.EnrollmentID, EvaluationID: s.Current.EvaluationID, EvaluationSHA256: s.Current.EvaluationSHA256, Revision: s.Current.Revision, ReviewRevision: s.Current.ReviewRevision}
	return s
}

func TestFinalChangeSelectionRetainsHistoryAcrossCorrections(t *testing.T) {
	original := finalChangeSelectionFixture(t)
	corrected := correctedFinalChange(original)
	pending := corrected
	pending.Head.ReviewRevision++
	pending.Head.PendingReview = true
	provisional := corrected
	provisional.CurrentFinal = false
	provisional.Current.Status = PendingReview
	provisional.Head.PendingReview = true
	for _, selected := range []FinalChangeSelection{original, corrected, pending, provisional} {
		if err := selected.Validate(); err != nil {
			t.Fatal("valid original/current association", err)
		}
		if selected.Change != original.Change || selected.Historical != original.Historical {
			t.Fatal("selection rewrote historical evidence")
		}
	}
	oldProvisional := original
	oldProvisional.HistoricalFinal, oldProvisional.CurrentFinal = false, false
	oldProvisional.Historical.Status, oldProvisional.Current.Status = PendingReview, PendingReview
	oldProvisional.Change.Event.PendingReview, oldProvisional.Head.PendingReview = true, true
	if err := oldProvisional.Validate(); err != nil {
		t.Fatal("provisional event association", err)
	}
}

func TestFinalChangeSelectionRefusesSubstitution(t *testing.T) {
	for name, alter := range map[string]func(*FinalChangeSelection){
		"event identity":   func(s *FinalChangeSelection) { s.Change.Event.EvaluationID = uuid.NewString() },
		"event receipt":    func(s *FinalChangeSelection) { s.Change.Journal = testRef() },
		"event review":     func(s *FinalChangeSelection) { s.Change.Event.ReviewRevision++ },
		"event correction": func(s *FinalChangeSelection) { s.Change.Event.CorrectionRevision++ },
		"event source": func(s *FinalChangeSelection) {
			s.Change.Event.SourceManifestSHA256 = live.AttendanceDigest([]byte("foreign"))
		},
		"foreign batch":         func(s *FinalChangeSelection) { s.Current.BatchID = uuid.NewString() },
		"foreign learner":       func(s *FinalChangeSelection) { s.Current.StudentID = uuid.NewString() },
		"foreign enrollment":    func(s *FinalChangeSelection) { s.Current.EnrollmentID = uuid.NewString() },
		"foreign logical class": func(s *FinalChangeSelection) { s.Current.LogicalClassID = uuid.NewString() },
		"head evaluation":       func(s *FinalChangeSelection) { s.Head.EvaluationID = uuid.NewString() },
		"head digest":           func(s *FinalChangeSelection) { s.Head.EvaluationSHA256 = live.AttendanceDigest([]byte("foreign")) },
		"head revision":         func(s *FinalChangeSelection) { s.Head.Revision++ },
		"head review rollback":  func(s *FinalChangeSelection) { s.Head.ReviewRevision-- },
		"unmarked new review":   func(s *FinalChangeSelection) { s.Head.ReviewRevision++ },
		"unmarked provisional":  func(s *FinalChangeSelection) { s.CurrentFinal = false },
		"same revision another identity": func(s *FinalChangeSelection) {
			s.Current.Revision = s.Historical.Revision
			s.Head.Revision = s.Current.Revision
		},
		"same identity changed evidence": func(s *FinalChangeSelection) {
			s.Current.EvaluationID = s.Historical.EvaluationID
			s.Head.EvaluationID = s.Current.EvaluationID
		},
		"final pending status":     func(s *FinalChangeSelection) { s.Current.Status = PendingReview },
		"negative duration":        func(s *FinalChangeSelection) { s.Current.AttendedMS = -1 },
		"excess duration":          func(s *FinalChangeSelection) { s.Current.AttendedMS = s.Current.TeachingMS + 1 },
		"unknown policy":           func(s *FinalChangeSelection) { s.Current.PolicyVersion = "other" },
		"unsafe revision":          func(s *FinalChangeSelection) { s.Current.Revision = 1 << 53; s.Head.Revision = s.Current.Revision },
		"invalid original receipt": func(s *FinalChangeSelection) { s.Current.Journal.ReceiptSHA256 = "missing" },
	} {
		t.Run(name, func(t *testing.T) {
			good := correctedFinalChange(finalChangeSelectionFixture(t))
			bad := good
			alter(&bad)
			if bad.Validate() == nil {
				t.Fatal("substitution accepted")
			}
			if err := good.Validate(); err != nil {
				t.Fatal("restored exact association", err)
			}
		})
	}
}
