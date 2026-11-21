package discussions

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

var ErrValidation = errors.New("invalid discussion request")
var ErrConflict = errors.New("discussion revision or command conflict")
var ErrNotFound = errors.New("discussion not found")
var ErrUnavailable = errors.New("discussion unavailable")

type Change struct {
	Kind, Key, BatchID, QuestionID, ReplyID, Title, Body, Reason string
	ExpectedRevision                                             uint64
	Hidden                                                       bool
}

func ValidID(v string) bool {
	u, e := uuid.Parse(v)
	return e == nil && u != uuid.Nil && u.String() == v
}
func ValidText(v string, max int) bool {
	if !utf8.ValidString(v) || strings.TrimSpace(v) == "" || utf8.RuneCountInString(v) > max {
		return false
	}
	for _, r := range v {
		if unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r' {
			return false
		}
	}
	return true
}
func (c Change) Validate() error {
	if !ValidID(c.Key) || !ValidID(c.BatchID) {
		return ErrValidation
	}
	if c.Kind == "ask" {
		if c.ExpectedRevision != 0 || c.QuestionID != "" || c.ReplyID != "" || !ValidText(c.Title, 160) || !ValidText(c.Body, 4000) || c.Reason != "" || c.Hidden {
			return ErrValidation
		}
		return nil
	}
	if !ValidID(c.QuestionID) || c.ExpectedRevision == 0 || c.ExpectedRevision > 1<<53-1 {
		return ErrValidation
	}
	switch c.Kind {
	case "edit":
		if c.ReplyID != "" || !ValidText(c.Title, 160) || !ValidText(c.Body, 4000) || c.Reason != "" || c.Hidden {
			return ErrValidation
		}
	case "reply":
		if c.ReplyID != "" || c.Title != "" || !ValidText(c.Body, 4000) || c.Reason != "" || c.Hidden {
			return ErrValidation
		}
	case "edit_reply":
		if !ValidID(c.ReplyID) || c.Title != "" || !ValidText(c.Body, 4000) || c.Reason != "" || c.Hidden {
			return ErrValidation
		}
	case "moderate":
		if c.ReplyID != "" && !ValidID(c.ReplyID) || !ValidText(c.Reason, 1000) || c.Title != "" || c.Body != "" {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return nil
}

type Query struct {
	After  string
	Limit  int
	Hidden bool
}

func (q Query) Validate() error {
	if q.Limit < 1 || q.Limit > 100 || q.After != "" && !ValidID(q.After) {
		return ErrValidation
	}
	return nil
}

type Actions struct {
	Edit     bool `json:"edit"`
	Reply    bool `json:"reply"`
	Moderate bool `json:"moderate"`
}
type Question struct {
	ID        string    `json:"id"`
	BatchID   string    `json:"batch_id"`
	OwnerID   string    `json:"owner_id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Revision  uint64    `json:"revision"`
	Hidden    bool      `json:"hidden"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Actions   Actions   `json:"allowed_actions"`
}
type Reply struct {
	ID         string    `json:"id"`
	QuestionID string    `json:"question_id"`
	BatchID    string    `json:"batch_id"`
	AuthorID   string    `json:"author_id"`
	Body       string    `json:"body"`
	Hidden     bool      `json:"hidden"`
	CreatedAt  time.Time `json:"created_at"`
	CanEdit    bool      `json:"can_edit"`
}
type History struct {
	ID         string    `json:"id"`
	QuestionID string    `json:"question_id"`
	ReplyID    *string   `json:"reply_id"`
	ActorID    string    `json:"actor_id"`
	Kind       string    `json:"kind"`
	Revision   uint64    `json:"revision"`
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	Hidden     bool      `json:"hidden"`
	Reason     string    `json:"reason"`
	CreatedAt  time.Time `json:"created_at"`
}
type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"next_cursor"`
}
type Batch struct {
	ID       string `json:"id"`
	CourseID string `json:"course_id"`
	Title    string `json:"title"`
}
type Receipt struct {
	QuestionID string  `json:"question_id"`
	ReplyID    *string `json:"reply_id"`
	Revision   uint64  `json:"revision"`
}
type Repository interface {
	Batches(context.Context, identity.Session, Query) (Page[Batch], error)
	Questions(context.Context, identity.Session, string, Query) (Page[Question], error)
	Question(context.Context, identity.Session, string, string) (Question, error)
	Replies(context.Context, identity.Session, string, string, Query) (Page[Reply], error)
	History(context.Context, identity.Session, string, string, Query) (Page[History], error)
	Change(context.Context, identity.Session, Change) (Receipt, error)
}
