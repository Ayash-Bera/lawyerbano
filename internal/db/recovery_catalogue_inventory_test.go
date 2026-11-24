package db

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/google/uuid"
)

var commandCatalogueKinds = []string{"course_create", "course_edit", "course_publication", "batch_create", "batch_edit", "batch_publication", "policy_create", "price_create", "assignment_create", "assignment_revoke"}

func commandCatalogueJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func commandCatalogueBind(t *testing.T, o securityOriginal, c catalog.Change) securityOriginal {
	t.Helper()
	body := commandCatalogueJSON(t, c)
	hash := sha256.Sum256(append([]byte(o.Kind+"|"+o.ActorID+"|"+o.TargetID+"|"), body...))
	var err error
	o.Hash = bytes.Clone(hash[:])
	o.Intent, err = encodeSecurityIntent(o.ID, o.Kind, o.ActorID, o.TargetID, o.Epoch, hash, body)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func commandCatalogueFixture(t *testing.T, kind string) (securityOriginal, catalog.Change) {
	t.Helper()
	now := time.Date(2026, 10, 1, 12, 0, 0, 123456000, time.UTC)
	id, actor, course, batch, target := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	c := catalog.Change{OperationID: id, Kind: kind, CourseID: course, ExpectedRevision: 7, Reason: "Original catalogue change"}
	f := courseFacts{course: catalog.StaffCourse{ID: course, Revision: 8}, grantors: map[string]string{}}
	typ, resourceID, rev := "course", course, uint64(8)
	switch kind {
	case "course_create", "course_edit":
		c.Course = catalog.StaffCourse{Slug: "original-course", Title: "Original title", Summary: "Original summary", Description: "Original description", ContentApprovalRef: "original-approval"}
		if kind == "course_create" {
			c.CourseID, c.ExpectedRevision = "", 0
			resourceID, course, rev = id, id, 1
		}
		f.course = c.Course
		f.course.ID, f.course.Revision = course, rev
	case "course_publication":
		c.Published = true
		f.course.Published, f.course.EverPublished = true, true
	case "batch_create", "batch_edit", "batch_publication":
		c.BatchID, typ, resourceID = batch, "batch", batch
		c.Batch = catalog.StaffBatch{Title: "Original batch", StartsAt: now.Add(time.Hour), SalesOpenAt: now, SalesCloseAt: now.Add(time.Minute), ScheduleDisclosure: "Original timetable", ScheduleApprovalRef: "original-schedule"}
		v := c.Batch
		v.ID, v.CourseID, v.Revision = batch, course, rev
		if kind == "batch_create" {
			c.BatchID, resourceID, v.ID, v.Revision = "", id, id, 1
		}
		if kind == "batch_publication" {
			c.Published, v.Published = true, true
		}
		f.course.Batches = []catalog.StaffBatch{v}
	case "policy_create":
		typ, resourceID = "policy", id
		c.Policy = catalog.PolicyVersion{Terms: "Original terms", ApprovalRef: "original-policy"}
		v := c.Policy
		v.ID, v.CourseID, v.CreatedAt = id, course, now
		f.course.Policies = []catalog.PolicyVersion{v}
	case "price_create":
		c.BatchID, typ, resourceID = batch, "price", id
		c.Price = catalog.PriceVersion{TotalPaise: 11800, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "original-tax"}
		v := c.Price
		v.ID, v.BatchID, v.CreatedAt = id, batch, now
		f.course.Batches = []catalog.StaffBatch{{ID: batch, Prices: []catalog.PriceVersion{v}}}
	case "assignment_create", "assignment_revoke":
		typ, resourceID = "assignment", id
		c.Assignment = catalog.InstructorAssignment{AccountID: target, Scope: models.Scope{Kind: "course", ID: course}, StartsAt: now}
		v := c.Assignment
		v.ID, v.DisplayName = id, "Original instructor"
		grantor := actor
		if kind == "assignment_revoke" {
			c.AssignmentID, resourceID = uuid.NewString(), ""
			resourceID, v.ID = c.AssignmentID, c.AssignmentID
			revoked := now.Add(time.Minute)
			v.RevokedAt, grantor = &revoked, uuid.NewString()
		}
		f.course.Assignments, f.grantors[resourceID] = []catalog.InstructorAssignment{v}, grantor
	default:
		t.Fatal("unknown fixture action", kind)
	}
	o := securityOriginal{ID: id, Kind: "catalogue_" + kind, ActorID: actor, State: "confirmed", Epoch: 1}
	if kind == "assignment_create" || kind == "assignment_revoke" {
		o.TargetID = target
	}
	o = commandCatalogueBind(t, o, c)
	projection := c
	projection.CourseID = course
	evidence, err := catalogueEvidence(projection, f, resourceID, rev)
	if err != nil {
		t.Fatal(err)
	}
	o.Result = commandCatalogueJSON(t, operationResult{ResourceType: typ, ResourceID: resourceID, Revision: rev, Catalogue: evidence})
	return o, c
}

func requireCommandCatalogue(t *testing.T, o securityOriginal, c catalog.Change) {
	t.Helper()
	got, err := decodeCommandCatalogueOriginal(o)
	if err != nil || !reflect.DeepEqual(got, c) || validateCommandSecurityOriginal(o) != nil {
		t.Fatal("original catalogue refused", o.Kind, err)
	}
}

func refuseCommandCatalogue(t *testing.T, o securityOriginal) {
	t.Helper()
	got, err := decodeCommandCatalogueOriginal(o)
	if !errors.Is(err, identity.ErrRecoveryUnavailable) || !reflect.DeepEqual(got, catalog.Change{}) || validateCommandSecurityOriginal(o) == nil {
		t.Fatal("invalid catalogue accepted", o.Kind, err)
	}
}

func TestCommandCatalogueOriginalsAndNonsuccess(t *testing.T) {
	for _, kind := range commandCatalogueKinds {
		t.Run(kind, func(t *testing.T) {
			o, c := commandCatalogueFixture(t, kind)
			requireCommandCatalogue(t, o, c)
			if validatePendingSecurityOriginal(o) == nil {
				t.Fatal("generic validator broadened")
			}
			for _, state := range []string{"prepared", "applied", "unknown"} {
				bad := o
				bad.State = state
				if state == "prepared" {
					bad.Result = nil
				}
				refuseCommandCatalogue(t, bad)
			}
			for _, code := range []string{"operation_aborted", "revision_conflict", "operation_conflict", "publication_blocked", "session_stale", "forbidden", "security_unavailable", "authentication_required", "not_found", "account_conflict", "last_super_admin"} {
				rejected := o
				rejected.Result = commandCatalogueJSON(t, operationResult{Error: code})
				requireCommandCatalogue(t, rejected, c)
				var mixed operationResult
				if json.Unmarshal(o.Result, &mixed) != nil {
					t.Fatal("fixture result")
				}
				mixed.Error = code
				rejected.Result = commandCatalogueJSON(t, mixed)
				refuseCommandCatalogue(t, rejected)
			}
			for _, raw := range []string{`{}`, `null`, `{"error":"unknown"}`, `{"error":null}`, `{"error":"operation_aborted","error":"operation_aborted"}`, `{"error":"operation_aborted","data":{}}`, `{"error":"operation_aborted"} {}`} {
				bad := o
				bad.Result = []byte(raw)
				refuseCommandCatalogue(t, bad)
			}
			requireCommandCatalogue(t, o, c)
		})
	}
}

func TestCommandCatalogueOriginalSubstitutions(t *testing.T) {
	for name, mutate := range map[string]func(*securityOriginal, *catalog.Change){
		"id":     func(o *securityOriginal, _ *catalog.Change) { o.ID = uuid.NewString() },
		"actor":  func(o *securityOriginal, _ *catalog.Change) { o.ActorID = uuid.NewString() },
		"target": func(o *securityOriginal, _ *catalog.Change) { o.TargetID = uuid.NewString() },
		"epoch":  func(o *securityOriginal, _ *catalog.Change) { o.Epoch++ },
		"hash":   func(o *securityOriginal, _ *catalog.Change) { o.Hash = make([]byte, 32) },
		"unknown kind": func(o *securityOriginal, c *catalog.Change) {
			o.Kind, c.Kind = "catalogue_unknown", "unknown"
			*o = commandCatalogueBind(t, *o, *c)
		},
		"request id rebound": func(o *securityOriginal, c *catalog.Change) {
			c.OperationID = uuid.NewString()
			*o = commandCatalogueBind(t, *o, *c)
		},
		"invalid request rebound": func(o *securityOriginal, c *catalog.Change) { c.Reason = ""; *o = commandCatalogueBind(t, *o, *c) },
		"noncanonical intent":     func(o *securityOriginal, _ *catalog.Change) { o.Intent = append(o.Intent, ' ') },
		"extra intent": func(o *securityOriginal, _ *catalog.Change) {
			o.Intent = append(bytes.Clone(o.Intent[:len(o.Intent)-1]), []byte(`,"future":null}`)...)
		},
		"duplicate request": func(o *securityOriginal, _ *catalog.Change) {
			o.Intent = []byte(strings.Replace(string(o.Intent), `"Kind":"course_create"`, `"Kind":"course_create","Kind":"course_create"`, 1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			o, c := commandCatalogueFixture(t, "course_create")
			bad, changed := o, c
			mutate(&bad, &changed)
			refuseCommandCatalogue(t, bad)
			requireCommandCatalogue(t, o, c)
		})
	}
	for _, kind := range commandCatalogueKinds {
		t.Run(kind, func(t *testing.T) {
			o, c := commandCatalogueFixture(t, kind)
			for _, mutate := range []func(*operationResult, *commandCatalogueEvidence){
				func(r *operationResult, _ *commandCatalogueEvidence) { r.ResourceID = uuid.NewString() },
				func(r *operationResult, _ *commandCatalogueEvidence) { r.ResourceType = "session" },
				func(r *operationResult, e *commandCatalogueEvidence) { r.Revision++; e.Revision++ },
				func(_ *operationResult, e *commandCatalogueEvidence) { e.CourseID = uuid.NewString() },
				func(_ *operationResult, e *commandCatalogueEvidence) { e.BatchID = uuid.NewString() },
				func(_ *operationResult, e *commandCatalogueEvidence) { e.Resource = []byte(`{}`) },
				func(r *operationResult, _ *commandCatalogueEvidence) { r.AccountID = o.ActorID },
			} {
				var r operationResult
				var e commandCatalogueEvidence
				if json.Unmarshal(o.Result, &r) != nil || json.Unmarshal(r.Catalogue, &e) != nil {
					t.Fatal("fixture")
				}
				mutate(&r, &e)
				r.Catalogue = commandCatalogueJSON(t, e)
				bad := o
				bad.Result = commandCatalogueJSON(t, r)
				refuseCommandCatalogue(t, bad)
				requireCommandCatalogue(t, o, c)
			}
		})
	}
}

func TestCommandCatalogueCompleteMembership(t *testing.T) {
	var originals []commandInventoryOriginal
	var records []recovery.Evidence
	var first securityOriginal
	var firstChange catalog.Change
	for _, kind := range commandCatalogueKinds {
		o, c := commandCatalogueFixture(t, kind)
		requireCommandCatalogue(t, o, c)
		if first.ID == "" {
			first, firstChange = o, c
		}
		originals = append(originals, commandInventoryOriginal{o.ID, o.Kind, o.State, o.Intent, securityReceipt(o)})
		records = append(records, recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "intent", Body: bytes.Clone(o.Intent)}, recovery.Evidence{OperationID: o.ID, Kind: o.Kind, Stage: "applied", Body: securityReceipt(o)})
	}
	check := func() {
		t.Helper()
		got, err := commandInventoryMembership(originals, records, "")
		if err != nil || len(got) != len(commandCatalogueKinds) {
			t.Fatal("complete original membership", got, err)
		}
	}
	check()
	for i := range records {
		missing := append(append([]recovery.Evidence(nil), records[:i]...), records[i+1:]...)
		if got, err := commandInventoryMembership(originals, missing, ""); err == nil || got != nil {
			t.Fatal("missing original accepted", i)
		}
		check()
	}
	for _, bad := range [][]recovery.Evidence{append(append([]recovery.Evidence(nil), records...), records[0]), append(append([]recovery.Evidence(nil), records...), recovery.Evidence{OperationID: uuid.NewString(), Kind: first.Kind, Stage: "intent", Body: first.Intent})} {
		if got, err := commandInventoryMembership(originals, bad, ""); err == nil || got != nil {
			t.Fatal("extra or duplicate accepted")
		}
		check()
	}
	firstChange.Reason += " changed"
	changed := commandCatalogueBind(t, first, firstChange)
	requireCommandCatalogue(t, changed, firstChange)
	bad := append([]commandInventoryOriginal(nil), originals...)
	bad[0] = commandInventoryOriginal{changed.ID, changed.Kind, changed.State, changed.Intent, securityReceipt(changed)}
	if got, err := commandInventoryMembership(bad, records, ""); err == nil || got != nil {
		t.Fatal("rebound SQL body reused old independent receipt")
	}
	check()
}

func TestCommandCatalogueReboundMeaningAndBounds(t *testing.T) {
	for _, kind := range commandCatalogueKinds {
		t.Run(kind, func(t *testing.T) {
			o, c := commandCatalogueFixture(t, kind)
			bad, changed := o, c
			switch kind {
			case "course_create", "course_edit":
				changed.Course.Title += " changed"
			case "course_publication", "batch_publication":
				changed.Published = !changed.Published
			case "batch_create", "batch_edit":
				changed.Batch.Title += " changed"
			case "policy_create":
				changed.Policy.Terms += " changed"
			case "price_create":
				changed.Price.TotalPaise++
			case "assignment_create":
				changed.Assignment.StartsAt = changed.Assignment.StartsAt.Add(time.Microsecond)
			case "assignment_revoke":
				changed.Assignment.AccountID = uuid.NewString()
				bad.TargetID = changed.Assignment.AccountID
			}
			if validateCatalogue(changed) != nil {
				t.Fatal("mutation must retain valid request")
			}
			bad = commandCatalogueBind(t, bad, changed)
			if !originalIntentBinding(bad.Intent, bad.ID, bad.Kind, bad.ActorID, bad.TargetID, "target_id", bad.Epoch, bad.Hash) {
				t.Fatal("rebound original association")
			}
			refuseCommandCatalogue(t, bad)
			requireCommandCatalogue(t, o, c)
		})
	}
	o, c := commandCatalogueFixture(t, "policy_create")
	c.Course.Description = strings.Repeat("x", (96<<10)-len(commandCatalogueJSON(t, c)))
	if len(commandCatalogueJSON(t, c)) != 96<<10 {
		t.Fatal("exact request boundary")
	}
	bounded := commandCatalogueBind(t, o, c)
	requireCommandCatalogue(t, bounded, c)
	c.Course.Description += "x"
	refuseCommandCatalogue(t, commandCatalogueBind(t, o, c))
	for _, field := range []string{"intent", "result"} {
		bad := o
		if field == "intent" {
			bad.Intent = bytes.Repeat([]byte(" "), (128<<10)+1)
		} else {
			bad.Result = bytes.Repeat([]byte(" "), (128<<10)+1)
		}
		refuseCommandCatalogue(t, bad)
	}
	o, c = commandCatalogueFixture(t, "policy_create")
	requireCommandCatalogue(t, o, c)
}

func TestCommandCatalogueRetainedPrecisionAndGrantor(t *testing.T) {
	for _, kind := range []string{"batch_create", "batch_edit", "assignment_create"} {
		o, c := commandCatalogueFixture(t, kind)
		if kind == "assignment_create" {
			c.Assignment.StartsAt = c.Assignment.StartsAt.Add(999 * time.Nanosecond)
		} else {
			c.Batch.StartsAt = c.Batch.StartsAt.Add(999 * time.Nanosecond)
		}
		o = commandCatalogueBind(t, o, c)
		requireCommandCatalogue(t, o, c)
		bad := c
		if kind == "assignment_create" {
			bad.Assignment.StartsAt = bad.Assignment.StartsAt.Add(time.Microsecond)
		} else {
			bad.Batch.StartsAt = bad.Batch.StartsAt.Add(time.Microsecond)
		}
		refuseCommandCatalogue(t, commandCatalogueBind(t, o, bad))
		requireCommandCatalogue(t, o, c)
	}
	o, c := commandCatalogueFixture(t, "assignment_revoke")
	requireCommandCatalogue(t, o, c)
	var r operationResult
	var e commandCatalogueEvidence
	if json.Unmarshal(o.Result, &r) != nil || json.Unmarshal(r.Catalogue, &e) != nil {
		t.Fatal("fixture")
	}
	var resource struct {
		Assignment catalog.InstructorAssignment `json:"assignment"`
		GrantorID  string                       `json:"grantor_id"`
		CourseID   string                       `json:"course_id"`
	}
	if json.Unmarshal(e.Resource, &resource) != nil || resource.GrantorID == o.ActorID {
		t.Fatal("distinct original grantor required")
	}
	resource.Assignment.AccountID = uuid.NewString()
	e.Resource = commandCatalogueJSON(t, resource)
	r.Catalogue = commandCatalogueJSON(t, e)
	bad := o
	bad.Result = commandCatalogueJSON(t, r)
	refuseCommandCatalogue(t, bad)
	requireCommandCatalogue(t, o, c)
}
