package attendance

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
)

func testRef() JournalRef {
	return JournalRef{OperationID: uuid.NewString(), IntentSHA256: live.AttendanceDigest([]byte("intent")), ReceiptSHA256: live.AttendanceDigest([]byte("receipt")), SourceEpoch: 1}
}

func reconcileFixture(t *testing.T, attended time.Duration) (SourceManifestV1, []live.AttendanceReportPage, time.Time) {
	t.Helper()
	start := time.Date(2030, 2, 3, 10, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Hour)
	c := ClassSourceRef{BatchID: uuid.NewString(), CourseID: uuid.NewString(), ClassID: uuid.NewString(), ClassRevision: 1, Occurrence: live.AttendanceOccurrence{AccountID: "account-1", OwnerID: "owner-1", MeetingID: "12345678901", OccurrenceID: "occurrence-one"}, Schedule: testRef(), ScheduleResult: testRef(), Disposition: DispositionHeld}
	c.LogicalClassID = c.ClassID
	e := EnrollmentRef{EnrollmentID: uuid.NewString(), StudentID: uuid.NewString(), BatchID: c.BatchID, CaptureID: "payment-1", Merchant: "merchant-1", PurchasedAt: start.Add(-time.Hour), Order: testRef(), Capture: testRef()}
	e.OrderID = e.EnrollmentID
	b := ParticipantBindingRef{EnrollmentID: e.EnrollmentID, StudentID: e.StudentID, ClassID: c.ClassID, ClassRevision: 1, Occurrence: c.Occurrence, RegistrantID: "registration-1", Request: testRef(), Result: testRef()}
	first, last := testRef(), testRef()
	s := SourceManifestV1{Version: 1, Policy: PolicyVersion, Normalizer: NormalizerVersion, SourceEpoch: 1, Class: c, Enrollments: []EnrollmentRef{e}, Bindings: []ParticipantBindingRef{b}, Teaching: []TeachingSource{{ID: first.OperationID, Action: "start", Timestamp: start.Format(time.RFC3339Nano), Journal: first}, {ID: last.OperationID, PreviousID: first.OperationID, Action: "end", Timestamp: end.Format(time.RFC3339Nano), Journal: last}}}
	s.Events = []EventSource{{Event: live.ProviderEvent{ReceiptID: uuid.NewString(), Event: "meeting.ended", AccountID: c.Occurrence.AccountID, MeetingID: c.Occurrence.MeetingID, OwnerID: c.Occurrence.OwnerID, OccurrenceID: c.Occurrence.OccurrenceID, Supported: true, StartedAt: &start, EndedAt: &end, EventAt: end}, RawSHA256: live.AttendanceDigest([]byte("event")), Journal: testRef()}}
	s.Scan = ReportScan{ID: uuid.NewString(), EpisodeID: uuid.NewString(), Generation: 1, Source: c.Occurrence, StartedAt: end.Add(time.Minute), EpisodeStartedAt: end}
	rows := []live.AttendanceReportRow{{ID: "student-provider", UserID: "connection-1", RegistrantID: b.RegistrantID, Status: "in_meeting", JoinTime: start.Format(time.RFC3339Nano), LeaveTime: start.Add(attended).Format(time.RFC3339Nano)}, {ID: "waiting-1", UserID: "waiting-connection", Status: "in_waiting_room", JoinTime: start.Format(time.RFC3339Nano), LeaveTime: end.Format(time.RFC3339Nano)}}
	pages := bindTestRows(t, &s, rows)
	return s, pages, end.Add(2 * time.Minute)
}

func bindTestRows(t *testing.T, s *SourceManifestV1, rows []live.AttendanceReportRow) []live.AttendanceReportPage {
	t.Helper()
	items := []map[string]string{}
	for _, row := range rows {
		items = append(items, map[string]string{"id": row.ID, "user_id": row.UserID, "registrant_id": row.RegistrantID, "status": row.Status, "join_time": row.JoinTime, "leave_time": row.LeaveTime})
	}
	raw, err := json.Marshal(map[string]any{"total_records": len(items), "page_count": 1, "page_size": 100, "next_page_token": "", "participants": items})
	if err != nil {
		t.Fatal(err)
	}
	p, err := live.DecodeAttendanceReport(raw, s.Class.Occurrence, "")
	if err != nil {
		t.Fatal(err)
	}
	p.RequestedAt = s.Scan.StartedAt
	p.ReceivedAt = p.RequestedAt.Add(time.Second)
	s.Scan.Pages = []ReportPageRef{{ScanID: s.Scan.ID, OperationID: uuid.NewString(), Ordinal: 1, SHA256: p.SHA256, CursorSHA256: p.RequestedCursorSHA256, Length: len(p.Raw), RawRows: len(p.Rows)}}
	return []live.AttendanceReportPage{p}
}

func TestReconcileExactBoundaryAndReconnectUnion(t *testing.T) {
	for _, tc := range []struct {
		duration time.Duration
		status   Status
	}{{54 * time.Minute, Present}, {54*time.Minute - time.Millisecond, Absent}} {
		s, p, now := reconcileFixture(t, tc.duration)
		rows := append(append([]live.AttendanceReportRow{}, p[0].Rows...), p[0].Rows[0])
		rows[2].UserID = "second-device"
		p = bindTestRows(t, &s, rows)
		got := ReconcileSource(s, p, now)
		if len(got) != 1 || got[0].Result.Status != tc.status || got[0].Result.AttendedMS != tc.duration.Milliseconds() || got[0].Result.TeachingMS != (2*time.Hour).Milliseconds() || !got[0].Final {
			t.Fatalf("overlap/threshold: %+v", got)
		}
	}
}

