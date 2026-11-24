package offers

import (
	"context"
	"errors"
	"testing"
	"time"
)

func offerFixture() (Snapshot, time.Time) {
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	return Snapshot{
		Binding:         Binding{CourseID: "10000000-0000-4000-8000-000000000001", BatchID: "10000000-0000-4000-8000-000000000002", PriceVersionID: "10000000-0000-4000-8000-000000000003", PolicyVersionID: "10000000-0000-4000-8000-000000000004", CourseRevision: 2, BatchRevision: 3},
		CoursePublished: true, BatchPublished: true,
		ObservedAt: now.Add(-time.Minute), ValidUntil: now.Add(4 * time.Hour),
		SalesOpenAt: now.Add(-time.Hour), SalesCloseAt: now.Add(time.Hour), FirstClassAt: now.Add(2 * time.Hour),
	}, now
}

func TestDefaultOfferCutoff(t *testing.T) {
	for _, firstClassCutoff := range []bool{false, true} {
		s, _ := offerFixture()
		if firstClassCutoff {
			s.SalesCloseAt = s.FirstClassAt
		}
		for _, tc := range []struct {
			name  string
			delta time.Duration
			state State
		}{{"before", -time.Nanosecond, Open}, {"equal", 0, Closed}, {"after", time.Nanosecond, Closed}} {
			t.Run(tc.name+map[bool]string{true: " first class", false: " sale cutoff"}[firstClassCutoff], func(t *testing.T) {
				d := Evaluate(s, s.Binding, s.SalesCloseAt.Add(tc.delta))
				if d.State != tc.state || d.CanRequestQuote != (tc.state == Open) || !d.EffectiveSalesCloseAt.Equal(s.SalesCloseAt) {
					t.Fatalf("cutoff decision: %+v", d)
				}
			})
		}
	}
}

func TestOfferCurrentnessAndPublication(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Snapshot, *Binding, *time.Time)
		state  State
	}{
		{"open", func(*Snapshot, *Binding, *time.Time) {}, Open},
		{"upcoming", func(s *Snapshot, _ *Binding, now *time.Time) { s.SalesOpenAt = now.Add(time.Minute) }, Upcoming},
		{"early held class", func(s *Snapshot, _ *Binding, _ *time.Time) { s.HasHeldClasses = true }, Closed},
		{"course unpublished", func(s *Snapshot, _ *Binding, _ *time.Time) { s.CoursePublished = false }, Unavailable},
		{"batch unpublished", func(s *Snapshot, _ *Binding, _ *time.Time) { s.BatchPublished = false }, Unavailable},
		{"canceled", func(s *Snapshot, _ *Binding, _ *time.Time) { s.Canceled = true }, Unavailable},
		{"stale at boundary", func(s *Snapshot, _ *Binding, now *time.Time) { s.ValidUntil = *now }, Unavailable},
		{"future observation", func(s *Snapshot, _ *Binding, now *time.Time) { s.ObservedAt = now.Add(time.Nanosecond) }, Unavailable},
		{"missing observation", func(s *Snapshot, _ *Binding, _ *time.Time) { s.ObservedAt = time.Time{} }, Unavailable},
		{"missing validity", func(s *Snapshot, _ *Binding, _ *time.Time) { s.ValidUntil = time.Time{} }, Unavailable},
		{"unknown first class", func(s *Snapshot, _ *Binding, _ *time.Time) { s.FirstClassAt = time.Time{} }, Unavailable},
		{"after-start configuration", func(s *Snapshot, _ *Binding, _ *time.Time) { s.SalesCloseAt = s.FirstClassAt.Add(time.Nanosecond) }, Unavailable},
		{"empty window", func(s *Snapshot, _ *Binding, _ *time.Time) { s.SalesOpenAt = s.SalesCloseAt }, Unavailable},
		{"changed course", func(s *Snapshot, _ *Binding, _ *time.Time) { s.CourseID = s.BatchID }, Unavailable},
		{"changed batch", func(s *Snapshot, _ *Binding, _ *time.Time) { s.BatchID = s.CourseID }, Unavailable},
		{"changed price", func(s *Snapshot, _ *Binding, _ *time.Time) { s.PriceVersionID = s.PolicyVersionID }, Unavailable},
		{"changed policy", func(s *Snapshot, _ *Binding, _ *time.Time) { s.PolicyVersionID = s.PriceVersionID }, Unavailable},
		{"changed course revision", func(s *Snapshot, _ *Binding, _ *time.Time) { s.CourseRevision++ }, Unavailable},
		{"changed batch revision", func(s *Snapshot, _ *Binding, _ *time.Time) { s.BatchRevision++ }, Unavailable},
		{"invalid requested binding", func(_ *Snapshot, b *Binding, _ *time.Time) { b.BatchID = "not-a-batch" }, Unavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, now := offerFixture()
			b := s.Binding
			tc.change(&s, &b, &now)
			original := s
			d := Evaluate(s, b, now)
			if d.State != tc.state || d.CanRequestQuote != (tc.state == Open) || s != original {
				t.Fatalf("decision %+v; snapshot mutated=%v", d, s != original)
			}
		})
	}
}

func TestOfferReadWaitRechecksOriginalClock(t *testing.T) {
	for _, expiry := range []string{"sale", "snapshot"} {
		t.Run(expiry, func(t *testing.T) {
			s, now := offerFixture()
			entered, release := make(chan struct{}), make(chan struct{})
			result := make(chan Decision, 1)
			service := Service{Now: func() time.Time { return now }, ReadSnapshot: func(context.Context, Binding) (Snapshot, error) {
				close(entered)
				<-release
				return s, nil
			}}
			go func() {
				d, err := service.Decision(context.Background(), s.Binding)
				if err != nil {
					t.Error(err)
				}
				result <- d
			}()
			<-entered
			want := Closed
			now = s.SalesCloseAt
			if expiry == "snapshot" {
				now, want = s.ValidUntil, Unavailable
			}
			close(release)
			d := <-result
			if d.State != want || d.CanRequestQuote {
				t.Fatalf("post-wait decision: %+v", d)
			}
		})
	}
}

func TestOfferReadRefusesFailureAndCancellation(t *testing.T) {
	s, now := offerFixture()
	failed := errors.New("synthetic read failure")
	service := Service{Now: func() time.Time { return now }, ReadSnapshot: func(context.Context, Binding) (Snapshot, error) { return s, failed }}
	if _, err := service.Decision(context.Background(), s.Binding); !errors.Is(err, failed) {
		t.Fatalf("read failure: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	service.ReadSnapshot = func(context.Context, Binding) (Snapshot, error) { cancel(); return s, nil }
	if _, err := service.Decision(ctx, s.Binding); !errors.Is(err, context.Canceled) {
		t.Fatalf("post-read cancellation: %v", err)
	}
	if _, err := (Service{}).Decision(context.Background(), s.Binding); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing reader: %v", err)
	}
}
