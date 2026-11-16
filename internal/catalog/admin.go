package catalog

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
)

var ErrPublicationBlocked = errors.New("publication requirements are not satisfied")

type ValidationError struct{ Fields map[string]string }

func (e *ValidationError) Error() string { return "invalid catalogue fields" }

type StaffCourse struct {
	ID                  string                 `json:"id"`
	Slug                string                 `json:"slug"`
	Title               string                 `json:"title"`
	Summary             string                 `json:"summary"`
	Description         string                 `json:"description"`
	ImageURL            string                 `json:"image_url"`
	ContentApprovalRef  string                 `json:"content_approval_ref"`
	Published           bool                   `json:"published"`
	EverPublished       bool                   `json:"ever_published"`
	Revision            uint64                 `json:"revision"`
	PublicationBlockers []PublicationBlocker   `json:"publication_blockers"`
	Batches             []StaffBatch           `json:"batches"`
	Policies            []PolicyVersion        `json:"policies"`
	Assignments         []InstructorAssignment `json:"assignments"`
}
type StaffBatch struct {
	ID                  string               `json:"id"`
	CourseID            string               `json:"course_id"`
	Title               string               `json:"title"`
	StartsAt            time.Time            `json:"starts_at"`
	EndsAt              *time.Time           `json:"ends_at"`
	SalesOpenAt         time.Time            `json:"sales_open_at"`
	SalesCloseAt        time.Time            `json:"sales_close_at"`
	ScheduleDisclosure  string               `json:"schedule_disclosure"`
	ScheduleApprovalRef string               `json:"schedule_approval_ref"`
	PriceVersionID      *string              `json:"price_version_id"`
	PolicyVersionID     *string              `json:"policy_version_id"`
	Published           bool                 `json:"published"`
	Revision            uint64               `json:"revision"`
	SalesState          string               `json:"sales_state"`
	PublicationBlockers []PublicationBlocker `json:"publication_blockers"`
	Prices              []PriceVersion       `json:"prices"`
}
type PolicyVersion struct {
	ID          string    `json:"id"`
	CourseID    string    `json:"course_id"`
	Terms       string    `json:"terms"`
	ApprovalRef string    `json:"approval_ref"`
	CreatedAt   time.Time `json:"created_at"`
}
type PriceVersion struct {
	ID             string    `json:"id"`
	BatchID        string    `json:"batch_id"`
	TotalPaise     int64     `json:"total_paise"`
	Currency       string    `json:"currency"`
	TaxInclusive   bool      `json:"tax_inclusive"`
	TaxApprovalRef string    `json:"tax_approval_ref"`
	CreatedAt      time.Time `json:"created_at"`
}
type InstructorAssignment struct {
	ID          string       `json:"id"`
	AccountID   string       `json:"account_id"`
	DisplayName string       `json:"display_name"`
	Scope       models.Scope `json:"scope"`
	StartsAt    time.Time    `json:"starts_at"`
	ExpiresAt   *time.Time   `json:"expires_at"`
	RevokedAt   *time.Time   `json:"revoked_at"`
}
type Instructor struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}
type InstructorPage struct {
	Instructors []Instructor `json:"instructors"`
	NextCursor  *string      `json:"next_cursor"`
}
type StaffPage struct {
	Courses    []StaffCourse `json:"courses"`
	NextCursor *string       `json:"next_cursor"`
}
type StaffQuery struct {
	Limit                 int
	After, Search, Status string
}
type Change struct {
	OperationID, Kind, CourseID, BatchID, AssignmentID string
	ExpectedRevision                                   uint64
	Reason                                             string
	Course                                             StaffCourse
	Batch                                              StaffBatch
	Policy                                             PolicyVersion
	Price                                              PriceVersion
	Assignment                                         InstructorAssignment
	Published                                          bool
}
type AdminRepository interface {
	CatalogueList(context.Context, identity.Session, StaffQuery, bool) (StaffPage, error)
	CatalogueCourse(context.Context, identity.Session, string, bool) (StaffCourse, error)
	CatalogueBatch(context.Context, identity.Session, string) (StaffBatch, error)
	CatalogueInstructors(context.Context, identity.Session, StaffQuery) (InstructorPage, error)
	CatalogueChange(context.Context, identity.Session, Change) (models.OperationStatus, error)
}
