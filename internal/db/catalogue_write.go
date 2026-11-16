package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func validateCatalogue(c catalog.Change) error {
	fields := map[string]string{}
	text := func(field, value string, min, max int) {
		n := utf8.RuneCountInString(value)
		if !utf8.ValidString(value) || strings.ContainsRune(value, 0) || n > max || utf8.RuneCountInString(strings.TrimSpace(value)) < min {
			fields[field] = "Use valid text within the stated length."
		}
	}
	text("reason", c.Reason, 3, 500)
	if _, err := uuid.Parse(c.OperationID); err != nil {
		fields["operation_id"] = "Use a UUID operation key."
	}
	if c.Kind != "course_create" && c.ExpectedRevision == 0 {
		fields["expected_revision"] = "Reload the current revision."
	}
	add := func(bs []catalog.PublicationBlocker) {
		for _, b := range bs {
			fields[b.Field] = b.Code
		}
	}
	switch c.Kind {
	case "course_create", "course_edit":
		v := c.Course
		v.ID = c.CourseID
		if v.ID == "" {
			v.ID = c.OperationID
		}
		add(catalog.ValidateCourseDraft(courseInput(v)))
		text("image_url", v.ImageURL, 0, 2048)
	case "batch_create", "batch_edit":
		v := c.Batch
		v.ID = c.BatchID
		if v.ID == "" {
			v.ID = c.OperationID
		}
		v.CourseID = c.CourseID
		add(catalog.ValidateBatchDraft(batchInput(v)))
		text("schedule_disclosure", v.ScheduleDisclosure, 0, 4000)
		text("schedule_approval_ref", v.ScheduleApprovalRef, 0, 500)
		for field, id := range map[string]*string{"price_version_id": v.PriceVersionID, "policy_version_id": v.PolicyVersionID} {
			if id != nil {
				if parsed, err := uuid.Parse(*id); err != nil || parsed.String() != *id {
					fields[field] = "Select a version UUID."
				}
			}
		}
	case "policy_create":
		text("terms", c.Policy.Terms, 1, 20000)
		text("approval_ref", c.Policy.ApprovalRef, 0, 500)
	case "price_create":
		if c.Price.TotalPaise < 1 || c.Price.TotalPaise > 9000000000000000 {
			fields["total_paise"] = "Use positive integer paise within the supported limit."
		}
		if c.Price.Currency != "INR" {
			fields["currency"] = "Use INR."
		}
		if !c.Price.TaxInclusive {
			fields["tax_inclusive"] = "The displayed total must include applicable taxes."
		}
		text("tax_approval_ref", c.Price.TaxApprovalRef, 0, 500)
	case "assignment_create":
		if parsed, err := uuid.Parse(c.Assignment.AccountID); err != nil || parsed.String() != c.Assignment.AccountID {
			fields["account_id"] = "Select an instructor account."
		}
		if parsed, err := uuid.Parse(c.Assignment.Scope.ID); err != nil || parsed.String() != c.Assignment.Scope.ID {
			fields["scope"] = "Select a course or batch UUID."
		}
		if c.Assignment.Scope.Kind != "course" && c.Assignment.Scope.Kind != "batch" {
			fields["scope"] = "Use course or batch scope."
		}
		if c.Assignment.StartsAt.IsZero() || (c.Assignment.ExpiresAt != nil && !c.Assignment.ExpiresAt.After(c.Assignment.StartsAt)) {
			fields["starts_at"] = "Use a valid assignment interval."
		}
	case "assignment_revoke", "course_publication", "batch_publication":
	default:
		fields["action"] = "Unsupported catalogue action."
	}
	if len(fields) > 0 {
		return &catalog.ValidationError{Fields: fields}
	}
	encoded, err := json.Marshal(c)
	if err != nil || len(encoded) > 96<<10 {
		return &catalog.ValidationError{Fields: map[string]string{"body": "Reduce the total text size of this change."}}
	}
	return nil
}
func catalogConstraint(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && (pg.Code == "23505" || pg.Code == "23503" || pg.Code == "23514" || pg.Code == "22021" || pg.Code == "22P02") {
		return ErrOperation
	}
	return err
}
func (s *IdentityStore) CatalogueChange(ctx context.Context, session identity.Session, c catalog.Change) (models.OperationStatus, error) {
	for field, id := range map[string]string{"operation_id": c.OperationID, "course_id": c.CourseID, "batch_id": c.BatchID, "assignment_id": c.AssignmentID} {
		if id == "" && field != "operation_id" {
			continue
		}
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id {
			return models.OperationStatus{}, &catalog.ValidationError{Fields: map[string]string{field: "Use a canonical lowercase UUID."}}
		}
	}
	// Resolve ancestry and ordinary invalid input before creating durable operation state.
	err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		a, err := s.catalogueActor(ctx, tx, session, false)
		if err != nil {
			return err
		}
		if a.Role != "super_admin" {
			return identity.ErrForbidden
		}
		if c.BatchID != "" {
			if err := tx.QueryRow(ctx, "SELECT course_id FROM app.batches WHERE id=$1", c.BatchID).Scan(&c.CourseID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrNotFound
				}
				return err
			}
		}
		if c.Kind != "course_create" {
			var exists bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.courses WHERE id=$1)", c.CourseID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return ErrNotFound
			}
		}
		if c.Kind == "assignment_revoke" {
			err := tx.QueryRow(ctx, "SELECT account_id FROM app.instructor_assignments WHERE id=$1 AND course_id=$2", c.AssignmentID, c.CourseID).Scan(&c.Assignment.AccountID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
		}
		if err := validateCatalogue(c); err != nil {
			return err
		}
		if c.Kind == "assignment_create" {
			target, err := currentAccount(ctx, tx, c.Assignment.AccountID)
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			if target.Role != "instructor" || target.Blocked || !target.EmailVerified || !target.ProfileComplete {
				return &catalog.ValidationError{Fields: map[string]string{"account_id": "Select a current eligible instructor."}}
			}
		}
		return nil
	})
	if err != nil {
		return models.OperationStatus{}, err
	}
	target := ""
	if strings.HasPrefix(c.Kind, "assignment_") {
		target = c.Assignment.AccountID
	}
	result, err := s.critical(ctx, c.OperationID, "catalogue_"+c.Kind, session.Account.ID, target, c, func(ctx context.Context, tx pgx.Tx) (operationResult, error) {
		r, err := s.applyCatalogue(ctx, tx, session, c)
		return r, catalogConstraint(err)
	})
	out := models.OperationStatus{OperationID: c.OperationID, Status: "confirmed", ResourceType: result.ResourceType, ResourceID: result.ResourceID, Revision: result.Revision}
	if errors.Is(err, identity.ErrRecoveryUnavailable) {
		out.Status = "pending"
	}
	return out, err
}
func (s *IdentityStore) applyCatalogue(ctx context.Context, tx pgx.Tx, session identity.Session, c catalog.Change) (operationResult, error) {
	a, err := s.currentActor(ctx, tx, session, true)
	if err != nil {
		return operationResult{}, err
	}
	if a.Role != "super_admin" {
		return operationResult{}, identity.ErrForbidden
	}
	var f courseFacts
	var b catalog.StaffBatch
	if c.Kind != "course_create" {
		var rev uint64
		var confirmed bool
		if err := tx.QueryRow(ctx, `SELECT revision,change_operation_id IS NULL OR EXISTS(SELECT 1 FROM app.security_operations o WHERE o.id=c.change_operation_id AND o.state='confirmed') FROM app.courses c WHERE id=$1 FOR UPDATE`, c.CourseID).Scan(&rev, &confirmed); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				err = ErrNotFound
			}
			return operationResult{}, err
		}
		if !confirmed {
			return operationResult{}, ErrOperation
		}
		if c.BatchID != "" {
			if err := tx.QueryRow(ctx, `SELECT revision,change_operation_id IS NULL OR EXISTS(SELECT 1 FROM app.security_operations o WHERE o.id=b.change_operation_id AND o.state='confirmed') FROM app.batches b WHERE id=$1 AND course_id=$2 FOR UPDATE`, c.BatchID, c.CourseID).Scan(&rev, &confirmed); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					err = ErrNotFound
				}
				return operationResult{}, err
			}
			if !confirmed {
				return operationResult{}, ErrOperation
			}
		}
		if rev != c.ExpectedRevision {
			return operationResult{}, ErrRevision
		}
		f, err = readCourse(ctx, tx, c.CourseID)
		if err != nil {
			return operationResult{}, err
		}
		for _, v := range f.course.Batches {
			if v.ID == c.BatchID {
				b = v
			}
		}
		if c.Kind == "batch_edit" || c.Kind == "batch_publication" {
			versions := b
			if c.Kind == "batch_edit" {
				versions = c.Batch
			}
			for _, version := range []*string{versions.PriceVersionID, versions.PolicyVersionID} {
				if version == nil {
					continue
				}
				if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.security_operations WHERE id=$1 AND state='confirmed')", *version).Scan(&confirmed); err != nil {
					return operationResult{}, err
				}
				if !confirmed {
					return operationResult{}, ErrOperation
				}
			}
		}
	}
	// Resource locks may wait after the first session check.
	if _, err := s.currentActor(ctx, tx, session, true); err != nil {
		return operationResult{}, err
	}
	typ, id := "course", c.CourseID
	if c.BatchID != "" {
		typ, id = "batch", c.BatchID
	}
	switch c.Kind {
	case "course_create":
		if c.Course.ImageURL != "" {
			return operationResult{}, ErrOperation
		}
		id = c.OperationID
		c.CourseID = id
		_, err = tx.Exec(ctx, `INSERT INTO app.courses(id,slug,title,summary,description,content_approval_ref,change_operation_id) VALUES($1,$2,$3,$4,$5,$6,$1)`, id, c.Course.Slug, c.Course.Title, c.Course.Summary, c.Course.Description, c.Course.ContentApprovalRef)
	case "course_edit":
		if f.course.Published || f.course.ImageURL != c.Course.ImageURL || (f.course.EverPublished && f.course.Slug != c.Course.Slug) {
			return operationResult{}, ErrOperation
		}
		_, err = tx.Exec(ctx, `UPDATE app.courses SET slug=$2,title=$3,summary=$4,description=$5,content_approval_ref=$6 WHERE id=$1`, id, c.Course.Slug, c.Course.Title, c.Course.Summary, c.Course.Description, c.Course.ContentApprovalRef)
	case "course_publication":
		if c.Published && len(catalog.CoursePublicationBlockers(courseInput(f.course))) > 0 {
			return operationResult{}, catalog.ErrPublicationBlocked
		}
		_, err = tx.Exec(ctx, "UPDATE app.courses SET published=$2,ever_published=ever_published OR $2 WHERE id=$1", id, c.Published)
	case "policy_create":
		typ, id = "policy", c.OperationID
		_, err = tx.Exec(ctx, `INSERT INTO app.catalog_policy_versions(id,course_id,terms,approval_ref) VALUES($1,$2,$3,$4)`, id, c.CourseID, c.Policy.Terms, c.Policy.ApprovalRef)
	case "batch_create":
		typ, id = "batch", c.OperationID
		_, err = tx.Exec(ctx, `INSERT INTO app.batches(id,course_id,title,starts_at,ends_at,sales_open_at,sales_close_at,schedule_disclosure,schedule_approval_ref,change_operation_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$1)`, id, c.CourseID, c.Batch.Title, c.Batch.StartsAt, c.Batch.EndsAt, c.Batch.SalesOpenAt, c.Batch.SalesCloseAt, c.Batch.ScheduleDisclosure, c.Batch.ScheduleApprovalRef)
	case "batch_edit":
		if b.Published {
			return operationResult{}, ErrOperation
		}
		_, err = tx.Exec(ctx, `UPDATE app.batches SET title=$2,starts_at=$3,ends_at=$4,sales_open_at=$5,sales_close_at=$6,schedule_disclosure=$7,schedule_approval_ref=$8,price_version_id=$9,policy_version_id=$10 WHERE id=$1`, id, c.Batch.Title, c.Batch.StartsAt, c.Batch.EndsAt, c.Batch.SalesOpenAt, c.Batch.SalesCloseAt, c.Batch.ScheduleDisclosure, c.Batch.ScheduleApprovalRef, c.Batch.PriceVersionID, c.Batch.PolicyVersionID)
	case "price_create":
		typ, id = "price", c.OperationID
		_, err = tx.Exec(ctx, `INSERT INTO app.catalog_price_versions(id,batch_id,total_paise,currency,tax_inclusive,tax_approval_ref) VALUES($1,$2,$3,$4,$5,$6)`, id, c.BatchID, c.Price.TotalPaise, c.Price.Currency, c.Price.TaxInclusive, c.Price.TaxApprovalRef)
	case "batch_publication":
		if c.Published && len(catalog.BatchPublicationBlockers(publicationInput(f, b), time.Now())) > 0 {
			return operationResult{}, catalog.ErrPublicationBlocked
		}
		_, err = tx.Exec(ctx, "UPDATE app.batches SET published=$2 WHERE id=$1", id, c.Published)
	case "assignment_create":
		target, readErr := currentAccount(ctx, tx, c.Assignment.AccountID)
		if readErr != nil {
			return operationResult{}, readErr
		}
		if target.Role != "instructor" || target.Blocked || !target.EmailVerified || !target.ProfileComplete {
			return operationResult{}, ErrOperation
		}
		var batchID *string
		if c.Assignment.Scope.Kind == "batch" {
			batchID = &c.Assignment.Scope.ID
		} else if c.Assignment.Scope.ID != c.CourseID {
			return operationResult{}, ErrOperation
		}
		typ, id = "assignment", c.OperationID
		_, err = tx.Exec(ctx, `INSERT INTO app.instructor_assignments(id,course_id,batch_id,account_id,grantor_id,starts_at,expires_at,operation_id) VALUES($1,$2,$3,$4,$5,$6,$7,$1)`, id, c.CourseID, batchID, c.Assignment.AccountID, a.ID, c.Assignment.StartsAt, c.Assignment.ExpiresAt)
	case "assignment_revoke":
		typ, id = "assignment", c.AssignmentID
		var n pgconn.CommandTag
		n, err = tx.Exec(ctx, `UPDATE app.instructor_assignments SET revoked_at=coalesce(revoked_at,clock_timestamp()),operation_id=$3 WHERE id=$1 AND course_id=$2`, id, c.CourseID, c.OperationID)
		if err == nil && n.RowsAffected() != 1 {
			return operationResult{}, ErrNotFound
		}
	default:
		return operationResult{}, ErrOperation
	}
	if err != nil {
		return operationResult{}, err
	}
	if strings.HasPrefix(c.Kind, "assignment_") {
		if _, err = tx.Exec(ctx, "UPDATE app.authorization_anchors SET revision=revision+1 WHERE account_id=$1", c.Assignment.AccountID); err != nil {
			return operationResult{}, err
		}
		if _, err = tx.Exec(ctx, "UPDATE app.accounts SET security_pending=$2 WHERE id=$1", c.Assignment.AccountID, c.OperationID); err != nil {
			return operationResult{}, err
		}
	}
	var revision uint64
	if c.Kind == "course_create" {
		revision = 1
	} else if c.BatchID != "" {
		err = tx.QueryRow(ctx, "UPDATE app.batches SET revision=revision+1,change_operation_id=$2 WHERE id=$1 RETURNING revision", c.BatchID, c.OperationID).Scan(&revision)
	} else {
		err = tx.QueryRow(ctx, "UPDATE app.courses SET revision=revision+1,change_operation_id=$2 WHERE id=$1 RETURNING revision", c.CourseID, c.OperationID).Scan(&revision)
	}
	if err != nil {
		return operationResult{}, err
	}
	_, err = tx.Exec(ctx, "INSERT INTO app.audit_events(id,actor_id,action,resource_id,revision,operation_id,reason) VALUES($1,$2,$3,$4,$5,$6,$7)", uuid.NewString(), a.ID, "catalogue_"+c.Kind, id, revision, c.OperationID, c.Reason)
	if err != nil {
		return operationResult{}, err
	}
	f, err = readCourse(ctx, tx, c.CourseID)
	if err != nil {
		return operationResult{}, err
	}
	snapshot, err := catalogueEvidence(c, f, id, revision)
	if err != nil {
		return operationResult{}, err
	}
	return operationResult{ResourceType: typ, ResourceID: id, Revision: revision, Catalogue: snapshot}, nil
}

