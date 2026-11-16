package catalog

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

var publicationNow = time.Date(2026, time.November, 16, 12, 0, 0, 0, time.UTC)

func TestPublicationBlockerHTTPFields(t *testing.T) {
	b, err := json.Marshal(PublicationBlocker{Code: "approval_required", Field: "policy.approval_ref"})
	if err != nil || string(b) != `{"code":"approval_required","field":"policy.approval_ref"}` {
		t.Fatalf("blocker JSON = %s, err = %v", b, err)
	}
}

func TestPublicationAcceptsUnicodeAndMultilineText(t *testing.T) {
	p := publicationFixture()
	p.Course.Title = "साक्ष्य विधि"
	p.Course.Description = "First line\nदूसरी पंक्ति\tSection"
	p.Policy.Terms = "Refund review\nअनुमोदित शर्तें"
	p.ScheduleDisclosure = "कक्षा का समय\nAsia/Kolkata"
	assertBlockers(t, BatchPublicationBlockers(p, publicationNow))
}

func TestPublicationRejectsNULBeforePersistence(t *testing.T) {
	for _, tc := range []struct {
		field string
		value func(*PublicationInput) *string
	}{
		{"course.id", func(p *PublicationInput) *string { return &p.Course.ID }},
		{"course.slug", func(p *PublicationInput) *string { return &p.Course.Slug }},
		{"course.title", func(p *PublicationInput) *string { return &p.Course.Title }},
		{"course.summary", func(p *PublicationInput) *string { return &p.Course.Summary }},
		{"course.description", func(p *PublicationInput) *string { return &p.Course.Description }},
		{"course.content_approval_ref", func(p *PublicationInput) *string { return &p.Course.ContentApprovalRef }},
		{"batch.id", func(p *PublicationInput) *string { return &p.Batch.ID }},
		{"batch.course_id", func(p *PublicationInput) *string { return &p.Batch.CourseID }},
		{"batch.title", func(p *PublicationInput) *string { return &p.Batch.Title }},
		{"price.id", func(p *PublicationInput) *string { return &p.Price.ID }},
		{"price.batch_id", func(p *PublicationInput) *string { return &p.Price.BatchID }},
		{"price.currency", func(p *PublicationInput) *string { return &p.Price.Currency }},
		{"price.tax_approval_ref", func(p *PublicationInput) *string { return &p.Price.TaxApprovalRef }},
		{"policy.id", func(p *PublicationInput) *string { return &p.Policy.ID }},
		{"policy.course_id", func(p *PublicationInput) *string { return &p.Policy.CourseID }},
		{"policy.terms", func(p *PublicationInput) *string { return &p.Policy.Terms }},
		{"policy.approval_ref", func(p *PublicationInput) *string { return &p.Policy.ApprovalRef }},
		{"instructors[0].account_id", func(p *PublicationInput) *string { return &p.Instructors[0].AccountID }},
		{"instructors[0].course_id", func(p *PublicationInput) *string { return &p.Instructors[0].CourseID }},
		{"instructors[0].batch_id", func(p *PublicationInput) *string { return &p.Instructors[0].BatchID }},
		{"instructors[0].role", func(p *PublicationInput) *string { return &p.Instructors[0].Role }},
		{"schedule_disclosure", func(p *PublicationInput) *string { return &p.ScheduleDisclosure }},
		{"schedule_approval_ref", func(p *PublicationInput) *string { return &p.ScheduleApprovalRef }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			p := publicationFixture()
			value := tc.value(&p)
			*value += "\x00"
			blockers := BatchPublicationBlockers(p, publicationNow)
			count := 0
			for _, b := range blockers {
				if b == (PublicationBlocker{"invalid_text", tc.field}) {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("expected one NUL blocker for %s: %#v", tc.field, blockers)
			}
		})
	}
	c := publicationFixture().Course
	c.Title += "\x00"
	assertBlockers(t, ValidateCourseDraft(c), PublicationBlocker{"invalid_text", "title"})
	b := publicationFixture().Batch
	b.Title += "\x00"
	assertBlockers(t, ValidateBatchDraft(b), PublicationBlocker{"invalid_text", "title"})
}

