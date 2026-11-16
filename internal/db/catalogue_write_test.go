package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

func TestCatalogueNestedUUIDs(t *testing.T) {
	id := "ab000000-0000-4000-8000-000000000001"
	now := time.Now().UTC()
	for _, field := range []string{"price_version_id", "policy_version_id", "account_id", "scope"} {
		t.Run(field, func(t *testing.T) {
			for _, value := range []string{id, "urn:uuid:" + id, strings.ToUpper(id)} {
				c := catalog.Change{OperationID: uuid.NewString(), Kind: "batch_edit", CourseID: id, ExpectedRevision: 1, Reason: "Local validation check", Batch: catalog.StaffBatch{Title: "Local batch", StartsAt: now.Add(time.Hour), SalesOpenAt: now, SalesCloseAt: now.Add(time.Minute)}}
				switch field {
				case "price_version_id":
					c.Batch.PriceVersionID = &value
				case "policy_version_id":
					c.Batch.PolicyVersionID = &value
				default:
					c.Kind = "assignment_create"
					c.Assignment = catalog.InstructorAssignment{AccountID: id, Scope: models.Scope{Kind: "course", ID: id}, StartsAt: now}
					if field == "account_id" {
						c.Assignment.AccountID = value
					} else {
						c.Assignment.Scope.ID = value
					}
				}
				err := validateCatalogue(c)
				if value == id && err != nil {
					t.Fatal("canonical UUID rejected", err)
				}
				var validation *catalog.ValidationError
				if value != id && !errors.As(err, &validation) {
					t.Fatal("noncanonical UUID accepted", value, err)
				}
			}
		})
	}
}

func TestCatalogueTextBeforeIntent(t *testing.T) {
	base := catalog.Change{OperationID: uuid.NewString(), Kind: "policy_create", ExpectedRevision: 1, Reason: "Reviewed local terms", Policy: catalog.PolicyVersion{Terms: "বাংলা\nEnglish", ApprovalRef: "local-evidence"}}
	if err := validateCatalogue(base); err != nil {
		t.Fatal("normal multilingual text", err)
	}
	for _, change := range []func(*catalog.Change){func(c *catalog.Change) { c.Policy.Terms = "hidden\x00text" }, func(c *catalog.Change) { c.Reason = "hidden\x00text" }, func(c *catalog.Change) { c.Policy.ApprovalRef = "hidden\x00reference" }} {
		c := base
		change(&c)
		var validation *catalog.ValidationError
		if !errors.As(validateCatalogue(c), &validation) {
			t.Fatal("NUL accepted before durable intent")
		}
	}
}

func TestCatalogueRejectsNoncanonicalOperationBeforeDatabase(t *testing.T) {
	repo := &IdentityStore{}
	for _, id := range []string{strings.ToUpper("ab000000-0000-4000-8000-000000000001"), "urn:uuid:ab000000-0000-4000-8000-000000000001", ""} {
		_, err := repo.CatalogueChange(context.Background(), identity.Session{}, catalog.Change{OperationID: id})
		var validation *catalog.ValidationError
		if !errors.As(err, &validation) {
			t.Fatal("ambiguous journal key reached database", err)
		}
	}
}

func TestCatalogueReceiptDoesNotRepeatVersionHistory(t *testing.T) {
	c := catalog.Change{Kind: "policy_create", CourseID: "course"}
	f := courseFacts{course: catalog.StaffCourse{ID: "course", Policies: []catalog.PolicyVersion{{ID: "old", Terms: strings.Repeat("x", 200000)}, {ID: "new", CourseID: "course", Terms: "Current immutable terms"}}}}
	body, err := catalogueEvidence(c, f, "new", 5)
	if err != nil || len(body) > 1000 || strings.Contains(string(body), `"old"`) {
		t.Fatal("receipt copied unrelated version history", len(body), err)
	}
}