func catalogueEvidence(c catalog.Change, f courseFacts, id string, revision uint64) (json.RawMessage, error) {
	var value any
	switch c.Kind {
	case "course_create", "course_edit":
		v := f.course
		v.Batches = nil
		v.Policies = nil
		v.Assignments = nil
		v.PublicationBlockers = nil
		value = v
	case "course_publication":
		value = struct {
			ID            string `json:"id"`
			Published     bool   `json:"published"`
			EverPublished bool   `json:"ever_published"`
		}{f.course.ID, f.course.Published, f.course.EverPublished}
	case "batch_create", "batch_edit", "batch_publication":
		for _, b := range f.course.Batches {
			if b.ID == id {
				b.Prices = nil
				b.PublicationBlockers = nil
				b.SalesState = ""
				value = b
			}
		}
	case "policy_create":
		for _, p := range f.course.Policies {
			if p.ID == id {
				value = p
			}
		}
	case "price_create":
		for _, b := range f.course.Batches {
			for _, p := range b.Prices {
				if p.ID == id {
					value = p
				}
			}
		}
	case "assignment_create", "assignment_revoke":
		for _, a := range f.course.Assignments {
			if a.ID == id {
				grantor := f.grantors[id]
				if grantor == "" {
					return nil, ErrOperation
				}
				value = struct {
					Assignment catalog.InstructorAssignment `json:"assignment"`
					GrantorID  string                       `json:"grantor_id"`
					CourseID   string                       `json:"course_id"`
				}{a, grantor, c.CourseID}
			}
		}
	}
	if value == nil {
		return nil, ErrOperation
	}
	return json.Marshal(struct {
		Resource any    `json:"resource"`
		CourseID string `json:"course_id"`
		BatchID  string `json:"batch_id,omitempty"`
		Revision uint64 `json:"revision"`
	}{value, c.CourseID, c.BatchID, revision})
}
