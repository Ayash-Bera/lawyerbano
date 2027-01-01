package assessments

import (
	"strings"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

func ID(s string) bool { id, e := uuid.Parse(s); return e == nil && id != uuid.Nil && id.String() == s }
func bounded(s string, n int) bool {
	return utf8.ValidString(s) && strings.TrimSpace(s) != "" && len(s) <= n
}
func (b Bank) Validate() error {
	if !ID(b.ID) || !ID(b.SubjectID) || b.Version < 1 || len(b.Questions) < 1 || len(b.Questions) > 100 {
		return ErrValidation
	}
	seen := map[string]bool{}
	tagged := 0
	for _, q := range b.Questions {
		if !bounded(q.ID, 80) || seen[q.ID] || !bounded(q.Prompt, 2000) || len(q.Options) < 2 || len(q.Options) > 8 {
			return ErrValidation
		}
		seen[q.ID] = true
		if q.TopicID != "" || q.ReviewStatus != "" {
			if !bounded(q.TopicID, 80) || (q.ReviewStatus != "Pending" && q.ReviewStatus != "Approved" && q.ReviewStatus != "Needs change") {
				return ErrValidation
			}
			tagged++
		}
		options := map[string]bool{}
		for _, o := range q.Options {
			if !bounded(o.ID, 80) || options[o.ID] || !bounded(o.Text, 1000) {
				return ErrValidation
			}
			options[o.ID] = true
		}
		if !options[q.CorrectOptionID] {
			return ErrValidation
		}
	}
	if tagged != 0 && tagged != len(b.Questions) {
		return ErrValidation
	}
	return nil
}
func (o Offer) Validate() error {
	if !ID(o.ID) || !ID(o.SubjectID) || !ID(o.BankID) || o.Version < 1 || !bounded(o.Title, 200) || len(o.Summary) > 2000 || !bounded(o.Terms, 4000) || o.QuestionCount < 1 || o.QuestionCount > 100 || o.DurationSeconds < 30 || o.DurationSeconds > 7200 || o.PassPercent < 1 || o.PassPercent > 100 || o.MaxAttempts < 1 || o.MaxAttempts > 20 || o.RetakeDelaySeconds < 0 || o.RetakeDelaySeconds > 2592000 {
		return ErrValidation
	}
	if o.Quiz != nil && (o.Quiz.Validate() != nil || o.QuestionCount != 15 || o.DurationSeconds != 600 || o.PassPercent != 50 || o.MaxAttempts != 3 || o.RetakeDelaySeconds != 0) {
		return ErrValidation
	}
	return nil
}
func (c Choice) Validate() error {
	if !ID(c.ID) || c.Version < 1 || !bounded(c.Title, 200) || !bounded(c.Terms, 4000) || c.Currency != "INR" || c.TotalPaise < 100 || c.TotalPaise > 100000000 || len(c.Items) < 1 || len(c.Items) > 20 || (c.Kind != "single" && c.Kind != "bundle") || (c.Kind == "single" && len(c.Items) != 1) || (c.Kind == "bundle" && len(c.Items) < 2) {
		return ErrValidation
	}
	sum := int64(0)
	seen := map[string]bool{}
	for _, i := range c.Items {
		if !ID(i.OfferID) || seen[i.OfferID] || !bounded(i.Title, 200) || i.AmountPaise < 1 || i.AmountPaise > c.TotalPaise {
			return ErrValidation
		}
		seen[i.OfferID] = true
		sum += i.AmountPaise
	}
	if c.Commercial != nil {
		if c.Commercial.Validate(c) != nil {
			return ErrValidation
		}
		for _, r := range c.Commercial.Resources {
			sum += r.AmountPaise
		}
	}
	if sum != c.TotalPaise {
		return ErrValidation
	}
	return nil
}
func (s Start) Validate() error {
	if !ID(s.OfferID) || !bounded(s.Name, 160) || len(s.Profile) > 500 {
		return ErrValidation
	}
	return nil
}
func (c CreateOrder) Validate() error {
	if !ID(c.ChoiceID) || !c.AcceptTerms || (c.AttemptID != "" && !ID(c.AttemptID)) || (c.CustomerPhone != "" && !payments.ValidCustomerPhone(c.CustomerPhone)) {
		return ErrValidation
	}
	return nil
}
func Score(b Bank, answers []Answer, pass int) (Result, error) {
	result := Result{Total: len(b.Questions)}
	if b.Validate() != nil || pass < 1 || pass > 100 || len(answers) > len(b.Questions) {
		return result, ErrValidation
	}
	questions := map[string]KeyedQuestion{}
	for _, q := range b.Questions {
		questions[q.ID] = q
	}
	seen := map[string]bool{}
	for _, a := range answers {
		q, ok := questions[a.QuestionID]
		if !ok || seen[a.QuestionID] {
			return result, ErrValidation
		}
		seen[a.QuestionID] = true
		valid := false
		for _, o := range q.Options {
			if o.ID == a.OptionID {
				valid = true
			}
		}
		if !valid {
			return result, ErrValidation
		}
		if q.CorrectOptionID == a.OptionID {
			result.Score++
		}
	}
	result.Passed = result.Score*100 >= result.Total*pass
	return result, nil
}
