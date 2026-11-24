package db

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"math"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

func validateCommandSecurityOriginal(o securityOriginal) error {
	switch o.Kind {
	case "catalogue_course_create", "catalogue_course_edit", "catalogue_course_publication",
		"catalogue_batch_create", "catalogue_batch_edit", "catalogue_batch_publication",
		"catalogue_policy_create", "catalogue_price_create", "catalogue_assignment_create", "catalogue_assignment_revoke":
		_, err := decodeCommandCatalogueOriginal(o)
		return err
	default:
		return validatePendingSecurityOriginal(o)
	}
}

func decodeCommandCatalogueOriginal(o securityOriginal) (catalog.Change, error) {
	fail := func() (catalog.Change, error) { return catalog.Change{}, identity.ErrRecoveryUnavailable }
	if !canonicalID(o.ID) || !canonicalID(o.ActorID) || o.Epoch < 1 || o.State != "confirmed" || len(o.Intent) == 0 || len(o.Intent) > 128<<10 || len(o.Result) > 128<<10 || !boundedSecurityResult(o) || !originalIntentBinding(o.Intent, o.ID, o.Kind, o.ActorID, o.TargetID, "target_id", o.Epoch, o.Hash) {
		return fail()
	}
	var envelope struct {
		Request json.RawMessage `json:"request"`
	}
	if json.Unmarshal(o.Intent, &envelope) != nil {
		return fail()
	}
	var c catalog.Change
	if recovery.DecodeCanonical(envelope.Request, &c, 96<<10) != nil || c.OperationID != o.ID || o.Kind != "catalogue_"+c.Kind || validateCatalogue(c) != nil {
		return fail()
	}
	for _, id := range []string{c.CourseID, c.BatchID, c.AssignmentID} {
		if id != "" && !canonicalID(id) {
			return fail()
		}
	}
	if c.Kind != "course_create" && !canonicalID(c.CourseID) {
		return fail()
	}
	target := ""
	if c.Kind == "assignment_create" || c.Kind == "assignment_revoke" {
		target = c.Assignment.AccountID
		if !canonicalID(target) {
			return fail()
		}
	}
	if target != o.TargetID {
		return fail()
	}
	hash := sha256.Sum256(append([]byte(o.Kind+"|"+o.ActorID+"|"+o.TargetID+"|"), envelope.Request...))
	want, err := encodeSecurityIntent(o.ID, o.Kind, o.ActorID, o.TargetID, o.Epoch, hash, envelope.Request)
	if err != nil || !bytes.Equal(hash[:], o.Hash) || !bytes.Equal(want, o.Intent) {
		return fail()
	}
	var result operationResult
	if recovery.DecodeCanonical(o.Result, &result, 128<<10) != nil {
		return fail()
	}
	if result.Error != "" {
		if result.Error != "operation_aborted" && businessCode(codeError(result.Error)) != result.Error {
			return fail()
		}
		want, err := json.Marshal(operationResult{Error: result.Error})
		if err != nil || !bytes.Equal(want, o.Result) {
			return fail()
		}
		return c, nil
	}
	if checkCommandCatalogueResult(o, c, result) != nil {
		return fail()
	}
	return c, nil
}

type commandCatalogueEvidence struct {
	Resource json.RawMessage `json:"resource"`
	CourseID string          `json:"course_id"`
	BatchID  string          `json:"batch_id,omitempty"`
	Revision uint64          `json:"revision"`
}

