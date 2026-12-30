package assessments

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testQuiz() (Bank, Offer) {
	b := Bank{ID: uuid.NewString(), SubjectID: uuid.NewString(), Version: 1}
	for topic := 0; topic < 5; topic++ {
		for n := 0; n < 5; n++ {
			b.Questions = append(b.Questions, KeyedQuestion{Question: Question{ID: fmt.Sprintf("t%dq%d", topic, n), Prompt: "Choose the word for a square.", Options: []Option{{"square", "Square"}, {"circle", "Circle"}}}, CorrectOptionID: "square", TopicID: fmt.Sprintf("topic%d", topic), ReviewStatus: "Approved"})
		}
	}
	o := Offer{ID: uuid.NewString(), SubjectID: b.SubjectID, BankID: b.ID, Version: 1, Title: "NONPRODUCTION topic exercise", QuestionCount: 15, DurationSeconds: 600, PassPercent: 50, MaxAttempts: 3, Terms: "Disposable test only", Nonproduction: true, Quiz: &QuizPolicy{Version: 1, Audience: "student", TopicCount: 5, QuestionsPerTopic: 3, PassCount: 8, CertificateTitle: "NONPRODUCTION practice result", CertificatePrefix: "TEST-"}}
	return b, o
}

func TestQuizSelectionAndScoring(t *testing.T) {
	b, o := testQuiz()
	s, err := NewSelection(b, o)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := SelectedBank(b, o, s)
	if err != nil || len(selected.Questions) != 15 {
		t.Fatal("selection count", err)
	}
	topics, ids := map[string]int{}, map[string]bool{}
	for _, q := range selected.Questions {
		topics[q.TopicID]++
		if ids[q.ID] || !reflect.DeepEqual(q.Options, b.Questions[0].Options) {
			t.Fatal("duplicate question or reordered options")
		}
		ids[q.ID] = true
	}
	for _, count := range topics {
		if count != 3 {
			t.Fatal("topic quota", count)
		}
	}
	for n := 0; n < 5; n++ {
		again, err := SelectedBank(b, o, s)
		if err != nil || !reflect.DeepEqual(again, selected) {
			t.Fatal("unstable refresh", err)
		}
	}
	for _, count := range []int{0, 7, 8, 15} {
		answers := []Answer{}
		for _, q := range selected.Questions[:count] {
			answers = append(answers, Answer{q.ID, q.CorrectOptionID})
		}
		result, err := ScoreOffer(selected, o, answers)
		if err != nil || result.Total != 15 || result.Score != count || result.Passed != (count >= 8) {
			t.Fatal("exact threshold", count, result, err)
		}
	}
	for _, q := range b.Questions {
		if !ids[q.ID] {
			if _, err := ScoreOffer(selected, o, []Answer{{q.ID, q.CorrectOptionID}}); err == nil {
				t.Fatal("unselected answer accepted")
			}
			break
		}
	}
	questions := []Question{}
	for _, q := range selected.Questions {
		questions = append(questions, q.Question)
	}
	raw, _ := json.Marshal(Attempt{Questions: questions})
	for _, private := range []string{"seed", "correct_option_id", "review_status", "topic_id"} {
		if strings.Contains(string(raw), private) {
			t.Fatal("private selection data in response")
		}
	}
	for _, mutate := range []func(*Selection){func(v *Selection) { v.Seed = strings.Repeat("f", 64) }, func(v *Selection) { v.BankVersion++ }, func(v *Selection) { v.Version++ }, func(v *Selection) { v.BankID = uuid.NewString() }, func(v *Selection) { v.QuestionIDs[0] = v.QuestionIDs[1] }} {
		copy := *s
		copy.QuestionIDs = append([]string(nil), s.QuestionIDs...)
		mutate(&copy)
		if _, err := SelectedBank(b, o, &copy); err == nil {
			t.Fatal("altered selection accepted")
		}
	}
}

