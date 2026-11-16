package attendance

import (
	"math"
	"reflect"
	"testing"
)

func TestAttendanceUnionClippingAndThreshold(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		teaching, meetings, presence []Interval
		status                       Status
		duration, attended           int64
	}{
		{"exact 54 minutes", []Interval{{0, 7200000}}, []Interval{{0, 7200000}}, []Interval{{0, 3240000}}, Present, 7200000, 3240000},
		{"one millisecond below", []Interval{{0, 7200000}}, []Interval{{0, 7200000}}, []Interval{{0, 3239999}}, Absent, 7200000, 3239999},
		{"overlapping devices count once", []Interval{{0, 10000}}, []Interval{{0, 10000}}, []Interval{{0, 3000}, {1000, 4000}, {0, 3000}}, Absent, 10000, 4000},
		{"reconnect gaps retained", []Interval{{0, 10000}}, []Interval{{0, 10000}}, []Interval{{7000, 10000}, {0, 2000}}, Present, 10000, 5000},
		{"pause excluded", []Interval{{0, 4000}, {6000, 10000}}, []Interval{{0, 10000}}, []Interval{{3000, 7000}}, Absent, 8000, 2000},
		{"meeting outage clipped", []Interval{{0, 10000}}, []Interval{{1000, 4000}, {6000, 9000}}, []Interval{{0, 10000}}, Present, 6000, 6000},
		{"preparation and late time excluded", []Interval{{2000, 8000}}, []Interval{{0, 10000}}, []Interval{{0, 3000}, {7000, 10000}}, Absent, 6000, 2000},
		{"overlapping teaching normalized", []Interval{{5000, 10000}, {0, 6000}}, []Interval{{0, 10000}}, []Interval{{0, 4500}}, Present, 10000, 4500},
		{"complete report no joins", []Interval{{0, 10000}}, []Interval{{0, 10000}}, nil, Absent, 10000, 0},
		{"odd duration rounds required time up", []Interval{{0, 101}}, []Interval{{0, 101}}, []Interval{{0, 45}}, Absent, 101, 45},
		{"odd duration reaches threshold", []Interval{{0, 101}}, []Interval{{0, 101}}, []Interval{{0, 46}}, Present, 101, 46},
		{"large duration avoids multiplication overflow", []Interval{{0, math.MaxInt64}}, []Interval{{0, math.MaxInt64}}, []Interval{{0, math.MaxInt64}}, Present, math.MaxInt64, math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := Evidence{TeachingVerified: true, MeetingVerified: true, ParticipantVerified: true, Teaching: tc.teaching, Meetings: tc.meetings, Presence: tc.presence}
			original := append([]Interval(nil), e.Presence...)
			got := Evaluate(e)
			if got.Status != tc.status || got.TeachingMS != tc.duration || got.AttendedMS != tc.attended {
				t.Fatalf("got %+v, want %s duration=%d attended=%d", got, tc.status, tc.duration, tc.attended)
			}
			if !reflect.DeepEqual(e.Presence, original) {
				t.Fatal("evaluation changed input evidence")
			}
		})
	}
}

func TestUncertainAttendanceStaysPending(t *testing.T) {
	base := Evidence{TeachingVerified: true, MeetingVerified: true, ParticipantVerified: true, Teaching: []Interval{{0, 100}}, Meetings: []Interval{{0, 100}}, Presence: []Interval{{0, 100}}}
	for _, tc := range []struct {
		name   string
		change func(*Evidence)
		want   Status
	}{
		{"unknown boundaries", func(e *Evidence) { e.TeachingVerified = false }, PendingReview},
		{"missing meeting report", func(e *Evidence) { e.MeetingVerified = false }, PendingReview},
		{"unbound identity or incomplete report", func(e *Evidence) { e.ParticipantVerified = false }, PendingReview},
		{"never held", func(e *Evidence) { e.Meetings = nil }, PendingReview},
		{"no teaching boundaries", func(e *Evidence) { e.Teaching = nil }, PendingReview},
		{"contradictory boundary", func(e *Evidence) { e.Teaching = []Interval{{50, 40}} }, PendingReview},
		{"missing leave", func(e *Evidence) { e.Presence = []Interval{{50, 0}} }, PendingReview},
		{"zero duration", func(e *Evidence) { e.Teaching = []Interval{{0, 0}} }, PendingReview},
		{"invalid timestamp", func(e *Evidence) { e.Presence = []Interval{{-1, 10}} }, PendingReview},
		{"disjoint teaching and meeting", func(e *Evidence) { e.Meetings = []Interval{{200, 300}} }, PendingReview},
		{"canceled is excluded", func(e *Evidence) { e.Canceled = true; e.TeachingVerified = false }, Excluded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := base
			tc.change(&e)
			if got := Evaluate(e); got.Status != tc.want {
				t.Fatalf("got %+v, want %s", got, tc.want)
			}
		})
	}
}
