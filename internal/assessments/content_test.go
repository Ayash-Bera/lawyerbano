package assessments

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testContent() ContentPackage {
	b := testBank()
	o := Offer{ID: uuid.NewString(), SubjectID: b.SubjectID, Version: 1, BankID: b.ID, Title: "NONPRODUCTION practice", QuestionCount: 3, DurationSeconds: 120, PassPercent: 67, MaxAttempts: 3, Terms: "Disposable fixture only", Nonproduction: true}
	c := Choice{ID: uuid.NewString(), Version: 1, Title: "NONPRODUCTION single", Kind: "single", Currency: "INR", TotalPaise: 300, Items: []Item{{OfferID: o.ID, Title: o.Title, AmountPaise: 300}}, Terms: o.Terms, Nonproduction: true}
	return ContentPackage{Version: 1, Drafts: []Draft{{Bank: &b}, {Offer: &o}, {Choice: &c}}, Publications: []Publication{{Kind: "offer", ID: o.ID, ApprovalRef: "disposable fixture", Published: true}, {Kind: "choice", ID: c.ID, ApprovalRef: "disposable fixture", Published: true}}}
}

func TestAssessmentPrivateContentValidation(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*ContentPackage)
	}{
		{"wrapper version", func(p *ContentPackage) { p.Version++ }},
		{"missing drafts", func(p *ContentPackage) { p.Drafts = nil }},
		{"missing key", func(p *ContentPackage) { p.Drafts[0].Bank.Questions[0].CorrectOptionID = "missing" }},
		{"mixed draft", func(p *ContentPackage) { p.Drafts[0].Offer = p.Drafts[1].Offer }},
		{"wrong subject", func(p *ContentPackage) { p.Drafts[1].Offer.SubjectID = uuid.NewString() }},
		{"wrong count", func(p *ContentPackage) { p.Drafts[1].Offer.QuestionCount++ }},
		{"implicit retakes", func(p *ContentPackage) { p.Drafts[1].Offer.MaxAttempts = 0 }},
		{"changed price total", func(p *ContentPackage) { p.Drafts[2].Choice.TotalPaise++ }},
		{"wrong item title", func(p *ContentPackage) { p.Drafts[2].Choice.Items[0].Title = "mismatch" }},
		{"mixed fixture flags", func(p *ContentPackage) { p.Drafts[2].Choice.Nonproduction = false }},
		{"missing bank dependency", func(p *ContentPackage) { p.Drafts[0], p.Drafts[1] = p.Drafts[1], p.Drafts[0] }},
		{"duplicate ID", func(p *ContentPackage) { p.Drafts = append(p.Drafts, p.Drafts[0]) }},
		{"duplicate bank version", func(p *ContentPackage) {
			b := *p.Drafts[0].Bank
			b.ID = uuid.NewString()
			p.Drafts = append(p.Drafts, Draft{Bank: &b})
		}},
		{"missing approval", func(p *ContentPackage) { p.Publications[0].ApprovalRef = " " }},
		{"unknown publication", func(p *ContentPackage) { p.Publications[0].ID = uuid.NewString() }},
		{"unpublished offer", func(p *ContentPackage) { p.Publications[0].Published = false }},
		{"wrong publication order", func(p *ContentPackage) { p.Publications[0], p.Publications[1] = p.Publications[1], p.Publications[0] }},
		{"duplicate publication", func(p *ContentPackage) { p.Publications = append(p.Publications, p.Publications[0]) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := testContent()
			if err := p.Validate(); err != nil {
				t.Fatal("valid fixture", err)
			}
			tt.change(&p)
			if p.Validate() == nil {
				t.Fatal("invalid content accepted")
			}
		})
	}
	p := testContent()
	raw, _ := json.Marshal(p)
	if got, err := DecodeContent(strings.NewReader(string(raw))); err != nil || len(got.Drafts) != 3 {
		t.Fatal("valid private package", err)
	}
	for _, bad := range []string{string(raw) + "{}", strings.Replace(string(raw), `"correct_option_id":`, `"secret_answer":`, 1), strings.Repeat(" ", 4<<20) + string(raw)} {
		if _, err := DecodeContent(strings.NewReader(bad)); err == nil || strings.Contains(err.Error(), "Which shape") {
			t.Fatal("invalid or disclosed private JSON", err)
		}
	}
	p.Publications = nil
	if p.Validate() != nil {
		t.Fatal("draft-only package rejected")
	}
}
