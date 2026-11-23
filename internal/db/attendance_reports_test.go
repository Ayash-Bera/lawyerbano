package db

import (
	"bytes"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

func TestAttendancePageCommitNormalizesReceiptTimezone(t *testing.T) {
	at := time.Date(2026, 11, 22, 10, 0, 0, 123456000, time.UTC)
	page := live.AttendanceReportPage{Raw: []byte("retained response"), RequestedAt: at, ReceivedAt: at.Add(time.Second)}
	original := attendancePageBody(attendanceWork{}, page)
	local := time.FixedZone("receipt-local", 19800)
	page.RequestedAt, page.ReceivedAt = page.RequestedAt.In(local), page.ReceivedAt.In(local)
	readback := attendancePageBody(attendanceWork{}, page)
	if !bytes.Equal(scheduleJSON(original), scheduleJSON(readback)) {
		t.Fatal("equal receipt instants produced different page commitments")
	}
	page.ReceivedAt = page.ReceivedAt.Add(time.Microsecond)
	if bytes.Equal(scheduleJSON(original), scheduleJSON(attendancePageBody(attendanceWork{}, page))) {
		t.Fatal("changed receipt instant produced the original commitment")
	}
}