func TestReconcileMissingEvidenceNeverInventsAbsence(t *testing.T) {
	for _, kind := range []string{"teaching_end", "meeting_end", "binding", "purchase", "report", "unknown_room", "unknown_identity", "tamper", "contradictory_duplicate", "source_account"} {
		t.Run(kind, func(t *testing.T) {
			s, p, now := reconcileFixture(t, time.Minute)
			switch kind {
			case "teaching_end":
				s.Teaching = s.Teaching[:1]
			case "meeting_end":
				s.Events[0].Event.EndedAt = nil
			case "binding":
				s.Bindings = nil
			case "purchase":
				s.Enrollments[0].Capture = JournalRef{}
			case "report":
				p = nil
			case "unknown_room":
				rows := p[0].Rows
				rows[0].Status = ""
				p = bindTestRows(t, &s, rows)
			case "unknown_identity":
				rows := p[0].Rows
				rows[0].RegistrantID = "foreign"
				p = bindTestRows(t, &s, rows)
			case "tamper":
				p[0].Raw[0] = 'x'
			case "contradictory_duplicate":
				rows := append(p[0].Rows, p[0].Rows[0])
				rows[2].LeaveTime = "2030-02-03T10:02:00Z"
				p = bindTestRows(t, &s, rows)
			case "source_account":
				s.Bindings[0].Occurrence.AccountID = "foreign"
			}
			got := ReconcileSource(s, p, now)
			if len(got) != 1 || got[0].Result.Status != PendingReview || got[0].Final {
				t.Fatalf("missing evidence became final: %+v", got)
			}
		})
	}
}

func TestReconcileCompleteAbsenceAndCancellation(t *testing.T) {
	s, p, now := reconcileFixture(t, time.Minute)
	for i := range p[0].Rows {
		p[0].Rows[i].Status = "in_waiting_room"
	}
	p = bindTestRows(t, &s, p[0].Rows)
	got := ReconcileSource(s, p, now)
	if got[0].Result.Status != Absent || got[0].Result.AttendedMS != 0 {
		t.Fatalf("complete absent: %+v", got)
	}
	s.Class.Disposition = DispositionCanceled
	ref := testRef()
	s.Class.Cancellation = &ref
	s.Teaching = nil
	s.Events = nil
	got = ReconcileSource(s, nil, now)
	if got[0].Result.Status != Excluded {
		t.Fatalf("canceled: %+v", got)
	}
}

func TestReportChainRefusesChangedAssociationAndBounds(t *testing.T) {
	for _, kind := range []string{"ordinal", "predecessor", "cursor", "rawcount", "bytes", "expired_scan", "expired_episode", "generation", "length", "omitted_page", "changed_total"} {
		t.Run(kind, func(t *testing.T) {
			s, p, now := reconcileFixture(t, time.Minute)
			switch kind {
			case "ordinal":
				s.Scan.Pages[0].Ordinal = 2
			case "predecessor":
				s.Scan.Pages[0].PreviousSHA256 = "foreign"
			case "cursor":
				s.Scan.Pages[0].CursorSHA256 = "foreign"
			case "rawcount":
				s.Scan.Pages[0].RawRows = 1
			case "bytes":
				p[0].Raw = append(p[0].Raw, ' ')
			case "expired_scan":
				p[0].ReceivedAt = s.Scan.StartedAt.Add(ScanTimeout)
				now = p[0].ReceivedAt
			case "expired_episode":
				s.Scan.EpisodeStartedAt = s.Scan.StartedAt.Add(-EpisodeTimeout)
			case "generation":
				s.Scan.Generation = 3
			case "length":
				s.Scan.Pages[0].Length++
			case "omitted_page":
				s.Scan.Pages = append(s.Scan.Pages, s.Scan.Pages[0])
			case "changed_total":
				var data map[string]any
				if err := json.Unmarshal(p[0].Raw, &data); err != nil {
					t.Fatal(err)
				}
				data["total_records"] = 3
				raw, _ := json.Marshal(data)
				p[0].Raw = raw
				p[0].SHA256 = live.AttendanceDigest(raw)
				s.Scan.Pages[0].SHA256 = p[0].SHA256
				s.Scan.Pages[0].Length = len(raw)
			}
			if _, err := ValidateReportChain(s.Scan, p, now); err == nil {
				t.Fatal("broken chain accepted")
			}
		})
	}
}

func TestNormalizeTimestampRule(t *testing.T) {
	a, err := NormalizeTimestamp("2030-02-03T15:30:00.123999+05:30")
	b, e := NormalizeTimestamp("2030-02-03T10:00:00.123Z")
	if err != nil || e != nil || a != b {
		t.Fatal("millisecond floor or timezone mismatch")
	}
	for _, bad := range []string{"yesterday", "1969-12-31T23:59:59Z", "2030-01-01T00:00:00"} {
		if _, err := NormalizeTimestamp(bad); err == nil {
			t.Fatal(fmt.Sprintf("invalid timestamp accepted %q", bad))
		}
	}
}
