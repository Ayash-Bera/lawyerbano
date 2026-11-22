package coursework

import (
	"testing"
	"time"
)

func TestExactMarksAndAssignmentWindow(t *testing.T) {
	for _, tc := range []struct {
		text string
		want int64
	}{{"0", 0}, {"0.0001", 1}, {"12.34", 123400}, {"99999999.9999", 999999999999}} {
		got, err := ParseMarks(tc.text)
		if err != nil || got != tc.want {
			t.Fatalf("marks %q: %d %v", tc.text, got, err)
		}
	}
	for _, text := range []string{"", "-1", "+1", "01", ".1", "1.", "1e2", "NaN", "Infinity", "1.00001", "100000000", " 1"} {
		if _, err := ParseMarks(text); err == nil {
			t.Fatalf("inexact or unbounded marks accepted: %q", text)
		}
	}
	open := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a := Assignment{Published: true, OpensAt: open, DueAt: open.Add(time.Hour)}
	for _, tc := range []struct {
		at    time.Time
		state string
	}{{open.Add(-time.Microsecond), "scheduled"}, {open, "open"}, {a.DueAt.Add(-time.Microsecond), "open"}, {a.DueAt, "closed"}} {
		if got := a.Window(tc.at); got != tc.state {
			t.Fatalf("window at %s: %s", tc.at, got)
		}
	}
	a.Published = false
	if a.Window(open) != "draft" {
		t.Fatal("unpublished assignment became open")
	}
}
