package attendance

import (
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

func TestConnectionIdentityCannotAcquireNewBoundaries(t *testing.T) {
	for _, kind := range []string{"disjoint_same_connection", "disjoint_identity_drift", "distinct_reconnect", "normalized_duplicate"} {
		t.Run(kind, func(t *testing.T) {
			s, p, now := reconcileFixture(t, 27*time.Minute)
			first := p[0].Rows[0]
			second := first
			second.JoinTime = "2030-02-03T10:30:00Z"
			second.LeaveTime = "2030-02-03T10:57:00Z"
			want := PendingReview
			switch kind {
			case "disjoint_identity_drift":
				second.ID = "different-provider-account"
			case "distinct_reconnect":
				second.UserID = "reconnected-device"
				want = Present
			case "normalized_duplicate":
				second.JoinTime = "2030-02-03T15:30:00+05:30"
				second.LeaveTime = "2030-02-03T15:57:00+05:30"
				want = Absent
			}
			owner := live.AttendanceReportRow{ID: s.Class.Occurrence.OwnerID, UserID: "owner-connection", Status: "in_meeting", JoinTime: "2030-02-03T10:00:00Z", LeaveTime: "2030-02-03T12:00:00Z"}
			p = bindTestRows(t, &s, []live.AttendanceReportRow{first, second, owner})
			joined, _ := time.Parse(time.RFC3339Nano, first.JoinTime)
			left, _ := time.Parse(time.RFC3339Nano, first.LeaveTime)
			addReviewConnection(&s, first, joined, left)
			reviewStatus(t, s, p, now, want)
		})
	}
}
