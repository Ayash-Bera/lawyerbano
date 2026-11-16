package db

import (
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/jackc/pgx/v5"
)

const courseColumns = `id,slug,title,summary,description,image_url,content_approval_ref,published,ever_published,revision`
const batchColumns = `id,course_id,title,starts_at,ends_at,sales_open_at,sales_close_at,schedule_disclosure,schedule_approval_ref,price_version_id,policy_version_id,published,revision,has_held_classes`
const assignedCourse = `EXISTS(SELECT 1 FROM app.instructor_assignments i JOIN app.security_operations o ON o.id=i.operation_id AND o.state='confirmed' WHERE i.course_id=c.id AND i.account_id=$1 AND i.revoked_at IS NULL AND i.starts_at<=clock_timestamp() AND (i.expires_at IS NULL OR i.expires_at>clock_timestamp()))`

type courseFacts struct {
	course      catalog.StaffCourse
	instructors []catalog.InstructorFacts
	held        map[string]bool
	grantors    map[string]string
}

func courseInput(c catalog.StaffCourse) catalog.CourseInput {
	return catalog.CourseInput{ID: c.ID, Slug: c.Slug, Title: c.Title, Summary: c.Summary, Description: c.Description, ContentApprovalRef: c.ContentApprovalRef}
}
func batchInput(b catalog.StaffBatch) catalog.BatchInput {
	return catalog.BatchInput{ID: b.ID, CourseID: b.CourseID, Title: b.Title, StartsAt: b.StartsAt, EndsAt: b.EndsAt, SalesOpenAt: b.SalesOpenAt, SalesCloseAt: b.SalesCloseAt}
}
func publicationInput(c courseFacts, b catalog.StaffBatch) catalog.PublicationInput {
	v := catalog.PublicationInput{Course: courseInput(c.course), Batch: batchInput(b), CoursePublished: c.course.Published, ScheduleDisclosure: b.ScheduleDisclosure, ScheduleApprovalRef: b.ScheduleApprovalRef, HasHeldClasses: c.held[b.ID], Instructors: c.instructors}
	for _, p := range b.Prices {
		if b.PriceVersionID != nil && p.ID == *b.PriceVersionID {
			v.Price = catalog.PriceVersionFacts{ID: p.ID, BatchID: p.BatchID, TaxApprovalRef: p.TaxApprovalRef, Currency: p.Currency, TotalPaise: p.TotalPaise, TaxInclusive: p.TaxInclusive}
		}
	}
	for _, p := range c.course.Policies {
		if b.PolicyVersionID != nil && p.ID == *b.PolicyVersionID {
			v.Policy = catalog.PolicyVersionFacts{ID: p.ID, CourseID: p.CourseID, Terms: p.Terms, ApprovalRef: p.ApprovalRef}
		}
	}
	return v
}
func readCourse(ctx context.Context, tx pgx.Tx, id string) (courseFacts, error) {
	f := courseFacts{held: map[string]bool{}, grantors: map[string]string{}}
	c := &f.course
	err := tx.QueryRow(ctx, "SELECT "+courseColumns+" FROM app.courses WHERE id=$1", id).Scan(&c.ID, &c.Slug, &c.Title, &c.Summary, &c.Description, &c.ImageURL, &c.ContentApprovalRef, &c.Published, &c.EverPublished, &c.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNotFound
	}
	if err != nil {
		return f, err
	}
	c.Batches = []catalog.StaffBatch{}
	c.Policies = []catalog.PolicyVersion{}
	c.Assignments = []catalog.InstructorAssignment{}
	rows, err := tx.Query(ctx, "SELECT id,course_id,terms,approval_ref,created_at FROM app.catalog_policy_versions WHERE course_id=$1 ORDER BY created_at,id", id)
	if err != nil {
		return f, err
	}
	for rows.Next() {
		var p catalog.PolicyVersion
		if err := rows.Scan(&p.ID, &p.CourseID, &p.Terms, &p.ApprovalRef, &p.CreatedAt); err != nil {
			rows.Close()
			return f, err
		}
		c.Policies = append(c.Policies, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return f, err
	}
	rows, err = tx.Query(ctx, `SELECT i.id,i.account_id,a.name,i.batch_id,i.starts_at,i.expires_at,i.revoked_at,a.role,a.blocked,(a.security_pending IS NOT NULL),o.state,i.grantor_id FROM app.instructor_assignments i JOIN app.accounts a ON a.id=i.account_id JOIN app.security_operations o ON o.id=i.operation_id WHERE i.course_id=$1 ORDER BY i.id`, id)
	if err != nil {
		return f, err
	}
	for rows.Next() {
		var a catalog.InstructorAssignment
		var bid *string
		var role, state, grantor string
		var blocked, pending bool
		if err := rows.Scan(&a.ID, &a.AccountID, &a.DisplayName, &bid, &a.StartsAt, &a.ExpiresAt, &a.RevokedAt, &role, &blocked, &pending, &state, &grantor); err != nil {
			rows.Close()
			return f, err
		}
		a.Scope = models.Scope{Kind: "course", ID: id}
		b := ""
		if bid != nil {
			a.Scope = models.Scope{Kind: "batch", ID: *bid}
			b = *bid
		}
		c.Assignments = append(c.Assignments, a)
		f.grantors[a.ID] = grantor
		v := catalog.InstructorFacts{AccountID: a.AccountID, CourseID: id, BatchID: b, Role: role, Exists: true, Blocked: blocked || pending || state != "confirmed", StartsAt: a.StartsAt}
		if a.ExpiresAt != nil {
			v.EndsAt = *a.ExpiresAt
		}
		if a.RevokedAt != nil {
			v.RevokedAt = *a.RevokedAt
		}
		f.instructors = append(f.instructors, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return f, err
	}
	rows, err = tx.Query(ctx, "SELECT "+batchColumns+" FROM app.batches WHERE course_id=$1 ORDER BY starts_at,id", id)
	if err != nil {
		return f, err
	}
	for rows.Next() {
		var b catalog.StaffBatch
		var held bool
		if err := rows.Scan(&b.ID, &b.CourseID, &b.Title, &b.StartsAt, &b.EndsAt, &b.SalesOpenAt, &b.SalesCloseAt, &b.ScheduleDisclosure, &b.ScheduleApprovalRef, &b.PriceVersionID, &b.PolicyVersionID, &b.Published, &b.Revision, &held); err != nil {
			rows.Close()
			return f, err
		}
		b.Prices = []catalog.PriceVersion{}
		c.Batches = append(c.Batches, b)
		f.held[b.ID] = held
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return f, err
	}
	rows, err = tx.Query(ctx, `SELECT p.id,p.batch_id,p.total_paise,p.currency,p.tax_inclusive,p.tax_approval_ref,p.created_at FROM app.catalog_price_versions p JOIN app.batches b ON b.id=p.batch_id WHERE b.course_id=$1 ORDER BY p.created_at,p.id`, id)
	if err != nil {
		return f, err
	}
	for rows.Next() {
		var p catalog.PriceVersion
		if err := rows.Scan(&p.ID, &p.BatchID, &p.TotalPaise, &p.Currency, &p.TaxInclusive, &p.TaxApprovalRef, &p.CreatedAt); err != nil {
			rows.Close()
			return f, err
		}
		for i := range c.Batches {
			if c.Batches[i].ID == p.BatchID {
				c.Batches[i].Prices = append(c.Batches[i].Prices, p)
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return f, err
	}
	c.PublicationBlockers = catalog.CoursePublicationBlockers(courseInput(*c))
	if c.PublicationBlockers == nil {
		c.PublicationBlockers = []catalog.PublicationBlocker{}
	}
	now := time.Now()
	for i := range c.Batches {
		b := &c.Batches[i]
		b.PublicationBlockers = catalog.BatchPublicationBlockers(publicationInput(f, *b), now)
		if b.PublicationBlockers == nil {
			b.PublicationBlockers = []catalog.PublicationBlocker{}
		}
		b.SalesState = "unavailable"
		if c.Published && b.Published && len(b.PublicationBlockers) == 0 {
			b.SalesState = "open"
			if now.Before(b.SalesOpenAt) {
				b.SalesState = "upcoming"
			}
		} else if !now.Before(b.SalesCloseAt) || !now.Before(b.StartsAt) {
			b.SalesState = "closed"
		}
	}
	return f, nil
}
func (s *IdentityStore) catalogueActor(ctx context.Context, tx pgx.Tx, session identity.Session, instructor bool) (models.Account, error) {
	if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
		return models.Account{}, err
	}
	a, err := s.currentActor(ctx, tx, session, false)
	if err != nil {
		return a, err
	}
	if !a.ProfileComplete || !a.EmailVerified {
		return a, identity.ErrForbidden
	}
	if instructor {
		if a.Role != "instructor" {
			return a, identity.ErrForbidden
		}
	} else if a.Role != "super_admin" && a.Role != "admin" {
		return a, identity.ErrForbidden
	}
	if !instructor && !authorization.Authorize(authorization.Principal{ID: a.ID, Role: authorization.Role(a.Role), Active: !a.Blocked, Revision: a.Revision}, authorization.ViewStaffCatalogue, authorization.Resource{}, time.Now()).Allowed {
		return a, identity.ErrForbidden
	}
	return a, nil
}
func filterInstructor(f *courseFacts, account models.Account, now time.Time) bool {
	c := &f.course
	principal := authorization.Principal{ID: account.ID, Role: authorization.Role(account.Role), Active: !account.Blocked, Revision: account.Revision}
	own := []catalog.InstructorAssignment{}
	for i, a := range c.Assignments {
		if a.AccountID == account.ID && !f.instructors[i].Blocked && a.RevokedAt == nil && !a.StartsAt.After(now) && (a.ExpiresAt == nil || now.Before(*a.ExpiresAt)) {
			own = append(own, a)
			assignment := authorization.Assignment{Scope: authorization.Scope{Kind: authorization.ScopeKind(a.Scope.Kind), ID: a.Scope.ID}, CourseID: c.ID, StartsAt: a.StartsAt}
			if a.ExpiresAt != nil {
				assignment.EndsAt = *a.ExpiresAt
			}
			principal.Assignments = append(principal.Assignments, assignment)
		}
	}
	c.Assignments = own
	if !authorization.Authorize(principal, authorization.ViewStaffCatalogue, authorization.Resource{CourseID: c.ID}, now).Allowed {
		return false
	}
	batches := []catalog.StaffBatch{}
	for _, b := range c.Batches {
		if authorization.Authorize(principal, authorization.ViewStaffCatalogue, authorization.Resource{CourseID: c.ID, BatchID: b.ID}, now).Allowed {
			batches = append(batches, b)
		}
	}
	c.Batches = batches
	return true
}
func (s *IdentityStore) CatalogueList(ctx context.Context, session identity.Session, q catalog.StaffQuery, instructor bool) (catalog.StaffPage, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (catalog.StaffPage, error) {
		page := catalog.StaffPage{Courses: []catalog.StaffCourse{}}
		if q.Limit < 1 || q.Limit > 100 || len(q.Search) > 120 {
			return page, ErrOperation
		}
		actor, err := s.catalogueActor(ctx, tx, session, instructor)
		if err != nil {
			return page, err
		}
		where := "true"
		if instructor {
			where = assignedCourse
		}
		rows, err := tx.Query(ctx, `SELECT c.id FROM app.courses c WHERE ($1::text IS NOT NULL) AND ($2='' OR c.id>nullif($2,'')::uuid) AND ($3='' OR position(lower($3) in lower(c.title||' '||c.slug))>0) AND ($4='all' OR (c.published AND $4='published') OR (NOT c.published AND $4='unpublished')) AND `+where+` ORDER BY c.id LIMIT $5`, session.Account.ID, q.After, q.Search, q.Status, q.Limit+1)
		if err != nil {
			return page, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return page, err
		}
		if len(ids) > q.Limit {
			ids = ids[:q.Limit]
			cursor := catalog.EncodeCursor(ids[len(ids)-1])
			page.NextCursor = &cursor
		}
		for _, id := range ids {
			f, err := readCourse(ctx, tx, id)
			if err != nil {
				return page, err
			}
			if instructor && !filterInstructor(&f, actor, time.Now()) {
				continue
			}
			page.Courses = append(page.Courses, f.course)
		}
		if _, err := s.currentActor(ctx, tx, session, false); err != nil {
			return page, err
		}
		return page, nil
	})
}
func (s *IdentityStore) CatalogueCourse(ctx context.Context, session identity.Session, id string, instructor bool) (catalog.StaffCourse, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (catalog.StaffCourse, error) {
		actor, err := s.catalogueActor(ctx, tx, session, instructor)
		if err != nil {
			return catalog.StaffCourse{}, err
		}
		if instructor {
			var allowed bool
			err := tx.QueryRow(ctx, "SELECT "+assignedCourse+" FROM app.courses c WHERE c.id=$2", session.Account.ID, id).Scan(&allowed)
			if err != nil || !allowed {
				return catalog.StaffCourse{}, identity.ErrForbidden
			}
		}
		f, err := readCourse(ctx, tx, id)
		if err == nil && instructor && !filterInstructor(&f, actor, time.Now()) {
			return catalog.StaffCourse{}, identity.ErrForbidden
		}
		if err == nil {
			_, err = s.currentActor(ctx, tx, session, false)
		}
		return f.course, err
	})
}
func (s *IdentityStore) CatalogueBatch(ctx context.Context, session identity.Session, id string) (catalog.StaffBatch, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (catalog.StaffBatch, error) {
		if _, err := s.catalogueActor(ctx, tx, session, false); err != nil {
			return catalog.StaffBatch{}, err
		}
		var cid string
		if err := tx.QueryRow(ctx, "SELECT course_id FROM app.batches WHERE id=$1", id).Scan(&cid); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				err = ErrNotFound
			}
			return catalog.StaffBatch{}, err
		}
		f, err := readCourse(ctx, tx, cid)
		if err != nil {
			return catalog.StaffBatch{}, err
		}
		for _, b := range f.course.Batches {
			if b.ID == id {
				return b, nil
			}
		}
		return catalog.StaffBatch{}, ErrNotFound
	})
}
func (s *IdentityStore) CatalogueInstructors(ctx context.Context, session identity.Session, q catalog.StaffQuery) (catalog.InstructorPage, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (catalog.InstructorPage, error) {
		p := catalog.InstructorPage{Instructors: []catalog.Instructor{}}
		if q.Limit < 1 || q.Limit > 100 || len(q.Search) > 120 {
			return p, ErrOperation
		}
		if _, err := s.catalogueActor(ctx, tx, session, false); err != nil {
			return p, err
		}
		rows, err := tx.Query(ctx, `SELECT id,name FROM app.accounts WHERE role='instructor' AND NOT blocked AND security_pending IS NULL AND email_verified AND name<>'' AND phone<>'' AND ($1='' OR id>nullif($1,'')::uuid) AND ($2='' OR position(lower($2) in lower(name))>0) ORDER BY id LIMIT $3`, q.After, q.Search, q.Limit+1)
		if err != nil {
			return p, err
		}
		defer rows.Close()
		for rows.Next() {
			var i catalog.Instructor
			if err := rows.Scan(&i.ID, &i.DisplayName); err != nil {
				return p, err
			}
			p.Instructors = append(p.Instructors, i)
		}
		if err := rows.Err(); err != nil {
			return p, err
		}
		if len(p.Instructors) > q.Limit {
			p.Instructors = p.Instructors[:q.Limit]
			c := catalog.EncodeCursor(p.Instructors[q.Limit-1].ID)
			p.NextCursor = &c
		}
		return p, nil
	})
}
