package attendance

import (
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

const (
	PolicyVersion       = "attendance45-v1"
	ReportPolicyVersion = "attendance-report-v1"
	NormalizerVersion   = "unix-ms-floor-v1"
	MaxReportPages      = 50
	MaxReportRows       = 5000
	MaxReportBytes      = 16 << 20
	MaxScanGenerations  = 2
	MaxPageDeliveries   = 5
	ScanTimeout         = 10 * time.Minute
	EpisodeTimeout      = 24 * time.Hour
	DeliveryTimeout     = 60 * time.Second
	DeliveryLease       = 75 * time.Second
)

var (
	ErrValidation  = errors.New("invalid attendance request")
	ErrIncomplete  = errors.New("attendance evidence incomplete")
	ErrConflict    = errors.New("attendance revision conflict")
	ErrUnavailable = errors.New("attendance unavailable")
	ErrNotFound    = errors.New("attendance not found")
)

type ReportPageRef struct {
	ScanID, OperationID, SHA256, PreviousSHA256, CursorSHA256 string
	Ordinal, Length, RawRows                                  int
}

type ReportScan struct {
	ID, EpisodeID               string
	Generation                  int
	StartedAt, EpisodeStartedAt time.Time
	Source                      live.AttendanceOccurrence
	Pages                       []ReportPageRef
}

// ValidateReportChain counts every raw row before any attendance interpretation.
func ValidateReportChain(scan ReportScan, pages []live.AttendanceReportPage, now time.Time) ([]live.AttendanceReportRow, error) {
	if scan.ID == "" || scan.EpisodeID == "" || scan.Generation < 1 || scan.Generation > MaxScanGenerations || scan.StartedAt.IsZero() || scan.EpisodeStartedAt.IsZero() || scan.StartedAt.Before(scan.EpisodeStartedAt) || now.Before(scan.StartedAt) || !scan.StartedAt.Before(scan.EpisodeStartedAt.Add(EpisodeTimeout)) || len(pages) == 0 || len(pages) > MaxReportPages || len(pages) != len(scan.Pages) {
		return nil, ErrIncomplete
	}
	rows := []live.AttendanceReportRow{}
	bytes := 0
	previous, cursor := "", ""
	seen := map[string]bool{}
	total, pageCount := -1, -1
	for i, page := range pages {
		ref := scan.Pages[i]
		if ref.ScanID != scan.ID || ref.OperationID == "" || ref.Ordinal != i+1 || ref.PreviousSHA256 != previous || ref.CursorSHA256 != live.AttendanceDigest([]byte(cursor)) || ref.SHA256 != live.AttendanceDigest(page.Raw) || ref.Length != len(page.Raw) || ref.RawRows != len(page.Rows) || page.Source != scan.Source || page.SHA256 != ref.SHA256 || page.RequestedCursorSHA256 != ref.CursorSHA256 || page.RequestedAt.Before(scan.StartedAt) || page.ReceivedAt.Before(page.RequestedAt) || page.ReceivedAt.After(now) || !page.ReceivedAt.Before(scan.StartedAt.Add(ScanTimeout)) || !page.ReceivedAt.Before(scan.EpisodeStartedAt.Add(EpisodeTimeout)) {
			return nil, ErrIncomplete
		}
		decoded, err := live.DecodeAttendanceReport(page.Raw, scan.Source, cursor)
		if err != nil || len(decoded.Rows) != ref.RawRows || decoded.SHA256 != page.SHA256 || decoded.NextPageToken != page.NextPageToken || decoded.TotalRecords == nil {
			return nil, ErrIncomplete
		}
		if total < 0 {
			total = *decoded.TotalRecords
		} else if total != *decoded.TotalRecords {
			return nil, ErrIncomplete
		}
		if decoded.PageCount != nil {
			if pageCount < 0 {
				pageCount = *decoded.PageCount
			} else if pageCount != *decoded.PageCount {
				return nil, ErrIncomplete
			}
		} else if pageCount >= 0 {
			return nil, ErrIncomplete
		}
		bytes += len(page.Raw)
		rows = append(rows, decoded.Rows...)
		if bytes > MaxReportBytes || len(rows) > MaxReportRows || total > MaxReportRows || pageCount > MaxReportPages {
			return nil, ErrIncomplete
		}
		next := decoded.NextPageToken
		if (i == len(pages)-1) != (next == "") || next != "" && (seen[next] || next == cursor) {
			return nil, ErrIncomplete
		}
		if next != "" {
			seen[next] = true
		}
		previous, cursor = ref.SHA256, next
	}
	if len(rows) != total || pageCount >= 0 && pageCount != len(pages) {
		return nil, ErrIncomplete
	}
	return rows, nil
}

func NormalizeTimestamp(raw string) (int64, error) {
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || at.Unix() < 0 || at.Year() > 9999 {
		return 0, ErrIncomplete
	}
	return at.UnixMilli(), nil
}
