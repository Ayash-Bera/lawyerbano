package coursework

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

var marksPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,7})(\.[0-9]{1,4})?$`)

func ParseMarks(text string) (int64, error) {
	if !marksPattern.MatchString(text) {
		return 0, ErrValidation
	}
	whole, fraction, _ := strings.Cut(text, ".")
	value, err := strconv.ParseInt(whole+fraction+strings.Repeat("0", 4-len(fraction)), 10, 64)
	if err != nil {
		return 0, ErrValidation
	}
	return value, nil
}

type AssignmentInput struct {
	ExpectedRevision uint64    `json:"expected_revision"`
	Title            string    `json:"title"`
	Instructions     string    `json:"instructions"`
	OpensAt          time.Time `json:"opens_at"`
	DueAt            time.Time `json:"due_at"`
	MaximumMarks     string    `json:"maximum_marks"`
}

func (v AssignmentInput) Valid() bool {
	maximum, err := ParseMarks(v.MaximumMarks)
	return err == nil && maximum > 0 && plainText(v.Title, 200) && plainText(v.Instructions, 20000) && validWindow(v.OpensAt, v.DueAt)
}

func plainText(text string, limit int) bool {
	return utf8.ValidString(text) && strings.TrimSpace(text) != "" && utf8.RuneCountInString(text) <= limit && !strings.ContainsRune(text, 0)
}

func validWindow(open, due time.Time) bool {
	return !open.IsZero() && open.Year() >= 1 && due.Year() <= 9999 && open.Before(due) && open.Nanosecond()%1000 == 0 && due.Nanosecond()%1000 == 0
}

type ReopenInput struct {
	ExpectedRevision uint64    `json:"expected_revision"`
	OpensAt          time.Time `json:"opens_at"`
	DueAt            time.Time `json:"due_at"`
	Reason           string    `json:"reason"`
}

func (v ReopenInput) Valid() bool {
	return validWindow(v.OpensAt, v.DueAt) && plainText(v.Reason, 2000)
}

type Assignment struct {
	ID             string    `json:"id"`
	CourseID       string    `json:"course_id"`
	BatchID        string    `json:"batch_id"`
	Revision       uint64    `json:"revision"`
	Title          string    `json:"title"`
	Instructions   string    `json:"instructions"`
	OpensAt        time.Time `json:"opens_at"`
	DueAt          time.Time `json:"due_at"`
	MaximumMarks   string    `json:"maximum_marks"`
	Published      bool      `json:"published"`
	CreatedAt      time.Time `json:"created_at"`
	EvaluatedAt    time.Time `json:"evaluated_at"`
	WindowState    string    `json:"window_state"`
	ReopenRequired bool      `json:"reopen_required"`
}

func (v Assignment) Window(now time.Time) string {
	if !v.Published {
		return "draft"
	}
	if now.Before(v.OpensAt) {
		return "scheduled"
	}
	if !now.Before(v.DueAt) {
		return "closed"
	}
	return "open"
}

type AssignmentPage struct {
	Assignments []Assignment `json:"assignments"`
	NextCursor  *string      `json:"next_cursor"`
}

type AssignmentOperation struct {
	ID           string `json:"operation_id"`
	Status       string `json:"status"`
	BatchID      string `json:"batch_id"`
	AssignmentID string `json:"assignment_id"`
	Revision     uint64 `json:"revision"`
}

type AssignmentRepository interface {
	Assignments(context.Context, identity.Session, string, string, int) (AssignmentPage, error)
	Assignment(context.Context, identity.Session, string) (Assignment, error)
	CreateAssignment(context.Context, identity.Session, string, string, AssignmentInput) (AssignmentOperation, error)
	EditAssignment(context.Context, identity.Session, string, string, AssignmentInput) (AssignmentOperation, error)
	PublishAssignment(context.Context, identity.Session, string, string, uint64) (AssignmentOperation, error)
	ReopenAssignment(context.Context, identity.Session, string, string, ReopenInput) (AssignmentOperation, error)
	AssignmentOperation(context.Context, identity.Session, string) (AssignmentOperation, error)
}
