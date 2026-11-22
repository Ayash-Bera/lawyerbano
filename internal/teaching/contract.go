package teaching

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

var (
	ErrValidation  = errors.New("invalid teaching request")
	ErrNotFound    = errors.New("teaching scope not found")
	ErrUnavailable = errors.New("teaching unavailable")
)

const MaxPageSize = 50

type Query struct {
	Limit int
	After string
}

func ValidID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func (q Query) Validate() error {
	if q.Limit < 1 || q.Limit > MaxPageSize || q.After != "" && !ValidID(q.After) {
		return ErrValidation
	}
	return nil
}

type Batch struct {
	ID       string `json:"id"`
	CourseID string `json:"course_id"`
	Title    string `json:"title"`
}

type Class struct {
	ID       string    `json:"id"`
	CourseID string    `json:"course_id"`
	BatchID  string    `json:"batch_id"`
	Title    string    `json:"title"`
	StartsAt time.Time `json:"starts_at"`
	EndsAt   time.Time `json:"ends_at"`
}

type Learner struct {
	AccountID string `json:"account_id"`
	Name      string `json:"name"`
}

type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}

type RosterPage struct {
	Page[Learner]
	BatchID string  `json:"batch_id"`
	ClassID *string `json:"class_id"`
}

type Repository interface {
	Batches(context.Context, identity.Session, Query) (Page[Batch], error)
	Classes(context.Context, identity.Session, Query) (Page[Class], error)
	BatchRoster(context.Context, identity.Session, string, Query) (RosterPage, error)
	ClassRoster(context.Context, identity.Session, string, string, Query) (RosterPage, error)
}
