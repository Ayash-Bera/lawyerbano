package scheduling

import (
	"encoding/json"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
)

const (
	PrepareWindow   = 30 * time.Minute
	MaximumDuration = 8 * time.Hour
)

func ValidateChange(c Change) error {
	substitute := ""
	if c.Proposal.SubstituteID != nil {
		substitute = *c.Proposal.SubstituteID
	}
	if !encodedWithinLimit(c, c.OperationID, c.Kind, c.ClassID, c.BatchID, c.Reason, c.Proposal.Title, c.Proposal.HostAccountID, c.Proposal.InstructorID, substitute) ||
		!canonicalID(c.OperationID) || !boundedText(c.Reason, 3, 500) || (c.BatchID != "" && !canonicalID(c.BatchID)) {
		return live.ErrValidation
	}
	switch c.Kind {
	case "create":
		if c.ClassID != "" || c.ExpectedRevision != 0 || !canonicalID(c.BatchID) {
			return live.ErrValidation
		}
	case "reschedule", "cancel", "replace", "substitute", "reconcile":
		if !canonicalID(c.ClassID) || c.ExpectedRevision == 0 {
			return live.ErrValidation
		}
	default:
		return live.ErrValidation
	}
	if c.Kind != "substitute" && (!c.EffectiveFrom.IsZero() || !c.EffectiveUntil.IsZero()) {
		return live.ErrValidation
	}
	switch c.Kind {
	case "create", "reschedule", "replace":
		if !boundedText(c.Proposal.Title, 1, 200) || !canonicalID(c.Proposal.HostAccountID) || !canonicalID(c.Proposal.InstructorID) || !validSubstitute(c.Proposal) {
			return live.ErrValidation
		}
		if _, _, err := Occupancy(c.Proposal); err != nil {
			return err
		}
	case "substitute":
		unused := c.Proposal
		unused.SubstituteID = nil
		if !emptyProposal(unused) || c.EffectiveFrom.IsZero() || c.EffectiveUntil.IsZero() || !c.EffectiveUntil.After(c.EffectiveFrom) || !validSubstitute(c.Proposal) {
			return live.ErrValidation
		}
	case "cancel", "reconcile":
		if !emptyProposal(c.Proposal) {
			return live.ErrValidation
		}
	}
	return nil
}

func ValidateHostChange(c HostChange) error {
	if !encodedWithinLimit(c, c.AccountID, c.ProviderUserID, c.Label, c.Reason) || !canonicalID(c.AccountID) ||
		!boundedText(c.Label, 1, 120) || !boundedText(c.Reason, 3, 500) ||
		len(c.ProviderUserID) == 0 || len(c.ProviderUserID) > 256 || !utf8.ValidString(c.ProviderUserID) ||
		strings.ContainsRune(c.ProviderUserID, 0) || strings.ContainsFunc(c.ProviderUserID, unicode.IsSpace) {
		return live.ErrValidation
	}
	return nil
}

func Occupancy(p Proposal) (time.Time, time.Time, error) {
	if !utcMinute(p.StartsAt) || !utcMinute(p.EndsAt) || !p.EndsAt.After(p.StartsAt) || p.EndsAt.Sub(p.StartsAt) > MaximumDuration {
		return time.Time{}, time.Time{}, live.ErrValidation
	}
	return p.StartsAt.Add(-PrepareWindow).UTC(), p.EndsAt.UTC(), nil
}

func Overlaps(aStart, aEnd, bStart, bEnd time.Time) bool {
	return aStart.Before(aEnd) && bStart.Before(bEnd) && aStart.Before(bEnd) && bStart.Before(aEnd)
}

func EvaluateCapacity(purchased *int, students, staff int) Capacity {
	c := Capacity{EntitledStudents: &students, StaffConnections: staff, Status: "unknown"}
	if purchased == nil {
		return c
	}
	value := *purchased
	c.Purchased = &value
	if value < 0 || students < 0 || staff < 0 {
		return c
	}
	c.Status = "ready"
	if students > value || staff > value-students {
		c.Status = "insufficient"
	}
	return c
}

func utcMinute(t time.Time) bool {
	_, offset := t.Zone()
	return !t.IsZero() && offset == 0 && t.Second() == 0 && t.Nanosecond() == 0
}

func canonicalID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func boundedText(value string, min, max int) bool {
	n := utf8.RuneCountInString(value)
	return utf8.ValidString(value) && !strings.ContainsRune(value, 0) && strings.TrimSpace(value) != "" && n >= min && n <= max
}

func validSubstitute(p Proposal) bool {
	return p.SubstituteID == nil || (canonicalID(*p.SubstituteID) && *p.SubstituteID != p.InstructorID)
}

func emptyProposal(p Proposal) bool {
	return p.Title == "" && p.StartsAt.IsZero() && p.EndsAt.IsZero() && p.HostAccountID == "" && p.InstructorID == "" && p.SubstituteID == nil
}

func encodedWithinLimit(value any, fields ...string) bool {
	remaining := 16 << 10
	for _, field := range fields {
		if len(field) > remaining {
			return false
		}
		remaining -= len(field)
	}
	raw, err := json.Marshal(value)
	return err == nil && len(raw) <= 16<<10
}
