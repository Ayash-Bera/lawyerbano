package attendance

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
)

func reviewRows(t *testing.T, source *SourceManifestV1, rows []live.AttendanceReportRow) []live.AttendanceReportPage {
	t.Helper()
	for i := range rows {
		if rows[i].UserID == "" {
			rows[i].UserID = rows[i].ID
		}
	}
	return bindTestRows(t, source, rows)
}
func reviewStatus(t *testing.T, source SourceManifestV1, pages []live.AttendanceReportPage, now time.Time, want Status) {
	t.Helper()
	got := ReconcileSource(source, pages, now)
	if len(got) != 1 || got[0].Result.Status != want || got[0].Final != (want != PendingReview) {
		t.Fatalf("want %s got %+v", want, got)
	}
}

func TestReviewReportConnectionConflicts(t *testing.T) {
	for _, kind := range []string{"guest_leave", "timezone_leave", "room_status", "registrant_identity", "provider_identity"} {
		t.Run(kind, func(t *testing.T) {
			s, p, now := reconcileFixture(t, 54*time.Minute)
			row := p[0].Rows[0]
			row.ID = ""
			row.UserID = "guest-connection"
			other := row
			switch kind {
			case "guest_leave":
				other.LeaveTime = "2030-02-03T10:10:00Z"
			case "timezone_leave":
				other.JoinTime = "2030-02-03T15:30:00+05:30"
				other.LeaveTime = "2030-02-03T10:10:00Z"
			case "room_status":
				other.Status = "in_waiting_room"
			case "registrant_identity":
				other.RegistrantID = ""
			case "provider_identity":
				other.ID = "different-account"
			}
			p = reviewRows(t, &s, []live.AttendanceReportRow{row, other, p[0].Rows[1]})
			reviewStatus(t, s, p, now, PendingReview)
		})
	}
	t.Run("normalized_exact_duplicates_and_devices", func(t *testing.T) {
		s, p, now := reconcileFixture(t, 54*time.Minute)
		row := p[0].Rows[0]
		row.UserID = "device-one"
		duplicate := row
		duplicate.JoinTime = "2030-02-03T15:30:00+05:30"
		duplicate.LeaveTime = "2030-02-03T16:24:00+05:30"
		device := row
		device.UserID = "device-two"
		p = reviewRows(t, &s, []live.AttendanceReportRow{row, duplicate, device, p[0].Rows[1]})
		reviewStatus(t, s, p, now, Present)
		if got := ReconcileSource(s, p, now)[0].Result.AttendedMS; got != (54 * time.Minute).Milliseconds() {
			t.Fatal("duplicates inflated duration", got)
		}
	})
}

