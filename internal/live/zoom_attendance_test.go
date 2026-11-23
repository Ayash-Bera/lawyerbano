package live

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func attendanceOccurrence() AttendanceOccurrence {
	return AttendanceOccurrence{AccountID: "account-1", OwnerID: "owner-1", MeetingID: "98765432101", OccurrenceID: "/occurrence//one=="}
}

const attendanceReportJSON = `{"total_records":2,"page_count":1,"page_size":100,"next_page_token":"","participants":[{"id":"connection-1","user_id":"user-1","registrant_id":"registrant-1","status":"in_meeting","join_time":"2030-02-03T10:00:00.001Z","leave_time":"2030-02-03T10:54:00Z"},{"id":"connection-2","status":"in_waiting_room","join_time":"2030-02-03T10:00:00Z","leave_time":"2030-02-03T10:01:00Z"}]}`

func TestAttendanceReportAdapterPreservesRawFacts(t *testing.T) {
	z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.Contains(r.URL.EscapedPath(), "%252Foccurrence%252F%252Fone%253D%253D") || r.URL.Query().Get("page_size") != "100" || r.URL.Query().Get("include_fields") != "registrant_id" || r.URL.Query().Get("next_page_token") != "previous" {
			t.Errorf("unexpected attendance request path/query")
		}
		_, _ = io.WriteString(w, attendanceReportJSON)
	})
	p, err := z.ReadAttendanceReportPage(context.Background(), attendanceOccurrence(), "previous")
	if err != nil {
		t.Fatal(err)
	}
	if string(p.Raw) != attendanceReportJSON || p.SHA256 != AttendanceDigest(p.Raw) || p.RequestedCursorSHA256 != AttendanceDigest([]byte("previous")) || len(p.Rows) != 2 || p.TotalRecords == nil || *p.TotalRecords != 2 || p.PageCount == nil || *p.PageCount != 1 || p.Rows[1].Status != "in_waiting_room" || p.Rows[0].JoinTime != "2030-02-03T10:00:00.001Z" || p.RequestedAt.IsZero() || p.ReceivedAt.Before(p.RequestedAt) {
		t.Fatal("report facts lost")
	}
}

func TestAttendanceReportAdapterRefusesInvalidResponses(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"duplicate key", `{"participants":[],"total_records":0,"total_records":1}`, 200},
		{"truncated", `{"participants":[`, 200},
		{"row ceiling", `{"participants":[` + strings.Repeat(`{},`, 100) + `{}]}`, 200},
		{"byte ceiling", `{"unused":"` + strings.Repeat("x", AttendancePageBytes) + `","participants":[]}`, 200},
		{"foreign account", `{"account_id":"other","participants":[]}`, 200},
		{"foreign occurrence", `{"uuid":"other","participants":[]}`, 200},
		{"bad total", `{"total_records":"2","participants":[]}`, 200},
		{"repeated token", `{"next_page_token":"previous","participants":[]}`, 200},
		{"redirect", `{}`, 302},
		{"single participant unavailable", `{"code":3001}`, 404},
		{"permission unavailable", `{"code":200}`, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "https://untrusted.invalid/report")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			if _, err := z.ReadAttendanceReportPage(context.Background(), attendanceOccurrence(), "previous"); err == nil {
				t.Fatal("invalid response accepted")
			}
		})
	}
}

func TestAttendanceReportRetainsDuplicatesAndUnknownStatus(t *testing.T) {
	raw := []byte(`{"total_records":2,"participants":[{"id":"same","status":"unknown"},{"id":"same","status":"unknown"}]}`)
	p, err := DecodeAttendanceReport(raw, attendanceOccurrence(), "")
	if err != nil || len(p.Rows) != 2 || p.Rows[0].Status != "unknown" {
		t.Fatalf("raw rows discarded: %v", err)
	}
	raw[0] = 'x'
	if p.Raw[0] != '{' {
		t.Fatal("raw candidate aliases input")
	}
}

func TestAttendanceReportRejectsForeignInputBeforeHTTP(t *testing.T) {
	z, _ := zoomFixture(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected HTTP request") })
	for _, source := range []AttendanceOccurrence{{}, {AccountID: "other", OwnerID: "owner-1", MeetingID: "123", OccurrenceID: "occurrence"}} {
		if _, err := z.ReadAttendanceReportPage(context.Background(), source, ""); err == nil {
			t.Fatal("foreign source accepted")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := z.ReadAttendanceReportPage(ctx, attendanceOccurrence(), ""); err == nil {
		t.Fatal("canceled context accepted")
	}
}

func TestAttendanceReportAdapterRetainsRoomEvidence(t *testing.T) {
	for _, value := range []string{`true`, `false`, `"unknown"`, `null`} {
		t.Run(value, func(t *testing.T) {
			raw := `{"total_records":1,"participants":[{"bo_mtg_id":"breakout-one","failover":` + value + `,"status":"in_meeting"}]}`
			z, _ := zoomFixture(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, raw) })
			page, err := z.ReadAttendanceReportPage(context.Background(), attendanceOccurrence(), "")
			if err != nil || len(page.Rows) != 1 || page.Rows[0].BreakoutMeetingID != "breakout-one" || page.Rows[0].FailoverJSON != value || string(page.Raw) != raw {
				t.Fatal("lost room evidence", page.Rows, err)
			}
		})
	}
}
