package db

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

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
	body, err := catalogueEvidence(c, f, "new", "actor", 5)
	if err != nil || len(body) > 1000 || strings.Contains(string(body), `"old"`) {
		t.Fatal("receipt copied unrelated version history", len(body), err)
	}
}