func addReviewConnection(s *SourceManifestV1, row live.AttendanceReportRow, joined, left time.Time) {
	ref := ConnectionBindingRef{Occurrence: s.Class.Occurrence, EnrollmentID: s.Enrollments[0].EnrollmentID, RegistrantID: s.Bindings[0].RegistrantID, ReportID: row.ID, ReportUserID: row.UserID, EventUUID: "verified-event-uuid", EventConnectionID: "verified-event-connection", EventProviderUserID: "verified-provider-id", JoinedMS: joined.UnixMilli(), Journal: testRef()}
	s.Connections = []ConnectionBindingRef{ref}
	for _, kind := range []string{"meeting.participant_left", "meeting.participant_joined"} {
		e := live.ProviderEvent{ReceiptID: uuid.NewString(), Event: kind, AccountID: s.Class.Occurrence.AccountID, OwnerID: s.Class.Occurrence.OwnerID, MeetingID: s.Class.Occurrence.MeetingID, OccurrenceID: s.Class.Occurrence.OccurrenceID, Supported: true, Participant: &live.EventParticipant{UUID: ref.EventUUID, ConnectionID: ref.EventConnectionID, ProviderUserID: ref.EventProviderUserID, RegistrantID: ref.RegistrantID, JoinedAt: &joined, LeftAt: &left}}
		s.Events = append(s.Events, EventSource{Event: e, Journal: testRef(), RawSHA256: live.AttendanceDigest([]byte(kind))})
	}
}
func TestReviewSignedConnectionBoundaries(t *testing.T) {
	for _, kind := range []string{"early_leave", "later_join", "wrong_device", "other_device_masks_leave", "missing_mapping", "matching_duplicate_out_of_order"} {
		t.Run(kind, func(t *testing.T) {
			s, p, now := reconcileFixture(t, 54*time.Minute)
			rows := p[0].Rows
			rows[0].UserID = "report-user-one"
			p = reviewRows(t, &s, rows)
			joined, _ := time.Parse(time.RFC3339Nano, rows[0].JoinTime)
			left, _ := time.Parse(time.RFC3339Nano, rows[0].LeaveTime)
			addReviewConnection(&s, rows[0], joined, left)
			want := PendingReview
			switch kind {
			case "early_leave":
				at := joined.Add(10 * time.Minute)
				s.Events[1].Event.Participant.LeftAt = &at
			case "later_join":
				at := joined.Add(time.Minute)
				s.Events[2].Event.Participant.JoinedAt = &at
			case "wrong_device":
				s.Events[1].Event.Participant.ConnectionID = "unmapped-device"
			case "other_device_masks_leave":
				other := rows[0]
				other.UserID = "other-device"
				rows[0].LeaveTime = joined.Add(10 * time.Minute).Format(time.RFC3339Nano)
				p = reviewRows(t, &s, append(rows, other))
			case "missing_mapping":
				s.Connections = nil
			case "matching_duplicate_out_of_order":
				s.Events = append(s.Events, s.Events[1])
				want = Present
			}
			reviewStatus(t, s, p, now, want)
		})
	}
}
func TestReviewUnsupportedRooms(t *testing.T) {
	for _, field := range []string{"bo_mtg_id", "failover", "ordinary_flags"} {
		t.Run(field, func(t *testing.T) {
			s, p, now := reconcileFixture(t, 54*time.Minute)
			var raw map[string]any
			if err := json.Unmarshal(p[0].Raw, &raw); err != nil {
				t.Fatal(err)
			}
			row := raw["participants"].([]any)[0].(map[string]any)
			row[field] = true
			if field == "bo_mtg_id" {
				row[field] = "breakout-occurrence"
			}
			want := PendingReview
			if field == "ordinary_flags" {
				delete(row, field)
				row["bo_mtg_id"] = ""
				row["failover"] = false
				want = Present
			}
			encoded, _ := json.Marshal(raw)
			page, err := live.DecodeAttendanceReport(encoded, s.Class.Occurrence, "")
			if err != nil {
				t.Fatal(err)
			}
			page.RequestedAt, page.ReceivedAt = p[0].RequestedAt, p[0].ReceivedAt
			p[0] = page
			s.Scan.Pages[0].SHA256 = page.SHA256
			s.Scan.Pages[0].Length = len(page.Raw)
			reviewStatus(t, s, p, now, want)
		})
	}
}
func TestReviewVerifiedOwnerExclusion(t *testing.T) {
	for _, kind := range []string{"report_owner", "signed_owner", "lookalike", "owner_learner_conflict"} {
		t.Run(kind, func(t *testing.T) {
			s, p, now := reconcileFixture(t, 54*time.Minute)
			host := p[0].Rows[0]
			host.ID = s.Class.Occurrence.OwnerID
			host.UserID = "host-connection"
			host.RegistrantID = ""
			want := Present
			if kind == "lookalike" {
				host.ID += "-lookalike"
				want = PendingReview
			}
			if kind == "owner_learner_conflict" {
				host.RegistrantID = s.Bindings[0].RegistrantID
				want = PendingReview
			}
			p = reviewRows(t, &s, append(p[0].Rows, host))
			if kind == "signed_owner" {
				e := s.Events[0]
				e.Event.Event = "meeting.participant_joined"
				e.Event.Participant = &live.EventParticipant{UUID: "host-event", ConnectionID: "host-connection", ProviderUserID: s.Class.Occurrence.OwnerID, JoinedAt: s.Events[0].Event.StartedAt}
				s.Events = append(s.Events, e)
			}
			reviewStatus(t, s, p, now, want)
		})
	}
}
func TestReviewClosedClassDisposition(t *testing.T) {
	for _, kind := range []DispositionKind{"", "scheduled", "live", "unknown"} {
		t.Run(string(kind), func(t *testing.T) {
			s, p, now := reconcileFixture(t, 54*time.Minute)
			s.Class.Disposition = kind
			reviewStatus(t, s, p, now, PendingReview)
		})
	}
	t.Run("canceled_without_original", func(t *testing.T) {
		s, p, now := reconcileFixture(t, 54*time.Minute)
		s.Class.Disposition = DispositionCanceled
		reviewStatus(t, s, p, now, PendingReview)
	})
}
