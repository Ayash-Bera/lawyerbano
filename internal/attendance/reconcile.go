package attendance

import (
	"encoding/json"
	"sort"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

type ClassSourceRef struct {
	BatchID, CourseID, LogicalClassID, ClassID string
	ClassRevision                              uint64
	Occurrence                                 live.AttendanceOccurrence
	Schedule, ScheduleResult                   JournalRef
	Disposition                                DispositionKind
	Cancellation                               *JournalRef
	ReplacementClassIDs                        []string
}

type EnrollmentRef struct {
	EnrollmentID, StudentID, BatchID, OrderID, CaptureID, Merchant string
	PurchasedAt                                                    time.Time
	Order, Capture                                                 JournalRef
}

type ParticipantBindingRef struct {
	EnrollmentID, StudentID, ClassID, RegistrantID string
	ClassRevision                                  uint64
	Occurrence                                     live.AttendanceOccurrence
	Request, Result                                JournalRef
}

type TeachingSource struct {
	ID, PreviousID, Action, Timestamp string
	Journal                           JournalRef
}

type EventSource struct {
	Event     live.ProviderEvent
	RawSHA256 string
	Journal   JournalRef
}

type SourceManifestV1 struct {
	Version            int
	Policy, Normalizer string
	Class              ClassSourceRef
	Enrollments        []EnrollmentRef
	Bindings           []ParticipantBindingRef
	Connections        []ConnectionBindingRef `json:",omitempty"`
	Corrections        []CorrectionSource     `json:",omitempty"`
	Teaching           []TeachingSource
	Events             []EventSource
	Scan               ReportScan
	SourceEpoch        int64
}

type Evaluation struct {
	EnrollmentID, StudentID string
	Result                  Result
	RequiredMS              int64
	Final                   bool
	Reasons                 []string
}

func ManifestDigest(source SourceManifestV1) (string, error) {
	raw, err := json.Marshal(source)
	if err != nil || len(raw) > MaxReportBytes {
		return "", ErrIncomplete
	}
	return live.AttendanceDigest(raw), nil
}

func validJournal(ref JournalRef) bool {
	return validID(ref.OperationID) && validDigest(ref.IntentSHA256) && validDigest(ref.ReceiptSHA256) && ref.SourceEpoch > 0
}

// The repository verifies original receipts and page bytes before invoking this calculation.
func ReconcileSource(source SourceManifestV1, pages []live.AttendanceReportPage, now time.Time) []Evaluation {
	issues := []string{}
	hold := func(reason string) {
		for _, old := range issues {
			if old == reason {
				return
			}
		}
		issues = append(issues, reason)
	}
	c := source.Class
	if c.Disposition != DispositionHeld && c.Disposition != DispositionCanceled {
		hold("class_disposition_unresolved")
	}
	if c.Disposition == DispositionHeld && c.Cancellation != nil {
		hold("class_disposition_conflict")
	}
	if source.Version != 1 || source.Policy != PolicyVersion || source.Normalizer != NormalizerVersion || source.SourceEpoch < 1 || !validJournal(c.Schedule) || !validJournal(c.ScheduleResult) || !validID(c.ClassID) || !validID(c.LogicalClassID) || !validID(c.BatchID) || c.ClassRevision == 0 {
		hold("source_lineage_unavailable")
	}
	seen := map[string]bool{}
	for _, e := range source.Enrollments {
		if !validID(e.EnrollmentID) || !validID(e.StudentID) || e.BatchID != c.BatchID || e.OrderID != e.EnrollmentID || e.CaptureID == "" || e.Merchant == "" || e.PurchasedAt.IsZero() || !validJournal(e.Order) || !validJournal(e.Capture) || seen[e.EnrollmentID] {
			hold("historical_purchase_unavailable")
		}
		seen[e.EnrollmentID] = true
	}
	bindings := map[string]string{}
	for _, b := range source.Bindings {
		if !seen[b.EnrollmentID] || b.ClassID != c.ClassID || b.ClassRevision != c.ClassRevision || b.Occurrence != c.Occurrence || b.RegistrantID == "" || !validJournal(b.Request) || !validJournal(b.Result) {
			hold("participant_lineage_unavailable")
			continue
		}
		matched := false
		for _, e := range source.Enrollments {
			if e.EnrollmentID == b.EnrollmentID && e.StudentID == b.StudentID {
				matched = true
			}
		}
		if !matched {
			hold("participant_lineage_unavailable")
		}
		if old, ok := bindings[b.RegistrantID]; ok && old != b.EnrollmentID {
			hold("ambiguous_identity")
		}
		bindings[b.RegistrantID] = b.EnrollmentID
	}
	canceled := c.Disposition == DispositionCanceled && c.Cancellation != nil && validJournal(*c.Cancellation)
	if c.Disposition == DispositionCanceled && !canceled {
		hold("cancellation_unavailable")
	}
	meetings := []Interval{}
	starts, ends := map[string]int64{}, map[string]int64{}
	for _, v := range source.Events {
		e := v.Event
		if !validJournal(v.Journal) || !validDigest(v.RawSHA256) || !e.Supported || e.AccountID != c.Occurrence.AccountID || e.MeetingID != c.Occurrence.MeetingID || e.OwnerID != c.Occurrence.OwnerID || e.OccurrenceID != c.Occurrence.OccurrenceID {
			hold("event_lineage_unavailable")
			continue
		}
		if e.Event == "meeting.started" || e.Event == "meeting.ended" {
			if e.StartedAt == nil || e.StartedAt.UnixMilli() < 0 {
				hold("running_boundary_missing")
				continue
			}
			start := e.StartedAt.UnixMilli()
			if old, ok := starts[e.OccurrenceID]; ok && old != start {
				hold("running_boundary_conflict")
			}
			starts[e.OccurrenceID] = start
			if e.Event == "meeting.ended" {
				if e.EndedAt == nil || e.EndedAt.UnixMilli() <= start {
					hold("running_boundary_missing")
					continue
				}
				end := e.EndedAt.UnixMilli()
				if old, ok := ends[e.OccurrenceID]; ok && old != end {
					hold("running_boundary_conflict")
				}
				ends[e.OccurrenceID] = end
			}
		}
	}
	for occurrence, start := range starts {
		end, ok := ends[occurrence]
		if !ok || end <= start {
			hold("running_boundary_missing")
		} else {
			meetings = append(meetings, Interval{start, end})
		}
	}
	if len(meetings) == 0 && !canceled {
		hold("running_boundary_missing")
	}
	teaching, correctedTeaching := correctionTeaching(source, hold)
	if !correctedTeaching {
		teaching = []Interval{}
		// Original chain order, not textual timezone order, is authoritative.
		ordered := []TeachingSource{}
		byPrevious := map[string][]TeachingSource{}
		for _, v := range source.Teaching {
			byPrevious[v.PreviousID] = append(byPrevious[v.PreviousID], v)
		}
		previous := ""
		for len(ordered) < len(source.Teaching) {
			next := byPrevious[previous]
			if len(next) != 1 {
				hold("teaching_boundary_conflict")
				break
			}
			ordered = append(ordered, next[0])
			previous = next[0].ID
		}
		state, start, last := "not_started", int64(0), int64(-1)
		for _, v := range ordered {
			at, err := NormalizeTimestamp(v.Timestamp)
			if err != nil || !validJournal(v.Journal) || v.ID != v.Journal.OperationID || at < last {
				hold("teaching_boundary_conflict")
				continue
			}
			last = at
			switch {
			case v.Action == "start" && state == "not_started", v.Action == "resume" && state == "paused":
				state, start = "teaching", at
			case v.Action == "pause" && state == "teaching":
				if at <= start {
					hold("teaching_boundary_conflict")
				} else {
					teaching = append(teaching, Interval{start, at})
				}
				state = "paused"
			case v.Action == "end" && (state == "teaching" || state == "paused"):
				if state == "teaching" {
					if at <= start {
						hold("teaching_boundary_conflict")
					} else {
						teaching = append(teaching, Interval{start, at})
					}
				}
				state = "ended"
			default:
				hold("teaching_boundary_conflict")
			}
		}
		if state != "ended" && !canceled {
			hold("teaching_boundary_missing")
		}
	}
	rows, err := ValidateReportChain(source.Scan, pages, now)
	if !canceled && (err != nil || source.Scan.Source != c.Occurrence) {
		hold("report_chain_incomplete")
	}
	if !canceled && len(rows) < 2 {
		hold("report_semantics_unavailable")
	}
	reportConnections(rows, hold)
	effective, rows := correctedReportRows(source, pages, rows, hold)
	presence := reconcileConnections(effective, rows, bindings, hold)
	sort.Strings(issues)
	result := make([]Evaluation, 0, len(source.Enrollments))
	for _, e := range source.Enrollments {
		proofOK := len(issues) == 0
		r := Evaluate(Evidence{Canceled: canceled && proofOK, TeachingVerified: proofOK, MeetingVerified: proofOK, ParticipantVerified: proofOK, Teaching: teaching, Meetings: meetings, Presence: presence[e.EnrollmentID]})
		reasons := append([]string(nil), issues...)
		if len(reasons) == 0 {
			reasons = []string{r.Reason}
		}
		result = append(result, Evaluation{EnrollmentID: e.EnrollmentID, StudentID: e.StudentID, Result: r, RequiredMS: (r.TeachingMS/100)*45 + ((r.TeachingMS%100)*45+99)/100, Final: r.Status != PendingReview, Reasons: reasons})
	}
	return result
}