func checkCommandCatalogueResult(o securityOriginal, c catalog.Change, r operationResult) error {
	bad := identity.ErrRecoveryUnavailable
	want, err := json.Marshal(operationResult{ResourceType: r.ResourceType, ResourceID: r.ResourceID, Revision: r.Revision, Catalogue: r.Catalogue})
	if err != nil || !bytes.Equal(want, o.Result) || !canonicalID(r.ResourceID) {
		return bad
	}
	courseID, revision := c.CourseID, c.ExpectedRevision+1
	if c.Kind == "course_create" {
		courseID, revision = o.ID, 1
	} else if c.ExpectedRevision >= math.MaxInt64 {
		return bad
	}
	var e commandCatalogueEvidence
	if recovery.DecodeCanonical(r.Catalogue, &e, 128<<10) != nil || e.CourseID != courseID || e.BatchID != c.BatchID || e.Revision != revision || r.Revision != revision {
		return bad
	}
	typ, id := "course", c.CourseID
	if c.BatchID != "" {
		typ, id = "batch", c.BatchID
	}
	switch c.Kind {
	case "course_create":
		id = o.ID
	case "batch_create":
		typ, id = "batch", o.ID
	case "policy_create":
		typ, id = "policy", o.ID
	case "price_create":
		typ, id = "price", o.ID
	case "assignment_create":
		typ, id = "assignment", o.ID
	case "assignment_revoke":
		typ, id = "assignment", c.AssignmentID
	}
	if r.ResourceType != typ || r.ResourceID != id {
		return bad
	}
	f := courseFacts{course: catalog.StaffCourse{ID: courseID}, grantors: map[string]string{}}
	switch c.Kind {
	case "course_create", "course_edit":
		var v catalog.StaffCourse
		if recovery.DecodeCanonical(e.Resource, &v, 128<<10) != nil || v.ID != courseID || v.Revision != revision || v.Published || v.Slug != c.Course.Slug || v.Title != c.Course.Title || v.Summary != c.Course.Summary || v.Description != c.Course.Description || v.ImageURL != c.Course.ImageURL || v.ContentApprovalRef != c.Course.ContentApprovalRef {
			return bad
		}
		if c.Kind == "course_create" && (v.EverPublished || v.ImageURL != "") {
			return bad
		}
		f.course = v
	case "course_publication":
		var v struct {
			ID            string `json:"id"`
			Published     bool   `json:"published"`
			EverPublished bool   `json:"ever_published"`
		}
		if recovery.DecodeCanonical(e.Resource, &v, 128<<10) != nil || v.ID != courseID || v.Published != c.Published || (v.Published && !v.EverPublished) {
			return bad
		}
		f.course.Published, f.course.EverPublished = v.Published, v.EverPublished
	case "batch_create", "batch_edit", "batch_publication":
		var v catalog.StaffBatch
		if recovery.DecodeCanonical(e.Resource, &v, 128<<10) != nil || v.ID != id || v.CourseID != courseID || len(catalog.ValidateBatchDraft(batchInput(v))) != 0 {
			return bad
		}
		if c.Kind == "batch_create" {
			if v.Revision != 1 || v.PriceVersionID != nil || v.PolicyVersionID != nil {
				return bad
			}
		} else if v.Revision != revision {
			return bad
		}
		for _, version := range []*string{v.PriceVersionID, v.PolicyVersionID} {
			if version != nil && !canonicalID(*version) {
				return bad
			}
		}
		if c.Kind == "batch_publication" {
			if v.Published != c.Published {
				return bad
			}
		} else if v.Published || v.Title != c.Batch.Title || !commandCatalogueTime(v.StartsAt, c.Batch.StartsAt) || !commandCatalogueOptionalTime(v.EndsAt, c.Batch.EndsAt) || !commandCatalogueTime(v.SalesOpenAt, c.Batch.SalesOpenAt) || !commandCatalogueTime(v.SalesCloseAt, c.Batch.SalesCloseAt) || v.ScheduleDisclosure != c.Batch.ScheduleDisclosure || v.ScheduleApprovalRef != c.Batch.ScheduleApprovalRef {
			return bad
		}
		if c.Kind == "batch_edit" && (!sameRecoveryHistory(v.PriceVersionID, c.Batch.PriceVersionID) || !sameRecoveryHistory(v.PolicyVersionID, c.Batch.PolicyVersionID)) {
			return bad
		}
		f.course.Batches = []catalog.StaffBatch{v}
	case "policy_create":
		var v catalog.PolicyVersion
		if recovery.DecodeCanonical(e.Resource, &v, 128<<10) != nil || v.ID != id || v.CourseID != courseID || v.Terms != c.Policy.Terms || v.ApprovalRef != c.Policy.ApprovalRef || v.CreatedAt.IsZero() {
			return bad
		}
		f.course.Policies = []catalog.PolicyVersion{v}
	case "price_create":
		var v catalog.PriceVersion
		if recovery.DecodeCanonical(e.Resource, &v, 128<<10) != nil || v.ID != id || !canonicalID(c.BatchID) || v.BatchID != c.BatchID || v.TotalPaise != c.Price.TotalPaise || v.Currency != c.Price.Currency || v.TaxInclusive != c.Price.TaxInclusive || v.TaxApprovalRef != c.Price.TaxApprovalRef || v.CreatedAt.IsZero() {
			return bad
		}
		f.course.Batches = []catalog.StaffBatch{{ID: c.BatchID, Prices: []catalog.PriceVersion{v}}}
	case "assignment_create", "assignment_revoke":
		var v struct {
			Assignment catalog.InstructorAssignment `json:"assignment"`
			GrantorID  string                       `json:"grantor_id"`
			CourseID   string                       `json:"course_id"`
		}
		if recovery.DecodeCanonical(e.Resource, &v, 128<<10) != nil || v.CourseID != courseID || !canonicalID(v.GrantorID) || v.Assignment.ID != id || v.Assignment.AccountID != o.TargetID || v.Assignment.StartsAt.IsZero() || (v.Assignment.ExpiresAt != nil && !v.Assignment.ExpiresAt.After(v.Assignment.StartsAt)) {
			return bad
		}
		a := v.Assignment
		if (a.Scope.Kind != "course" && a.Scope.Kind != "batch") || !canonicalID(a.Scope.ID) || (a.Scope.Kind == "course" && a.Scope.ID != courseID) {
			return bad
		}
		if c.Kind == "assignment_create" {
			if v.GrantorID != o.ActorID || a.Scope != c.Assignment.Scope || !commandCatalogueTime(a.StartsAt, c.Assignment.StartsAt) || !commandCatalogueOptionalTime(a.ExpiresAt, c.Assignment.ExpiresAt) || a.RevokedAt != nil {
				return bad
			}
		} else if a.RevokedAt == nil || a.RevokedAt.IsZero() {
			return bad
		}
		f.course.Assignments, f.grantors[id] = []catalog.InstructorAssignment{a}, v.GrantorID
	default:
		return bad
	}
	// Reuse the producer's projection to reject extra histories or alternate shapes.
	c.CourseID = courseID
	want, err = catalogueEvidence(c, f, id, revision)
	if err != nil || !bytes.Equal(want, r.Catalogue) {
		return bad
	}
	return nil
}

func commandCatalogueTime(stored, original time.Time) bool {
	// The configured pgx simple protocol writes timestamps at microsecond precision.
	return stored.Equal(original.Truncate(time.Microsecond))
}

func commandCatalogueOptionalTime(stored, original *time.Time) bool {
	if stored == nil || original == nil {
		return stored == nil && original == nil
	}
	return commandCatalogueTime(*stored, *original)
}
