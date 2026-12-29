package assessments

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testBank() Bank {
	return Bank{ID: uuid.NewString(), SubjectID: uuid.NewString(), Version: 1, Questions: []KeyedQuestion{{Question: Question{ID: "a", Prompt: "Which shape has three sides?", Options: []Option{{ID: "x", Text: "Triangle"}, {ID: "y", Text: "Square"}}}, CorrectOptionID: "x"}, {Question: Question{ID: "b", Prompt: "Which comes after 4?", Options: []Option{{ID: "x", Text: "5"}, {ID: "y", Text: "3"}}}, CorrectOptionID: "x"}, {Question: Question{ID: "c", Prompt: "Which word names a colour?", Options: []Option{{ID: "x", Text: "Blue"}, {ID: "y", Text: "Table"}}}, CorrectOptionID: "x"}}}
}
func TestAssessmentScoring(t *testing.T) {
	b := testBank()
	for _, tt := range []struct {
		name             string
		answers          []Answer
		threshold, score int
		pass, invalid    bool
	}{
		{"unanswered", nil, 50, 0, false, false}, {"exact threshold", []Answer{{"a", "x"}, {"b", "x"}}, 66, 2, true, false}, {"no rounding", []Answer{{"a", "x"}, {"b", "x"}}, 67, 2, false, false}, {"wrong choice", []Answer{{"a", "y"}}, 1, 0, false, false}, {"duplicate", []Answer{{"a", "x"}, {"a", "x"}}, 50, 0, false, true}, {"unknown question", []Answer{{"foreign", "x"}}, 50, 0, false, true}, {"unknown option", []Answer{{"a", "z"}}, 50, 0, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r, e := Score(b, tt.answers, tt.threshold)
			if (e != nil) != tt.invalid || (!tt.invalid && (r.Score != tt.score || r.Passed != tt.pass || r.Total != 3)) {
				t.Fatal(r, e)
			}
		})
	}
	raw, _ := json.Marshal(Attempt{Questions: []Question{b.Questions[0].Question}})
	if strings.Contains(string(raw), "correct_option_id") {
		t.Fatal("answer key in public snapshot")
	}
}
func TestAssessmentChoices(t *testing.T) {
	c := Choice{ID: uuid.NewString(), Version: 1, Title: "Fixture bundle", Kind: "bundle", Currency: "INR", TotalPaise: 700, Items: []Item{{uuid.NewString(), "Shape practice", 300}, {uuid.NewString(), "Number practice", 400}}, Terms: "Nonproduction fixture", Nonproduction: true}
	if c.Validate() != nil {
		t.Fatal("valid fixture")
	}
	c.Items[1].AmountPaise++
	if c.Validate() == nil {
		t.Fatal("tampered sum")
	}
	c.Items[1].AmountPaise--
	c.Items[1].OfferID = c.Items[0].OfferID
	if c.Validate() == nil {
		t.Fatal("duplicate item")
	}
}
