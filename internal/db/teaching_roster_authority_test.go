package db

import (
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/teaching"
)

func TestTeachingFinalClock(t *testing.T) {
	now := time.Date(2026, 11, 23, 1, 0, 0, 0, time.UTC)
	before, after := now.Add(-time.Minute), now.Add(time.Minute)
	for _, tc := range []struct {
		name   string
		change func(*teachingCut)
		want   error
	}{
		{"current", func(*teachingCut) {}, nil},
		{"access boundary", func(c *teachingCut) { c.session.AccessExpiresAt = now }, identity.ErrSessionStale},
		{"absolute boundary", func(c *teachingCut) { c.session.AbsoluteExpiresAt = now }, identity.ErrSessionStale},
		{"idle boundary", func(c *teachingCut) { c.session.IdleExpiresAt = now }, identity.ErrSessionStale},
		{"security boundary", func(c *teachingCut) { c.securityChecked = now.Add(-identity.SecurityFreshness) }, identity.ErrSecurityUnavailable},
		{"future security", func(c *teachingCut) { c.securityChecked = after }, identity.ErrSecurityUnavailable},
		{"assignment boundary", func(c *teachingCut) { c.assignments[0][0].end = &now }, teaching.ErrNotFound},
		{"another assignment covers scope", func(c *teachingCut) { c.assignments[0] = append(c.assignments[0], teachingWindow{before, &now}) }, nil},
		{"each scope required", func(c *teachingCut) { c.assignments = append(c.assignments, []teachingWindow{{before, &now}}) }, teaching.ErrNotFound},
		{"substitute boundary", func(c *teachingCut) { c.substitutes[0].end = &now }, teaching.ErrNotFound},
		{"future substitute", func(c *teachingCut) { c.substitutes[0].start = after }, teaching.ErrNotFound},
		{"enrollment boundary", func(c *teachingCut) { c.enrollments[0].end = &now }, identity.ErrForbidden},
		{"each enrollment required", func(c *teachingCut) { c.enrollments = append(c.enrollments, teachingWindow{before, &now}) }, identity.ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cut := &teachingCut{
				session:         identity.Session{AccessExpiresAt: after, AbsoluteExpiresAt: after, IdleExpiresAt: after},
				securityChecked: before,
				assignments:     [][]teachingWindow{{{before, &after}}},
				substitutes:     []teachingWindow{{before, &after}},
				enrollments:     []teachingWindow{{before, &after}},
			}
			tc.change(cut)
			if err := cut.validAt(now); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestTeachingDeliveryClockIncludesElapsedWait(t *testing.T) {
	dbClock := time.Date(2026, 11, 23, 1, 0, 0, 0, time.UTC)
	boundary := dbClock.Add(time.Second)
	cut := &teachingCut{
		session:         identity.Session{AccessExpiresAt: boundary, AbsoluteExpiresAt: boundary, IdleExpiresAt: boundary},
		securityChecked: dbClock,
		clockAt:         dbClock,
		clockStarted:    time.Now().Add(-2 * time.Second),
	}
	if err := cut.validAt(dbClock); err != nil {
		t.Fatal("positive at DB read", err)
	}
	if err := cut.delivered(); !errors.Is(err, identity.ErrSessionStale) {
		t.Fatal("expired during commit wait", err)
	}
	cut.clockStarted = time.Now()
	if err := cut.delivered(); err != nil {
		t.Fatal("current delivery", err)
	}
	if err := (*teachingCut)(nil).delivered(); !errors.Is(err, teaching.ErrUnavailable) {
		t.Fatal("missing clock", err)
	}
}
