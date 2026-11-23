package live

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

const (
	AttendancePageRows  = 100
	AttendancePageBytes = 1 << 20
)

type AttendanceOccurrence struct {
	AccountID, OwnerID, MeetingID, OccurrenceID string
}

type AttendanceReportReader interface {
	ReadAttendanceReportPage(context.Context, AttendanceOccurrence, string) (AttendanceReportPage, error)
}

// Raw and cursors are private evidence, never browser response fields.
type AttendanceReportPage struct {
	Source                  AttendanceOccurrence
	Raw                     []byte `json:"-"`
	SHA256                  string
	RequestedCursorSHA256   string
	NextPageToken           string `json:"-"`
	TotalRecords, PageCount *int
	Rows                    []AttendanceReportRow
	RequestedAt, ReceivedAt time.Time
}

type AttendanceReportRow struct {
	ID, UserID, RegistrantID, Status string
	JoinTime, LeaveTime              string
	BreakoutMeetingID, FailoverJSON  string
}

func AttendanceDigest(raw []byte) string {
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func DecodeAttendanceReport(raw []byte, source AttendanceOccurrence, cursor string) (AttendanceReportPage, error) {
	page := AttendanceReportPage{Source: source, Raw: append([]byte(nil), raw...), SHA256: AttendanceDigest(raw), RequestedCursorSHA256: AttendanceDigest([]byte(cursor)), Rows: []AttendanceReportRow{}}
	if !zoomID(source.AccountID) || !zoomID(source.OwnerID) || !zoomMeetingID(source.MeetingID) || !zoomOccurrence(source.OccurrenceID) || !zoomOpaque(cursor, 4096, true) {
		return page, ErrValidation
	}
	fields, err := zoomJSON(raw)
	if err != nil {
		return page, ErrValidation
	}
	f := zoomFields{values: fields}
	page.TotalRecords = f.integer("total_records", false, 0, 1<<31-1)
	page.PageCount = f.integer("page_count", false, 0, 1<<31-1)
	size := f.integer("page_size", false, 1, AttendancePageRows)
	page.NextPageToken = f.text("next_page_token", 4096, false)
	if f.err != nil || !zoomOpaque(page.NextPageToken, 4096, true) || page.NextPageToken != "" && page.NextPageToken == cursor {
		return page, ErrValidation
	}
	for key, want := range map[string]string{"account_id": source.AccountID, "host_id": source.OwnerID, "uuid": source.OccurrenceID} {
		if got, present := fields[key]; present && got != want {
			return page, ErrValidation
		}
	}
	items, ok := fields["participants"].([]any)
	if !ok || len(items) > AttendancePageRows || size != nil && len(items) > *size {
		return page, ErrValidation
	}
	for _, value := range items {
		fields, ok := value.(map[string]any)
		if !ok {
			return page, ErrValidation
		}
		row := zoomFields{values: fields}
		p := AttendanceReportRow{ID: row.text("id", 256, false), UserID: row.text("user_id", 256, false), RegistrantID: row.text("registrant_id", 256, false), Status: row.text("status", 64, false), JoinTime: row.text("join_time", 64, false), LeaveTime: row.text("leave_time", 64, false), BreakoutMeetingID: row.text("bo_mtg_id", 256, false)}
		if value, present := fields["failover"]; present {
			encoded, err := json.Marshal(value)
			if err != nil || len(encoded) > 256 {
				return page, ErrValidation
			}
			p.FailoverJSON = string(encoded)
		}
		if row.err != nil {
			return page, ErrValidation
		}
		page.Rows = append(page.Rows, p)
	}
	return page, nil
}
