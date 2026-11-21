package discussions

import (
	"strings"
	"testing"
)

func TestPlainTextBounds(t *testing.T) {
	for _, s := range []string{"", "   ", "bad\x00text", "bad\x1btext", strings.Repeat("界", 4001), string([]byte{255})} {
		if ValidText(s, 4000) {
			t.Fatalf("unsafe or unbounded text accepted: %q", s[:min(len(s), 30)])
		}
	}
	for _, s := range []string{"<script>alert(1)</script>", "Line one\nLine two\tindent", strings.Repeat("界", 4000)} {
		if !ValidText(s, 4000) {
			t.Fatal("plain text rejected")
		}
	}
}

func TestMutationValidation(t *testing.T) {
	valid := Change{Kind: "ask", Key: "11111111-1111-4111-8111-111111111111", BatchID: "22222222-2222-4222-8222-222222222222", Title: "Question", Body: "Explain this rule."}
	if err := valid.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*Change){func(c *Change) { c.Key = "" }, func(c *Change) { c.Body = "" }, func(c *Change) { c.Kind = "peer_chat" }, func(c *Change) { c.ExpectedRevision = 1 }, func(c *Change) { c.QuestionID = c.BatchID }} {
		c := valid
		mutate(&c)
		if c.Validate() == nil {
			t.Fatal("invalid mutation accepted", c)
		}
	}
}
