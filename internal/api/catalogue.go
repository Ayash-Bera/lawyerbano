package api

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func decodeCatalogueBody(w http.ResponseWriter, r *http.Request, out any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		failure(w, r, 415, "unsupported_media_type", "Use application/json.", nil)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err = d.Decode(out)
	if err == nil {
		var extra any
		if d.Decode(&extra) != io.EOF {
			err = errors.New("trailing JSON")
		}
	}
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			failure(w, r, 413, "body_too_large", "Request exceeds 128 KiB.", nil)
		} else {
			failure(w, r, 422, "validation", "Use supported fields in one JSON object.", nil)
		}
		return false
	}
	return true
}
func catalogueQuery(w http.ResponseWriter, r *http.Request) (catalog.StaffQuery, bool) {
	q, ok := parseStaffQuery(w, r)
	if !ok {
		return catalog.StaffQuery{}, false
	}
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "all"
	}
	if status != "all" && status != "published" && status != "unpublished" {
		failure(w, r, 422, "validation", "Invalid publication status.", nil)
		return catalog.StaffQuery{}, false
	}
	return catalog.StaffQuery{Limit: q.Limit, After: q.After, Search: q.Q, Status: status}, true
}
func (o *IdentityOptions) catalogueReady(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o.Catalogue == nil {
			failure(w, r, 503, "catalogue_unavailable", "Catalogue administration is unavailable.", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func (o *IdentityOptions) mountCatalogueStaff(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(o.catalogueReady)
		r.Get("/courses", func(w http.ResponseWriter, r *http.Request) {
			q, ok := catalogueQuery(w, r)
			if !ok {
				return
			}
			v := r.Context().Value(authContextKey{}).(identityContext)
			p, err := o.Catalogue.CatalogueList(r.Context(), v.Session, q, false)
			if err != nil {
				identityError(w, r, err)
				return
			}
			respond(w, r, 200, p)
		})
		r.Get("/courses/{course_id}", func(w http.ResponseWriter, r *http.Request) {
			id := chi.URLParam(r, "course_id")
			if !catalogueID(w, r, id) {
				return
			}
			v := r.Context().Value(authContextKey{}).(identityContext)
			c, err := o.Catalogue.CatalogueCourse(r.Context(), v.Session, id, false)
			if err != nil {
				identityError(w, r, err)
				return
			}
			respond(w, r, 200, map[string]any{"course": c})
		})
		r.Get("/batches/{batch_id}", func(w http.ResponseWriter, r *http.Request) {
			id := chi.URLParam(r, "batch_id")
			if !catalogueID(w, r, id) {
				return
			}
			v := r.Context().Value(authContextKey{}).(identityContext)
			b, err := o.Catalogue.CatalogueBatch(r.Context(), v.Session, id)
			if err != nil {
				identityError(w, r, err)
				return
			}
			respond(w, r, 200, map[string]any{"batch": b})
		})
		r.Get("/instructors", func(w http.ResponseWriter, r *http.Request) {
			q, ok := catalogueQuery(w, r)
			if !ok {
				return
			}
			v := r.Context().Value(authContextKey{}).(identityContext)
			p, err := o.Catalogue.CatalogueInstructors(r.Context(), v.Session, q)
			if err != nil {
				identityError(w, r, err)
				return
			}
			respond(w, r, 200, p)
		})
		r.Group(func(writes chi.Router) {
			writes.Use(staffOnly(true), o.mutation)
			for _, route := range []struct{ method, path, kind string }{
				{"POST", "/courses", "course_create"}, {"PATCH", "/courses/{course_id}", "course_edit"}, {"POST", "/courses/{course_id}/publication", "course_publication"}, {"POST", "/courses/{course_id}/policies", "policy_create"}, {"POST", "/courses/{course_id}/batches", "batch_create"}, {"PATCH", "/batches/{batch_id}", "batch_edit"}, {"POST", "/batches/{batch_id}/prices", "price_create"}, {"POST", "/batches/{batch_id}/publication", "batch_publication"}, {"POST", "/courses/{course_id}/assignments", "assignment_create"}, {"POST", "/courses/{course_id}/assignments/{assignment_id}/revoke", "assignment_revoke"},
			} {
				writes.MethodFunc(route.method, route.path, o.catalogueMutation(route.kind))
			}
		})
	})
}
func (o *IdentityOptions) mountInstructorCatalogue(r chi.Router) {
	r.With(o.authenticate, o.catalogueReady).Get("/v1/instructor/courses", func(w http.ResponseWriter, r *http.Request) {
		v := r.Context().Value(authContextKey{}).(identityContext)
		if v.Account.Role != "instructor" || !v.Account.ProfileComplete || !v.Account.EmailVerified {
			identityError(w, r, identity.ErrForbidden)
			return
		}
		q, ok := catalogueQuery(w, r)
		if !ok {
			return
		}
		p, err := o.Catalogue.CatalogueList(r.Context(), v.Session, q, true)
		if err != nil {
			identityError(w, r, err)
			return
		}
		respond(w, r, 200, p)
	})
}
func catalogueID(w http.ResponseWriter, r *http.Request, id string) bool {
	if _, err := uuid.Parse(id); err != nil {
		failure(w, r, 404, "not_found", "Catalogue resource not found.", nil)
		return false
	}
	return true
}

type catalogueRevision struct {
	ExpectedRevision uint64 `json:"expected_revision"`
	Reason           string `json:"reason"`
}

func (o *IdentityOptions) catalogueMutation(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := catalog.Change{Kind: kind, OperationID: r.Header.Get("Idempotency-Key"), CourseID: chi.URLParam(r, "course_id"), BatchID: chi.URLParam(r, "batch_id"), AssignmentID: chi.URLParam(r, "assignment_id")}
		if _, err := uuid.Parse(c.OperationID); err != nil {
			failure(w, r, 422, "validation", "Use a UUID Idempotency-Key.", nil)
			return
		}
		for _, id := range []string{c.CourseID, c.BatchID, c.AssignmentID} {
			if id != "" && !catalogueID(w, r, id) {
				return
			}
		}
		switch kind {
		case "course_create", "course_edit":
			var b struct {
				catalogueRevision
				Slug               string `json:"slug"`
				Title              string `json:"title"`
				Summary            string `json:"summary"`
				Description        string `json:"description"`
				ImageURL           string `json:"image_url"`
				ContentApprovalRef string `json:"content_approval_ref"`
			}
			if !decodeCatalogueBody(w, r, &b) {
				return
			}
			c.ExpectedRevision, c.Reason = b.ExpectedRevision, b.Reason
			c.Course = catalog.StaffCourse{Slug: b.Slug, Title: b.Title, Summary: b.Summary, Description: b.Description, ImageURL: b.ImageURL, ContentApprovalRef: b.ContentApprovalRef}
		case "course_publication", "batch_publication":
			var b struct {
				catalogueRevision
				Published *bool `json:"published"`
			}
			if !decodeCatalogueBody(w, r, &b) {
				return
			}
			if b.Published == nil {
				failure(w, r, 422, "validation", "Choose a publication state.", map[string]string{"published": "Use an explicit boolean."})
				return
			}
			c.ExpectedRevision, c.Reason, c.Published = b.ExpectedRevision, b.Reason, *b.Published
		case "batch_create", "batch_edit":
			var b struct {
				catalogueRevision
				Title               string     `json:"title"`
				StartsAt            time.Time  `json:"starts_at"`
				EndsAt              *time.Time `json:"ends_at"`
				SalesOpenAt         time.Time  `json:"sales_open_at"`
				SalesCloseAt        time.Time  `json:"sales_close_at"`
				ScheduleDisclosure  string     `json:"schedule_disclosure"`
				ScheduleApprovalRef string     `json:"schedule_approval_ref"`
				PriceVersionID      *string    `json:"price_version_id"`
				PolicyVersionID     *string    `json:"policy_version_id"`
			}
			if !decodeCatalogueBody(w, r, &b) {
				return
			}
			if kind == "batch_create" && (b.PriceVersionID != nil || b.PolicyVersionID != nil) {
				failure(w, r, 422, "validation", "Select versions after creating the batch.", nil)
				return
			}
			c.ExpectedRevision, c.Reason = b.ExpectedRevision, b.Reason
			c.Batch = catalog.StaffBatch{Title: b.Title, StartsAt: b.StartsAt, EndsAt: b.EndsAt, SalesOpenAt: b.SalesOpenAt, SalesCloseAt: b.SalesCloseAt, ScheduleDisclosure: b.ScheduleDisclosure, ScheduleApprovalRef: b.ScheduleApprovalRef, PriceVersionID: b.PriceVersionID, PolicyVersionID: b.PolicyVersionID}
		case "policy_create":
			var b struct {
				catalogueRevision
				Terms       string `json:"terms"`
				ApprovalRef string `json:"approval_ref"`
			}
			if !decodeCatalogueBody(w, r, &b) {
				return
			}
			c.ExpectedRevision, c.Reason = b.ExpectedRevision, b.Reason
			c.Policy = catalog.PolicyVersion{Terms: b.Terms, ApprovalRef: b.ApprovalRef}
		case "price_create":
			var b struct {
				catalogueRevision
				TotalPaise     int64  `json:"total_paise"`
				Currency       string `json:"currency"`
				TaxInclusive   *bool  `json:"tax_inclusive"`
				TaxApprovalRef string `json:"tax_approval_ref"`
			}
			if !decodeCatalogueBody(w, r, &b) {
				return
			}
			if b.TaxInclusive == nil {
				failure(w, r, 422, "validation", "Confirm the tax-inclusive total.", nil)
				return
			}
			c.ExpectedRevision, c.Reason = b.ExpectedRevision, b.Reason
			c.Price = catalog.PriceVersion{TotalPaise: b.TotalPaise, Currency: b.Currency, TaxInclusive: *b.TaxInclusive, TaxApprovalRef: b.TaxApprovalRef}
		case "assignment_create":
			var b struct {
				catalogueRevision
				AccountID string       `json:"account_id"`
				Scope     models.Scope `json:"scope"`
				StartsAt  time.Time    `json:"starts_at"`
				ExpiresAt *time.Time   `json:"expires_at"`
			}
			if !decodeCatalogueBody(w, r, &b) {
				return
			}
			c.ExpectedRevision, c.Reason = b.ExpectedRevision, b.Reason
			c.Assignment = catalog.InstructorAssignment{AccountID: b.AccountID, Scope: b.Scope, StartsAt: b.StartsAt, ExpiresAt: b.ExpiresAt}
		case "assignment_revoke":
			var b catalogueRevision
			if !decodeCatalogueBody(w, r, &b) {
				return
			}
			c.ExpectedRevision, c.Reason = b.ExpectedRevision, b.Reason
		}
		v := r.Context().Value(authContextKey{}).(identityContext)
		out, err := o.Catalogue.CatalogueChange(r.Context(), v.Session, c)
		if errors.Is(err, identity.ErrRecoveryUnavailable) && out.OperationID != "" {
			respond(w, r, 202, out)
			return
		}
		if err != nil {
			identityError(w, r, err)
			return
		}
		status := 200
		if kind == "course_create" || kind == "batch_create" || kind == "policy_create" || kind == "price_create" || kind == "assignment_create" {
			status = 201
		}
		respond(w, r, status, out)
	}
}
