// Package attendance evaluates verified live intervals, never browser activity.
package attendance

import "sort"

// Interval is a half-open range of nonnegative Unix milliseconds.
type Interval struct{ StartMS, EndMS int64 }

// Evidence must describe one logical class on a common clock. Presence excludes
// waiting rooms. ParticipantVerified includes both identity and report completeness.
type Evidence struct {
	Canceled                                               bool
	TeachingVerified, MeetingVerified, ParticipantVerified bool
	Teaching, Meetings, Presence                           []Interval
}

type Status string

const (
	Present       Status = "present"
	Absent        Status = "absent"
	PendingReview Status = "pending_review"
	Excluded      Status = "excluded"
)

type Result struct {
	Status                 Status
	Reason                 string
	TeachingMS, AttendedMS int64
}

func Evaluate(e Evidence) Result {
	if e.Canceled {
		return Result{Status: Excluded, Reason: "canceled"}
	}
	if !e.TeachingVerified || !e.MeetingVerified || !e.ParticipantVerified {
		return Result{Status: PendingReview, Reason: "unverified_evidence"}
	}
	teaching, teachingOK := union(e.Teaching)
	meetings, meetingsOK := union(e.Meetings)
	presence, presenceOK := union(e.Presence)
	if !teachingOK || !meetingsOK || !presenceOK {
		return Result{Status: PendingReview, Reason: "invalid_interval"}
	}
	held := intersect(teaching, meetings)
	d := duration(held)
	if d == 0 {
		return Result{Status: PendingReview, Reason: "no_verified_teaching"}
	}
	a := duration(intersect(held, presence))
	result := Result{Status: Absent, Reason: "below_threshold", TeachingMS: d, AttendedMS: a}
	// Divide first to keep the exact integer threshold safe for large intervals.
	required := (d/100)*45 + ((d%100)*45+99)/100
	if a >= required {
		result.Status = Present
		result.Reason = "threshold_met"
	}
	return result
}

func union(input []Interval) ([]Interval, bool) {
	for _, interval := range input {
		if interval.StartMS < 0 || interval.EndMS <= interval.StartMS {
			return nil, false
		}
	}
	sorted := append([]Interval(nil), input...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].StartMS < sorted[j].StartMS })
	merged := make([]Interval, 0, len(sorted))
	for _, interval := range sorted {
		if len(merged) == 0 || interval.StartMS > merged[len(merged)-1].EndMS {
			merged = append(merged, interval)
			continue
		}
		if interval.EndMS > merged[len(merged)-1].EndMS {
			merged[len(merged)-1].EndMS = interval.EndMS
		}
	}
	return merged, true
}

func intersect(a, b []Interval) []Interval {
	var result []Interval
	for i, j := 0, 0; i < len(a) && j < len(b); {
		start, end := max(a[i].StartMS, b[j].StartMS), min(a[i].EndMS, b[j].EndMS)
		if start < end {
			result = append(result, Interval{start, end})
		}
		if a[i].EndMS < b[j].EndMS {
			i++
		} else {
			j++
		}
	}
	return result
}

func duration(intervals []Interval) int64 {
	var total int64
	// Normalized intervals are disjoint within [0, MaxInt64], bounding their sum.
	for _, interval := range intervals {
		total += interval.EndMS - interval.StartMS
	}
	return total
}
