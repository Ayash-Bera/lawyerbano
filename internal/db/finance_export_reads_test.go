package db

import (
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/finance"
)

func TestExportExpiryBoundary(t *testing.T) {
	expires := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	v := exportRecord{created: exportCreated{ID: "request"}, status: "ready", lastID: "result", lastState: "confirmed", confirmed: true, result: &exportRecorded{ExpiresAt: &expires, Result: finance.ExportResult{Artifact: &finance.ExportArtifact{RowCount: 0}}}}
	for _, test := range []struct {
		now    time.Time
		status string
	}{{expires.Add(-time.Nanosecond), "ready"}, {expires, "expired"}, {expires.Add(time.Nanosecond), "expired"}} {
		if got := v.view(test.now); got.Status != test.status || got.RowCount == nil || got.ExpiresAt == nil {
			t.Fatal(got)
		}
	}
	v.lastState = "applied"
	if got := v.view(expires); got.Status != "held" || got.RowCount != nil || got.ExpiresAt != nil {
		t.Fatal(got)
	}
}
