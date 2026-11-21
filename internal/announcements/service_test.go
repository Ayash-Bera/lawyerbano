package announcements

import (
	"encoding/json"
	"testing"
)

func TestPublicationRequiresExplicitCategory(t *testing.T) {
	for _, category := range []string{"", "transactional", "OPERATIONAL", "operational", "promotional"} {
		c := Change{Kind: "publish", Key: "11111111-1111-4111-8111-111111111111", ID: "22222222-2222-4222-8222-222222222222", Scope: Scope{Kind: "platform"}, ExpectedRevision: 1}
		raw, _ := json.Marshal(map[string]string{"Category": category})
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		want := category == "operational" || category == "promotional"
		if (c.Validate() == nil) != want {
			t.Errorf("category %q accepted=%v want=%v", category, c.Validate() == nil, want)
		}
	}
}

func TestScopeAndRevisionValidation(t *testing.T) {
	c := Change{Kind: "create", Key: "11111111-1111-4111-8111-111111111111", Scope: Scope{Kind: "platform"}, Title: "Notice", Body: "Class information"}
	if c.Validate() != nil {
		t.Fatal("valid input rejected")
	}
	for _, change := range []func(*Change){func(v *Change) { v.Scope.ID = c.Key }, func(v *Change) { v.Scope.Kind = "class" }, func(v *Change) { v.Body = "" }, func(v *Change) { v.ExpectedRevision = 1 }, func(v *Change) { v.Kind = "publish" }} {
		v := c
		change(&v)
		if v.Validate() == nil {
			t.Fatal("invalid change accepted", v)
		}
	}
	c.Category = "operational"
	if c.Validate() == nil {
		t.Fatal("draft accepted publication classification")
	}
}
