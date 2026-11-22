package announcements

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type Scope struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
type Change struct {
	Kind, Key, ID, Title, Body string
	Category                   string `json:",omitempty"`
	Scope                      Scope
	ExpectedRevision           uint64
}

func (s Scope) Validate() error {
	if s.Kind == "platform" && s.ID == "" || (s.Kind == "course" || s.Kind == "batch") && discussions.ValidID(s.ID) {
		return nil
	}
	return ErrValidation
}
func (c Change) Validate() error {
	if !discussions.ValidID(c.Key) || c.Scope.Validate() != nil {
		return ErrValidation
	}
	if c.Kind == "create" {
		if c.ID != "" || c.ExpectedRevision != 0 {
			return ErrValidation
		}
	} else if !discussions.ValidID(c.ID) || c.ExpectedRevision == 0 || c.ExpectedRevision > 1<<53-1 {
		return ErrValidation
	}
	switch c.Kind {
	case "create", "edit":
		if c.Category != "" || !discussions.ValidText(c.Title, 160) || !discussions.ValidText(c.Body, 4000) {
			return ErrValidation
		}
	case "publish":
		if c.Title != "" || c.Body != "" || !ValidCategory(c.Category) {
			return ErrValidation
		}
	default:
		return ErrValidation
	}
	return nil
}

const HeldUnclassified = "held_unclassified"

func ValidCategory(category string) bool {
	return category == "operational" || category == "promotional"
}

var ErrValidation = discussions.ErrValidation
var ErrConflict = discussions.ErrConflict
var ErrNotFound = discussions.ErrNotFound
var ErrUnavailable = discussions.ErrUnavailable

type Announcement struct {
	ID          string       `json:"id"`
	Scope       Scope        `json:"scope"`
	Title       string       `json:"title"`
	Body        string       `json:"body"`
	Revision    uint64       `json:"revision"`
	CreatedAt   time.Time    `json:"created_at"`
	Publication *Publication `json:"publication"`
}
type Publication struct {
	Category       string    `json:"category"`
	EventID        string    `json:"event_id"`
	Revision       uint64    `json:"revision"`
	RecipientCount int       `json:"recipient_count"`
	CreatedAt      time.Time `json:"created_at"`
	DeliveryStatus string    `json:"delivery_status"`
}
type Receipt struct {
	ID          string       `json:"id"`
	Revision    uint64       `json:"revision"`
	Publication *Publication `json:"publication"`
}
type Notice struct {
	Category       string    `json:"category"`
	EventID        string    `json:"event_id"`
	AnnouncementID string    `json:"announcement_id"`
	Revision       uint64    `json:"revision"`
	Scope          Scope     `json:"scope"`
	Title          string    `json:"title"`
	Body           string    `json:"body"`
	CreatedAt      time.Time `json:"created_at"`
}
type ScopeChoice struct {
	Scope Scope  `json:"scope"`
	Label string `json:"label"`
}
type Repository interface {
	Scopes(context.Context, identity.Session, string, discussions.Query) (discussions.Page[ScopeChoice], error)
	List(context.Context, identity.Session, Scope, discussions.Query) (discussions.Page[Announcement], error)
	History(context.Context, identity.Session, string, discussions.Query) (discussions.Page[Announcement], error)
	Change(context.Context, identity.Session, Change) (Receipt, error)
	Notices(context.Context, identity.Session, discussions.Query) (discussions.Page[Notice], error)
	Notice(context.Context, identity.Session, string) (Notice, error)
}
