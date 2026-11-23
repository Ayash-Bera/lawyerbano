package attendance

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

func TestTeachingCorrectionRetainsOriginalAndClipsToRunning(t *testing.T) {
	s, pages, now := reconcileFixture(t, 54*time.Minute)
	original, _ := json.Marshal(s.Teaching)
	start, _ := NormalizeTimestamp(s.Teaching[0].Timestamp)
	s.Teaching = s.Teaching[:1]
	s.Corrections = []CorrectionSource{{EnrollmentID: s.Enrollments[0].EnrollmentID, Change: CorrectionChange{Kind: "teaching", Teaching: []Interval{{start - 60000, start + 120*60000 + 60000}}}, Source: s.Class.Schedule, Journal: testRef()}}
	got := ReconcileSource(s, pages, now)
	if len(got) != 1 || !got[0].Final || got[0].Result.Status != Present || got[0].Result.TeachingMS != 120*60000 {
		t.Fatalf("clipped correction: %+v", got)
	}
	retained, _ := json.Marshal(s.Teaching)
	var prefix []TeachingSource
	if err := json.Unmarshal(original, &prefix); err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(prefix[:1])
	if !bytes.Equal(retained, want) {
		t.Fatal("original teaching changed")
	}
	for _, kind := range []string{"missing_receipt", "unknown_kind", "invalid_boundary", "foreign_enrollment", "foreign_receipt"} {
		t.Run(kind, func(t *testing.T) {
			copy := s
			copy.Corrections = append([]CorrectionSource{}, s.Corrections...)
			switch kind {
			case "missing_receipt":
				copy.Corrections[0].Journal = JournalRef{}
			case "unknown_kind":
				copy.Corrections[0].Change.Kind = "mark_present"
			case "invalid_boundary":
				copy.Corrections[0].Change.Teaching = []Interval{{start, start}}
			case "foreign_enrollment":
				copy.Corrections[0].EnrollmentID = testRef().OperationID
			case "foreign_receipt":
				copy.Corrections[0].Source = testRef()
			}
			reviewStatus(t, copy, pages, now, PendingReview)
		})
	}
}

func TestParticipantCorrectionPreservesRawConflicts(t *testing.T) {
	for _, kind := range []string{"missing_registration", "known_foreign_registration", "contradictory_duplicate", "unmapped_event", "mapped_event", "wrong_event"} {
		t.Run(kind, func(t *testing.T) {
			s, pages, now := reconcileFixture(t, 54*time.Minute)
			row := pages[0].Rows[0]
			row.RegistrantID = ""
			rows := []live.AttendanceReportRow{row, pages[0].Rows[1]}
			want := Present
			switch kind {
			case "known_foreign_registration":
				rows[0].RegistrantID = "foreign"
				want = PendingReview
			case "contradictory_duplicate":
				other := row
				other.LeaveTime = "2030-02-03T10:27:00Z"
				rows = append(rows, other)
				want = PendingReview
			case "unmapped_event", "mapped_event", "wrong_event":
				joined, _ := time.Parse(time.RFC3339Nano, row.JoinTime)
				left, _ := time.Parse(time.RFC3339Nano, row.LeaveTime)
				addReviewConnection(&s, pages[0].Rows[0], joined, left)
				s.Connections = nil
				if kind != "mapped_event" {
					want = PendingReview
				}
			}
			pages = bindTestRows(t, &s, rows)
			original := append([]byte{}, pages[0].Raw...)
			target := RowBindingCorrection{Page: 1, Row: 0}
			if kind == "mapped_event" {
				for _, e := range s.Events {
					if e.Event.Participant != nil {
						target.EventReceiptIDs = append(target.EventReceiptIDs, e.Event.ReceiptID)
					}
				}
			}
			if kind == "wrong_event" {
				target.EventReceiptIDs = []string{s.Events[0].Event.ReceiptID}
			}
			s.Corrections = []CorrectionSource{{EnrollmentID: s.Enrollments[0].EnrollmentID, Change: CorrectionChange{Kind: "participant_binding", Rows: []RowBindingCorrection{target}}, Source: s.Bindings[0].Result, Journal: testRef()}}
			reviewStatus(t, s, pages, now, want)
			if !bytes.Equal(original, pages[0].Raw) || pages[0].Rows[0].RegistrantID != rows[0].RegistrantID {
				t.Fatal("original report overwritten")
			}
		})
	}
}