func publicationFixture() PublicationInput {
	start := publicationNow.Add(24 * time.Hour)
	return PublicationInput{
		Course:             CourseInput{ID: "course", Slug: "evidence", Title: "Evidence", Summary: "Evidence course", Description: "Approved curriculum", ContentApprovalRef: "content-approval"},
		Batch:              BatchInput{ID: "batch", CourseID: "course", Title: "November", StartsAt: start, SalesOpenAt: publicationNow.Add(time.Hour), SalesCloseAt: start.Add(-time.Hour)},
		CoursePublished:    true,
		Price:              PriceVersionFacts{ID: "price-v1", BatchID: "batch", TotalPaise: 125000, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "tax-approval"},
		Policy:             PolicyVersionFacts{ID: "policy-v1", CourseID: "course", Terms: "Approved refund terms", ApprovalRef: "policy-approval"},
		Instructors:        []InstructorFacts{{AccountID: "teacher", CourseID: "course", BatchID: "batch", Role: "instructor", Exists: true, StartsAt: start}},
		ScheduleDisclosure: "Approved future class schedule in Asia/Kolkata", ScheduleApprovalRef: "schedule-approval",
	}
}

func assertBlockers(t *testing.T, got []PublicationBlocker, want ...PublicationBlocker) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("blockers = %#v, want %#v", got, want)
	}
}

func TestCourseDraftBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*CourseInput)
		want []PublicationBlocker
	}{
		{"unfinished draft", func(c *CourseInput) { c.ID, c.Summary, c.Description, c.ContentApprovalRef = "", "", "", "" }, nil},
		{"blank title", func(c *CourseInput) { c.Title = " \t" }, []PublicationBlocker{{"required", "title"}}},
		{"unicode title limit", func(c *CourseInput) { c.Title = strings.Repeat("अ", 200) }, nil},
		{"unicode title overflow", func(c *CourseInput) { c.Title = strings.Repeat("अ", 201) }, []PublicationBlocker{{"too_long", "title"}}},
		{"missing slug", func(c *CourseInput) { c.Slug = "" }, []PublicationBlocker{{"required", "slug"}}},
		{"invalid slug", func(c *CourseInput) { c.Slug = "Evidence--Law" }, []PublicationBlocker{{"invalid_slug", "slug"}}},
		{"slug limit", func(c *CourseInput) { c.Slug = strings.Repeat("a", 120) }, nil},
		{"slug overflow", func(c *CourseInput) { c.Slug = strings.Repeat("a", 121) }, []PublicationBlocker{{"too_long", "slug"}}},
		{"summary limit", func(c *CourseInput) { c.Summary = strings.Repeat("अ", 1000) }, nil},
		{"summary overflow", func(c *CourseInput) { c.Summary = strings.Repeat("a", 1001) }, []PublicationBlocker{{"too_long", "summary"}}},
		{"description limit", func(c *CourseInput) { c.Description = strings.Repeat("a", 20000) }, nil},
		{"description overflow", func(c *CourseInput) { c.Description = strings.Repeat("a", 20001) }, []PublicationBlocker{{"too_long", "description"}}},
		{"approval limit", func(c *CourseInput) { c.ContentApprovalRef = strings.Repeat("a", 500) }, nil},
		{"approval overflow", func(c *CourseInput) { c.ContentApprovalRef = strings.Repeat("a", 501) }, []PublicationBlocker{{"too_long", "content_approval_ref"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := publicationFixture().Course
			tc.edit(&c)
			assertBlockers(t, ValidateCourseDraft(c), tc.want...)
		})
	}
}

func TestBatchDraftBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*BatchInput)
		want []PublicationBlocker
	}{
		{"unpublished draft", func(b *BatchInput) { b.ID = ""; b.SalesCloseAt = b.StartsAt.Add(time.Hour) }, nil},
		{"missing parent", func(b *BatchInput) { b.CourseID = " " }, []PublicationBlocker{{"required", "course_id"}}},
		{"blank title", func(b *BatchInput) { b.Title = "\n" }, []PublicationBlocker{{"required", "title"}}},
		{"title limit", func(b *BatchInput) { b.Title = strings.Repeat("अ", 200) }, nil},
		{"title overflow", func(b *BatchInput) { b.Title = strings.Repeat("a", 201) }, []PublicationBlocker{{"too_long", "title"}}},
		{"missing start", func(b *BatchInput) { b.StartsAt = time.Time{} }, []PublicationBlocker{{"required", "starts_at"}}},
		{"missing sale open", func(b *BatchInput) { b.SalesOpenAt = time.Time{} }, []PublicationBlocker{{"required", "sales_open_at"}}},
		{"missing sale close", func(b *BatchInput) { b.SalesCloseAt = time.Time{} }, []PublicationBlocker{{"required", "sales_close_at"}}},
		{"empty sale window", func(b *BatchInput) { b.SalesCloseAt = b.SalesOpenAt }, []PublicationBlocker{{"invalid_window", "sales_close_at"}}},
		{"reversed sale window", func(b *BatchInput) { b.SalesCloseAt = b.SalesOpenAt.Add(-time.Nanosecond) }, []PublicationBlocker{{"invalid_window", "sales_close_at"}}},
		{"empty batch window", func(b *BatchInput) { end := b.StartsAt; b.EndsAt = &end }, []PublicationBlocker{{"invalid_window", "ends_at"}}},
		{"positive batch window", func(b *BatchInput) { end := b.StartsAt.Add(time.Nanosecond); b.EndsAt = &end }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := publicationFixture().Batch
			tc.edit(&b)
			assertBlockers(t, ValidateBatchDraft(b), tc.want...)
		})
	}
}

func TestCoursePublicationRequiresEvidenceBeyondDraft(t *testing.T) {
	c := publicationFixture().Course
	c.Summary, c.Description, c.ContentApprovalRef = " ", "\n", "\t"
	assertBlockers(t, ValidateCourseDraft(c))
	assertBlockers(t, CoursePublicationBlockers(c),
		PublicationBlocker{"required", "summary"}, PublicationBlocker{"required", "description"}, PublicationBlocker{"approval_required", "content_approval_ref"})
	assertBlockers(t, CoursePublicationBlockers(publicationFixture().Course))
}

func TestBatchPublicationBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*PublicationInput)
		want []PublicationBlocker
	}{
		{"future sales and assignment", func(*PublicationInput) {}, nil},
		{"missing course id", func(p *PublicationInput) { p.Course.ID = ""; p.Batch.CourseID = ""; p.Policy.CourseID = "" }, []PublicationBlocker{{"required", "batch.course_id"}, {"required", "course.id"}, {"instructor_required", "instructors"}}},
		{"missing batch id", func(p *PublicationInput) { p.Batch.ID = ""; p.Price.BatchID = "" }, []PublicationBlocker{{"required", "batch.id"}, {"instructor_required", "instructors"}}},
		{"unpublished course", func(p *PublicationInput) { p.CoursePublished = false }, []PublicationBlocker{{"course_unpublished", "course.published"}}},
		{"cross-course batch", func(p *PublicationInput) { p.Batch.CourseID = "other" }, []PublicationBlocker{{"reference_mismatch", "batch.course_id"}}},
		{"missing content approval", func(p *PublicationInput) { p.Course.ContentApprovalRef = "" }, []PublicationBlocker{{"approval_required", "course.content_approval_ref"}}},
		{"sale closes at start", func(p *PublicationInput) { p.Batch.SalesCloseAt = p.Batch.StartsAt }, nil},
		{"sale after start", func(p *PublicationInput) { p.Batch.SalesCloseAt = p.Batch.StartsAt.Add(time.Nanosecond) }, []PublicationBlocker{{"sale_after_start", "batch.sales_close_at"}}},
		{"sale close equality", func(p *PublicationInput) {
			p.Batch.SalesOpenAt = publicationNow.Add(-time.Hour)
			p.Batch.SalesCloseAt = publicationNow
		}, []PublicationBlocker{{"sale_closed", "batch.sales_close_at"}}},
		{"one instant before sale close", func(p *PublicationInput) {
			p.Batch.SalesOpenAt = publicationNow.Add(-time.Hour)
			p.Batch.SalesCloseAt = publicationNow.Add(time.Nanosecond)
		}, nil},
		{"held classes", func(p *PublicationInput) { p.HasHeldClasses = true }, []PublicationBlocker{{"classes_already_held", "held_classes"}}},
		{"missing price version", func(p *PublicationInput) { p.Price.ID = "" }, []PublicationBlocker{{"required", "price.id"}}},
		{"cross-batch price", func(p *PublicationInput) { p.Price.BatchID = "other" }, []PublicationBlocker{{"reference_mismatch", "price.batch_id"}}},
		{"zero price", func(p *PublicationInput) { p.Price.TotalPaise = 0 }, []PublicationBlocker{{"invalid_amount", "price.total_paise"}}},
		{"negative price", func(p *PublicationInput) { p.Price.TotalPaise = -1 }, []PublicationBlocker{{"invalid_amount", "price.total_paise"}}},
		{"minimum price", func(p *PublicationInput) { p.Price.TotalPaise = 1 }, nil},
		{"maximum price", func(p *PublicationInput) { p.Price.TotalPaise = 9000000000000000 }, nil},
		{"price overflow", func(p *PublicationInput) { p.Price.TotalPaise = 9000000000000001 }, []PublicationBlocker{{"invalid_amount", "price.total_paise"}}},
		{"wrong currency", func(p *PublicationInput) { p.Price.Currency = "USD" }, []PublicationBlocker{{"invalid_currency", "price.currency"}}},
		{"tax exclusive", func(p *PublicationInput) { p.Price.TaxInclusive = false }, []PublicationBlocker{{"tax_not_inclusive", "price.tax_inclusive"}}},
		{"tax approval absent", func(p *PublicationInput) { p.Price.TaxApprovalRef = " " }, []PublicationBlocker{{"approval_required", "price.tax_approval_ref"}}},
		{"tax approval overflow", func(p *PublicationInput) { p.Price.TaxApprovalRef = strings.Repeat("a", 501) }, []PublicationBlocker{{"too_long", "price.tax_approval_ref"}}},
		{"missing policy version", func(p *PublicationInput) { p.Policy.ID = "" }, []PublicationBlocker{{"required", "policy.id"}}},
		{"cross-course policy", func(p *PublicationInput) { p.Policy.CourseID = "other" }, []PublicationBlocker{{"reference_mismatch", "policy.course_id"}}},
		{"blank terms", func(p *PublicationInput) { p.Policy.Terms = "\n" }, []PublicationBlocker{{"required", "policy.terms"}}},
		{"terms limit", func(p *PublicationInput) { p.Policy.Terms = strings.Repeat("a", 20000) }, nil},
		{"terms overflow", func(p *PublicationInput) { p.Policy.Terms = strings.Repeat("a", 20001) }, []PublicationBlocker{{"too_long", "policy.terms"}}},
		{"policy approval absent", func(p *PublicationInput) { p.Policy.ApprovalRef = "" }, []PublicationBlocker{{"approval_required", "policy.approval_ref"}}},
		{"policy approval overflow", func(p *PublicationInput) { p.Policy.ApprovalRef = strings.Repeat("a", 501) }, []PublicationBlocker{{"too_long", "policy.approval_ref"}}},
		{"schedule absent", func(p *PublicationInput) { p.ScheduleDisclosure = "\t" }, []PublicationBlocker{{"required", "schedule_disclosure"}}},
		{"schedule limit", func(p *PublicationInput) { p.ScheduleDisclosure = strings.Repeat("a", 4000) }, nil},
		{"schedule overflow", func(p *PublicationInput) { p.ScheduleDisclosure = strings.Repeat("a", 4001) }, []PublicationBlocker{{"too_long", "schedule_disclosure"}}},
		{"schedule approval absent", func(p *PublicationInput) { p.ScheduleApprovalRef = "" }, []PublicationBlocker{{"approval_required", "schedule_approval_ref"}}},
		{"schedule approval overflow", func(p *PublicationInput) { p.ScheduleApprovalRef = strings.Repeat("a", 501) }, []PublicationBlocker{{"too_long", "schedule_approval_ref"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := publicationFixture()
			tc.edit(&p)
			assertBlockers(t, BatchPublicationBlockers(p, publicationNow), tc.want...)
		})
	}
}

func TestInstructorReadinessAtBatchStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*InstructorFacts)
		want bool
	}{
		{"starts at batch start", func(*InstructorFacts) {}, true},
		{"course assignment", func(i *InstructorFacts) { i.BatchID = "" }, true},
		{"starts after batch", func(i *InstructorFacts) { i.StartsAt = i.StartsAt.Add(time.Nanosecond) }, false},
		{"missing effective start", func(i *InstructorFacts) { i.StartsAt = time.Time{} }, false},
		{"ends at batch start", func(i *InstructorFacts) { i.EndsAt = i.StartsAt }, false},
		{"ends after batch start", func(i *InstructorFacts) { i.EndsAt = i.StartsAt.Add(time.Nanosecond) }, true},
		{"revoked", func(i *InstructorFacts) { i.RevokedAt = publicationNow }, false},
		{"missing account", func(i *InstructorFacts) { i.Exists = false }, false},
		{"missing account id", func(i *InstructorFacts) { i.AccountID = " " }, false},
		{"blocked", func(i *InstructorFacts) { i.Blocked = true }, false},
		{"wrong role", func(i *InstructorFacts) { i.Role = "admin" }, false},
		{"cross-course", func(i *InstructorFacts) { i.CourseID = "other" }, false},
		{"cross-batch", func(i *InstructorFacts) { i.BatchID = "other" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := publicationFixture()
			tc.edit(&p.Instructors[0])
			var want []PublicationBlocker
			if !tc.want {
				want = []PublicationBlocker{{"instructor_required", "instructors"}}
			}
			assertBlockers(t, BatchPublicationBlockers(p, publicationNow), want...)
		})
	}
	p := publicationFixture()
	p.Instructors = append([]InstructorFacts{{Role: "student"}}, p.Instructors...)
	assertBlockers(t, BatchPublicationBlockers(p, publicationNow))
	p.Instructors = nil
	assertBlockers(t, BatchPublicationBlockers(p, publicationNow), PublicationBlocker{"instructor_required", "instructors"})
}

func TestPublicationClockBoundariesAndStableBlockers(t *testing.T) {
	p := publicationFixture()
	assertBlockers(t, BatchPublicationBlockers(p, time.Time{}), PublicationBlocker{"invalid_now", "now"})
	p.Batch.SalesOpenAt = publicationNow.Add(-time.Hour)
	p.Batch.StartsAt, p.Batch.SalesCloseAt = publicationNow, publicationNow
	p.Instructors[0].StartsAt = publicationNow
	assertBlockers(t, BatchPublicationBlockers(p, publicationNow), PublicationBlocker{"start_not_future", "batch.starts_at"}, PublicationBlocker{"sale_closed", "batch.sales_close_at"})
	p.Batch.StartsAt, p.Batch.SalesCloseAt = publicationNow.Add(time.Nanosecond), publicationNow.Add(time.Nanosecond)
	assertBlockers(t, BatchPublicationBlockers(p, publicationNow))
	p = publicationFixture()
	p.CoursePublished, p.HasHeldClasses = false, true
	p.Price.TotalPaise, p.Policy.Terms = 0, ""
	want := []PublicationBlocker{{"course_unpublished", "course.published"}, {"classes_already_held", "held_classes"}, {"invalid_amount", "price.total_paise"}, {"required", "policy.terms"}}
	for range 3 {
		assertBlockers(t, BatchPublicationBlockers(p, publicationNow), want...)
	}
	if CourseAccessYears != 5 || ClassAttendancePercent != 45 || CertificateClassesPercent != 45 {
		t.Fatal("fixed purchased-batch access or attendance rules changed")
	}
}