func TestQuizDraftAndApprovalBoundaries(t *testing.T) {
	b, o := testQuiz()
	b.Questions[0].ReviewStatus = "Pending"
	p := ContentPackage{Version: 1, Drafts: []Draft{{Bank: &b}, {Offer: &o}}}
	if err := p.Validate(); err != nil {
		t.Fatal("private pending draft", err)
	}
	p.Publications = []Publication{{Kind: "offer", ID: o.ID, Published: true, ApprovalRef: "test-only"}}
	if p.Validate() == nil {
		t.Fatal("pending question published")
	}
	if _, err := NewSelection(b, o); err == nil {
		t.Fatal("pending bank used")
	}
	p.Publications[0].Published = false
	if err := p.Validate(); err != nil {
		t.Fatal("withdrawal blocked", err)
	}
	for _, tt := range []struct {
		name   string
		change func(*Bank, *Offer)
	}{
		{"missing topic", func(b *Bank, _ *Offer) { b.Questions[0].TopicID = "" }},
		{"missing status", func(b *Bank, _ *Offer) { b.Questions[0].ReviewStatus = "" }},
		{"unrecognized status", func(b *Bank, _ *Offer) { b.Questions[0].ReviewStatus = "Ready" }},
		{"six topics", func(b *Bank, _ *Offer) { b.Questions[0].TopicID = "extra" }},
		{"short topic", func(b *Bank, _ *Offer) { b.Questions = b.Questions[3:] }},
		{"wrong count", func(_ *Bank, o *Offer) { o.QuestionCount = 16 }},
		{"rounded threshold", func(_ *Bank, o *Offer) { o.PassPercent = 54 }},
		{"wrong pass count", func(_ *Bank, o *Offer) { o.Quiz.PassCount = 7 }},
		{"wrong timer", func(_ *Bank, o *Offer) { o.DurationSeconds = 900 }},
		{"wrong allowance", func(_ *Bank, o *Offer) { o.MaxAttempts = 4 }},
		{"missing practice field", func(_ *Bank, o *Offer) { o.Quiz.Audience = "advocate" }},
		{"irrelevant practice field", func(_ *Bank, o *Offer) { o.Quiz.AdvocateField = "civil" }},
		{"certificate prefix", func(_ *Bank, o *Offer) { o.Quiz.CertificatePrefix = "../" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bank, offer := testQuiz()
			tt.change(&bank, &offer)
			if bank.ValidateOffer(offer) == nil {
				t.Fatal("invalid quiz accepted")
			}
		})
	}
}

func TestQuizNeedsChangeReviewStatus(t *testing.T) {
	b, o := testQuiz()
	b.Questions[0].ReviewStatus = "Needs change"
	p := ContentPackage{Version: 1, Drafts: []Draft{{Bank: &b}, {Offer: &o}}}
	if err := p.Validate(); err != nil {
		t.Fatal("review correction draft rejected", err)
	}
	if b.Reviewed() {
		t.Fatal("review correction treated as approved")
	}
	if _, err := NewSelection(b, o); err == nil {
		t.Fatal("review correction question selected")
	}
	p.Publications = []Publication{{Kind: "offer", ID: o.ID, Published: true, ApprovalRef: "test-only"}}
	if p.Validate() == nil {
		t.Fatal("review correction published")
	}
	p.Publications[0].Published = false
	if err := p.Validate(); err != nil {
		t.Fatal("review correction blocked withdrawal", err)
	}
}

func TestQuizLegacyJSONAndSelection(t *testing.T) {
	p := testContent()
	b, o := *p.Drafts[0].Bank, *p.Drafts[1].Offer
	got, err := SelectedBank(b, o, nil)
	if err != nil || !reflect.DeepEqual(got, b) {
		t.Fatal("legacy whole-bank behavior", err)
	}
	raw, _ := json.Marshal(p)
	for _, field := range []string{"quiz", "topic_id", "review_status"} {
		if strings.Contains(string(raw), field) {
			t.Fatal("legacy receipt bytes gained new field")
		}
	}
}

func TestQuizSelectionVersionOneVector(t *testing.T) {
	b, o := testQuiz()
	questions, err := selectQuestions(b, o, strings.Repeat("00", 32))
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, q := range questions {
		ids = append(ids, q.ID)
	}
	want := []string{"t1q3", "t0q2", "t1q2", "t3q1", "t4q0", "t4q4", "t3q3", "t0q0", "t2q2", "t0q4", "t1q1", "t4q1", "t2q0", "t3q4", "t2q1"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatal("version one selection changed", ids)
	}
}
