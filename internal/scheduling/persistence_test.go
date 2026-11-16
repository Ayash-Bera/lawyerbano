package scheduling

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

func TestScheduleResultExcludesMeetingPassword(t *testing.T) {
	b, err := json.Marshal(Result{Outcome: "scheduled", Meeting: live.MeetingSnapshot{Password: "private-schedule-password"}})
	if err != nil || strings.Contains(string(b), "private-schedule-password") {
		t.Fatal("schedule evidence exposes credentials")
	}
}
