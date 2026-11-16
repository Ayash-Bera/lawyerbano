package catalog

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	CourseAccessYears         = 5
	ClassAttendancePercent    = 45
	CertificateClassesPercent = 45
)

type PublicationBlocker struct {
	Code  string `json:"code"`
	Field string `json:"field"`
}

type CourseInput struct {
	ID, Slug, Title, Summary, Description, ContentApprovalRef string
}

type BatchInput struct {
	ID, CourseID, Title                 string
	StartsAt, SalesOpenAt, SalesCloseAt time.Time
	EndsAt                              *time.Time
}

// Approval references identify evidence resolved by the caller, not user assertions.
type PriceVersionFacts struct {
	ID, BatchID, TaxApprovalRef, Currency string
	TotalPaise                            int64
	TaxInclusive                          bool
}

type PolicyVersionFacts struct {
	ID, CourseID, Terms, ApprovalRef string
}

type InstructorFacts struct {
	AccountID, CourseID, BatchID, Role string
	Exists, Blocked                    bool
	StartsAt, EndsAt, RevokedAt        time.Time
}

// Callers resolve current ancestry, versions and approvals under their write fence.
// Successful validation supplies no authorization or provider readiness evidence.
type PublicationInput struct {
	Course                                  CourseInput
	Batch                                   BatchInput
	CoursePublished                         bool
	Price                                   PriceVersionFacts
	Policy                                  PolicyVersionFacts
	Instructors                             []InstructorFacts
	ScheduleDisclosure, ScheduleApprovalRef string
	HasHeldClasses                          bool
}

func ValidateCourseDraft(c CourseInput) []PublicationBlocker {
	b := textBlockers(nil, c.ID, "id", "", 0)
	b = textBlockers(b, c.Slug, "slug", "required", 120)
	if c.Slug != "" && !SlugPattern.MatchString(c.Slug) {
		b = append(b, PublicationBlocker{"invalid_slug", "slug"})
	}
	b = textBlockers(b, c.Title, "title", "required", 200)
	b = textBlockers(b, c.Summary, "summary", "", 1000)
	b = textBlockers(b, c.Description, "description", "", 20000)
	return textBlockers(b, c.ContentApprovalRef, "content_approval_ref", "", 500)
}

func ValidateBatchDraft(v BatchInput) []PublicationBlocker {
	b := textBlockers(nil, v.ID, "id", "", 0)
	b = textBlockers(b, v.CourseID, "course_id", "required", 0)
	b = textBlockers(b, v.Title, "title", "required", 200)
	for _, field := range []struct {
		name  string
		value time.Time
	}{{"starts_at", v.StartsAt}, {"sales_open_at", v.SalesOpenAt}, {"sales_close_at", v.SalesCloseAt}} {
		if field.value.IsZero() {
			b = append(b, PublicationBlocker{"required", field.name})
		}
	}
	if !v.SalesOpenAt.IsZero() && !v.SalesCloseAt.IsZero() && !v.SalesOpenAt.Before(v.SalesCloseAt) {
		b = append(b, PublicationBlocker{"invalid_window", "sales_close_at"})
	}
	if v.EndsAt != nil && !v.StartsAt.IsZero() && !v.EndsAt.After(v.StartsAt) {
		b = append(b, PublicationBlocker{"invalid_window", "ends_at"})
	}
	return b
}

func CoursePublicationBlockers(c CourseInput) []PublicationBlocker {
	b := ValidateCourseDraft(c)
	b = requiredText(b, c.Summary, "summary", "required")
	b = requiredText(b, c.Description, "description", "required")
	return requiredText(b, c.ContentApprovalRef, "content_approval_ref", "approval_required")
}

