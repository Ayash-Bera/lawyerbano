package catalog

import (
	"context"
	"encoding/base64"
	"errors"
	"regexp"
	"time"
)

var ErrNotFound = errors.New("course not found")
var SlugPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

type Batch struct {
	ID                        string     `json:"id"`
	Title                     string     `json:"title"`
	StartsAt                  time.Time  `json:"starts_at"`
	EndsAt                    *time.Time `json:"ends_at"`
	SalesCloseAt              time.Time  `json:"sales_close_at"`
	PricePaise                int64      `json:"price_paise"`
	Currency                  string     `json:"currency"`
	TaxInclusive              bool       `json:"tax_inclusive"`
	AccessYears               int        `json:"access_years"`
	InstructorNames           []string   `json:"instructor_names"`
	PriceVersionID            string     `json:"price_version_id"`
	PolicyVersionID           string     `json:"policy_version_id"`
	RefundTerms               string     `json:"refund_terms"`
	ScheduleDisclosure        string     `json:"schedule_disclosure"`
	Timezone                  string     `json:"timezone"`
	ClassAttendancePercent    int        `json:"class_attendance_percent"`
	CertificateClassesPercent int        `json:"certificate_classes_percent"`
}

type Course struct {
	ID          string  `json:"id"`
	Slug        string  `json:"slug"`
	Title       string  `json:"title"`
	Summary     string  `json:"summary"`
	Description string  `json:"description"`
	ImageURL    string  `json:"image_url"`
	Batches     []Batch `json:"batches"`
}

type Query struct {
	Limit  int
	After  string
	Search string
}
type Page struct {
	Courses    []Course `json:"courses"`
	NextCursor *string  `json:"next_cursor"`
}
type Repository interface {
	List(context.Context, Query) (Page, error)
	Find(context.Context, string) (Course, error)
}

type CourseSummary struct {
	ID    string `json:"id"`
	Slug  string `json:"slug"`
	Title string `json:"title"`
}
type BatchOffer struct {
	Course CourseSummary `json:"course"`
	Batch  Batch         `json:"batch"`
}
type BatchRepository interface {
	FindBatch(context.Context, string) (BatchOffer, error)
}

func DecodeCursor(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if len(s) > 256 {
		return "", errors.New("invalid cursor")
	}
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) > 120 || !SlugPattern.Match(b) {
		return "", errors.New("invalid cursor")
	}
	return string(b), nil
}

func EncodeCursor(slug string) string { return base64.RawURLEncoding.EncodeToString([]byte(slug)) }
