package notifications

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

type SourceKind string
type Category string

const (
	PurchaseEffect          SourceKind = "purchase_effect"
	AnnouncementPublication SourceKind = "announcement_publication"
	Operational             Category   = "operational"
	Promotional             Category   = "promotional"
	PromotionPolicy                    = 1
)

var (
	ErrValidation  = discussions.ErrValidation
	ErrConflict    = discussions.ErrConflict
	ErrNotFound    = discussions.ErrNotFound
	ErrUnavailable = discussions.ErrUnavailable
	ErrRateLimited = errors.New("notification request limit reached")
)

func Identity(kind SourceKind, event, recipient string) (string, error) {
	if (kind != PurchaseEffect && kind != AnnouncementPublication) || !discussions.ValidID(event) || !discussions.ValidID(recipient) {
		return "", ErrValidation
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("notification:v1:"+string(kind)+":"+event+":"+recipient+":in_app")).String(), nil
}

type Query struct {
	After string
	Limit int
}

func (q Query) Validate() error {
	if q.Limit < 1 || q.Limit > 50 || q.After != "" && !discussions.ValidID(q.After) {
		return ErrValidation
	}
	return nil
}

type Resource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
type Item struct {
	ID        string     `json:"id"`
	Category  Category   `json:"category"`
	Title     string     `json:"title"`
	Resource  Resource   `json:"resource"`
	CreatedAt time.Time  `json:"created_at"`
	ReadAt    *time.Time `json:"read_at"`
}
type Page struct {
	Items      []Item  `json:"items"`
	NextCursor *string `json:"next_cursor"`
}
type Preferences struct {
	Revision        uint64 `json:"revision"`
	PromotionsInApp bool   `json:"promotions_in_app"`
	ConsentEpoch    int64  `json:"-"`
	PushAvailable   bool   `json:"push_available"`
}
type PreferenceChange struct {
	Key              string
	ExpectedRevision uint64
	PromotionsInApp  bool
}

func (c PreferenceChange) Validate() error {
	if !discussions.ValidID(c.Key) || c.ExpectedRevision == 0 || c.ExpectedRevision >= 1<<53 {
		return ErrValidation
	}
	return nil
}

// The epoch is part of consent: restoring an older opt-in cannot renew it.
func PromotionDecision(category Category, pref Preferences, epoch int64, last *time.Time, now time.Time) string {
	if category == Operational {
		return ""
	}
	if category != Promotional {
		return "unclassified"
	}
	if pref.ConsentEpoch != epoch {
		return "consent_epoch"
	}
	if !pref.PromotionsInApp {
		return "opted_out"
	}
	if last != nil && last.After(now.Add(-24*time.Hour)) {
		return "frequency_cap"
	}
	return ""
}

type Repository interface {
	List(context.Context, identity.Session, Query) (Page, error)
	Get(context.Context, identity.Session, string) (Item, error)
	MarkRead(context.Context, identity.Session, string, string) (Item, error)
	Preferences(context.Context, identity.Session) (Preferences, error)
	ChangePreferences(context.Context, identity.Session, PreferenceChange) (Preferences, error)
}