func BatchPublicationBlockers(p PublicationInput, now time.Time) []PublicationBlocker {
	if now.IsZero() {
		return []PublicationBlocker{{"invalid_now", "now"}}
	}
	b := prefixBlockers(CoursePublicationBlockers(p.Course), "course.")
	b = append(b, prefixBlockers(ValidateBatchDraft(p.Batch), "batch.")...)
	b = requiredText(b, p.Course.ID, "course.id", "required")
	b = requiredText(b, p.Batch.ID, "batch.id", "required")
	if !p.CoursePublished {
		b = append(b, PublicationBlocker{"course_unpublished", "course.published"})
	}
	if p.Batch.CourseID != p.Course.ID {
		b = append(b, PublicationBlocker{"reference_mismatch", "batch.course_id"})
	}
	if !p.Batch.StartsAt.IsZero() && !p.Batch.StartsAt.After(now) {
		b = append(b, PublicationBlocker{"start_not_future", "batch.starts_at"})
	}
	if !p.Batch.SalesCloseAt.IsZero() && !p.Batch.SalesCloseAt.After(now) {
		b = append(b, PublicationBlocker{"sale_closed", "batch.sales_close_at"})
	}
	if !p.Batch.StartsAt.IsZero() && p.Batch.SalesCloseAt.After(p.Batch.StartsAt) {
		b = append(b, PublicationBlocker{"sale_after_start", "batch.sales_close_at"})
	}
	if p.HasHeldClasses {
		b = append(b, PublicationBlocker{"classes_already_held", "held_classes"})
	}
	b = textBlockers(b, p.Price.ID, "price.id", "required", 0)
	b = textBlockers(b, p.Price.BatchID, "price.batch_id", "", 0)
	if p.Price.BatchID != p.Batch.ID {
		b = append(b, PublicationBlocker{"reference_mismatch", "price.batch_id"})
	}
	if p.Price.TotalPaise < 1 || p.Price.TotalPaise > 9000000000000000 {
		b = append(b, PublicationBlocker{"invalid_amount", "price.total_paise"})
	}
	b = textBlockers(b, p.Price.Currency, "price.currency", "", 0)
	if p.Price.Currency != "INR" {
		b = append(b, PublicationBlocker{"invalid_currency", "price.currency"})
	}
	if !p.Price.TaxInclusive {
		b = append(b, PublicationBlocker{"tax_not_inclusive", "price.tax_inclusive"})
	}
	b = textBlockers(b, p.Price.TaxApprovalRef, "price.tax_approval_ref", "approval_required", 500)
	b = textBlockers(b, p.Policy.ID, "policy.id", "required", 0)
	b = textBlockers(b, p.Policy.CourseID, "policy.course_id", "", 0)
	if p.Policy.CourseID != p.Course.ID {
		b = append(b, PublicationBlocker{"reference_mismatch", "policy.course_id"})
	}
	b = textBlockers(b, p.Policy.Terms, "policy.terms", "required", 20000)
	b = textBlockers(b, p.Policy.ApprovalRef, "policy.approval_ref", "approval_required", 500)
	b = textBlockers(b, p.ScheduleDisclosure, "schedule_disclosure", "required", 4000)
	b = textBlockers(b, p.ScheduleApprovalRef, "schedule_approval_ref", "approval_required", 500)
	for index, i := range p.Instructors {
		prefix := "instructors[" + strconv.Itoa(index) + "]."
		b = textBlockers(b, i.AccountID, prefix+"account_id", "", 0)
		b = textBlockers(b, i.CourseID, prefix+"course_id", "", 0)
		b = textBlockers(b, i.BatchID, prefix+"batch_id", "", 0)
		b = textBlockers(b, i.Role, prefix+"role", "", 0)
	}
	if !hasInstructor(p) {
		b = append(b, PublicationBlocker{"instructor_required", "instructors"})
	}
	return b
}

func hasInstructor(p PublicationInput) bool {
	if strings.TrimSpace(p.Course.ID) == "" || strings.TrimSpace(p.Batch.ID) == "" || p.Batch.StartsAt.IsZero() {
		return false
	}
	for _, i := range p.Instructors {
		if strings.TrimSpace(i.AccountID) == "" || !i.Exists || i.Blocked || i.Role != "instructor" || !i.RevokedAt.IsZero() {
			continue
		}
		if i.CourseID != p.Course.ID || i.BatchID != "" && i.BatchID != p.Batch.ID {
			continue
		}
		if i.StartsAt.IsZero() || i.StartsAt.After(p.Batch.StartsAt) || !i.EndsAt.IsZero() && !i.EndsAt.After(p.Batch.StartsAt) {
			continue
		}
		return true
	}
	return false
}

func textBlockers(b []PublicationBlocker, value, field, requiredCode string, limit int) []PublicationBlocker {
	if strings.ContainsRune(value, 0) {
		b = append(b, PublicationBlocker{"invalid_text", field})
	}
	b = requiredText(b, value, field, requiredCode)
	if limit > 0 && utf8.RuneCountInString(value) > limit {
		b = append(b, PublicationBlocker{"too_long", field})
	}
	return b
}

func requiredText(b []PublicationBlocker, value, field, requiredCode string) []PublicationBlocker {
	if requiredCode != "" && strings.TrimSpace(value) == "" {
		b = append(b, PublicationBlocker{requiredCode, field})
	}
	return b
}

func prefixBlockers(b []PublicationBlocker, prefix string) []PublicationBlocker {
	for i := range b {
		b[i].Field = prefix + b[i].Field
	}
	return b
}
