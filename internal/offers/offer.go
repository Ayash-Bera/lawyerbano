package offers

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"
)

var ErrUnavailable = errors.New("public offer unavailable")

var canonicalID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type Binding struct {
	CourseID        string `json:"course_id"`
	BatchID         string `json:"batch_id"`
	PriceVersionID  string `json:"price_version_id"`
	PolicyVersionID string `json:"policy_version_id"`
	CourseRevision  uint64 `json:"course_revision"`
	BatchRevision   uint64 `json:"batch_revision"`
}

func (b Binding) valid() bool {
	for _, id := range []string{b.CourseID, b.BatchID, b.PriceVersionID, b.PolicyVersionID} {
		if !canonicalID.MatchString(id) || id == "00000000-0000-0000-0000-000000000000" {
			return false
		}
	}
	return b.CourseRevision > 0 && b.BatchRevision > 0 && b.CourseRevision <= 1<<53-1 && b.BatchRevision <= 1<<53-1
}

// The repository supplies current facts under its publication and schedule guards.
type Snapshot struct {
	Binding
	CoursePublished, BatchPublished, Canceled, HasHeldClasses       bool
	ObservedAt, ValidUntil, SalesOpenAt, SalesCloseAt, FirstClassAt time.Time
}

type State string

const (
	Unavailable State = "unavailable"
	Upcoming    State = "upcoming"
	Open        State = "open"
	Closed      State = "closed"
)

type Decision struct {
	State                 State     `json:"state"`
	Binding               Binding   `json:"binding"`
	CanRequestQuote       bool      `json:"can_request_quote"`
	EffectiveSalesCloseAt time.Time `json:"effective_sales_close_at"`
	ServerNow             time.Time `json:"server_now"`
}

// Quote creation and admission must still revalidate the original frozen contract.
func Evaluate(s Snapshot, expected Binding, now time.Time) Decision {
	d := Decision{State: Unavailable, ServerNow: now.UTC()}
	if !expected.valid() || s.Binding != expected || now.IsZero() || s.ObservedAt.IsZero() ||
		s.ValidUntil.IsZero() || now.Before(s.ObservedAt) || !now.Before(s.ValidUntil) ||
		!s.CoursePublished || !s.BatchPublished || s.Canceled {
		return d
	}
	d.Binding = s.Binding
	if s.SalesOpenAt.IsZero() || s.SalesCloseAt.IsZero() || s.FirstClassAt.IsZero() ||
		!s.SalesOpenAt.Before(s.SalesCloseAt) || s.SalesCloseAt.After(s.FirstClassAt) {
		return d
	}
	d.EffectiveSalesCloseAt = s.SalesCloseAt.UTC()
	if s.HasHeldClasses || !now.Before(s.SalesCloseAt) || !now.Before(s.FirstClassAt) {
		d.State = Closed
		return d
	}
	if now.Before(s.SalesOpenAt) {
		d.State = Upcoming
		return d
	}
	d.State, d.CanRequestQuote = Open, true
	return d
}

type Reader func(context.Context, Binding) (Snapshot, error)

type Service struct {
	ReadSnapshot Reader
	Now          func() time.Time
}

func (s Service) Decision(ctx context.Context, expected Binding) (Decision, error) {
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	if s.ReadSnapshot == nil || !expected.valid() {
		return Decision{}, ErrUnavailable
	}
	snapshot, err := s.ReadSnapshot(ctx, expected)
	if err != nil {
		return Decision{}, fmt.Errorf("read current public offer: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Decision{}, err
	}
	clock := s.Now
	if clock == nil {
		clock = time.Now
	}
	return Evaluate(snapshot, expected, clock()), nil
}
