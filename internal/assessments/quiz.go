package assessments

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
)

type QuizPolicy struct {
	Version           int    `json:"version"`
	Audience          string `json:"audience"`
	AdvocateField     string `json:"advocate_field,omitempty"`
	TopicCount        int    `json:"topic_count"`
	QuestionsPerTopic int    `json:"questions_per_topic"`
	PassCount         int    `json:"pass_count"`
	CertificateTitle  string `json:"certificate_title"`
	CertificatePrefix string `json:"certificate_prefix"`
}

func (p QuizPolicy) Validate() error {
	if p.Version != 1 || p.TopicCount != 5 || p.QuestionsPerTopic != 3 || p.PassCount != 8 || !bounded(p.CertificateTitle, 200) || len(p.CertificatePrefix) < 2 || len(p.CertificatePrefix) > 24 || !strings.HasSuffix(p.CertificatePrefix, "-") {
		return ErrValidation
	}
	for _, c := range p.CertificatePrefix {
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' {
			return ErrValidation
		}
	}
	if p.Audience == "advocate" {
		switch p.AdvocateField {
		case "civil", "criminal", "corporate", "cyber_crime", "income_tax":
			return nil
		}
		return ErrValidation
	}
	if p.AdvocateField != "" || (p.Audience != "student" && p.Audience != "hr" && p.Audience != "business") {
		return ErrValidation
	}
	return nil
}

func (b Bank) ValidateOffer(o Offer) error {
	if b.Validate() != nil || o.Validate() != nil || b.ID != o.BankID || b.SubjectID != o.SubjectID {
		return ErrValidation
	}
	if o.Quiz == nil {
		if len(b.Questions) != o.QuestionCount {
			return ErrValidation
		}
		return nil
	}
	topics := map[string]int{}
	for _, q := range b.Questions {
		if q.TopicID == "" {
			return ErrValidation
		}
		topics[q.TopicID]++
	}
	if len(topics) != o.Quiz.TopicCount {
		return ErrValidation
	}
	for _, count := range topics {
		if count < o.Quiz.QuestionsPerTopic {
			return ErrValidation
		}
	}
	return nil
}

func (b Bank) Reviewed() bool {
	for _, q := range b.Questions {
		if q.ReviewStatus != "" && q.ReviewStatus != "Approved" {
			return false
		}
	}
	return true
}

// Selection is private receipt data, never part of an Attempt response.
type Selection struct {
	Version     int      `json:"version"`
	BankID      string   `json:"bank_id"`
	BankVersion int      `json:"bank_version"`
	Seed        string   `json:"seed"`
	QuestionIDs []string `json:"question_ids"`
}

func NewSelection(b Bank, o Offer) (*Selection, error) {
	var seed [32]byte
	if _, err := rand.Read(seed[:]); err != nil {
		return nil, fmt.Errorf("assessment selection seed: %w", err)
	}
	selected, err := selectQuestions(b, o, hex.EncodeToString(seed[:]))
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(selected))
	for _, q := range selected {
		ids = append(ids, q.ID)
	}
	return &Selection{1, b.ID, b.Version, hex.EncodeToString(seed[:]), ids}, nil
}

func SelectedBank(b Bank, o Offer, selection *Selection) (Bank, error) {
	if b.ValidateOffer(o) != nil {
		return Bank{}, ErrValidation
	}
	if o.Quiz == nil {
		if selection != nil {
			return Bank{}, ErrValidation
		}
		return b, nil
	}
	if selection == nil || selection.Version != 1 || selection.BankID != b.ID || selection.BankVersion != b.Version {
		return Bank{}, ErrValidation
	}
	questions, err := selectQuestions(b, o, selection.Seed)
	if err != nil {
		return Bank{}, err
	}
	ids := make([]string, 0, len(questions))
	for _, q := range questions {
		ids = append(ids, q.ID)
	}
	if !slices.Equal(ids, selection.QuestionIDs) {
		return Bank{}, ErrValidation
	}
	b.Questions = questions
	return b, nil
}

func selectQuestions(b Bank, o Offer, seed string) ([]KeyedQuestion, error) {
	raw, err := hex.DecodeString(seed)
	if err != nil || len(raw) != 32 || hex.EncodeToString(raw) != seed || o.Quiz == nil || b.ValidateOffer(o) != nil || !b.Reviewed() {
		return nil, ErrValidation
	}
	topics := map[string][]KeyedQuestion{}
	for _, q := range b.Questions {
		topics[q.TopicID] = append(topics[q.TopicID], q)
	}
	rank := func(domain string, questions []KeyedQuestion) {
		sort.Slice(questions, func(i, j int) bool {
			a := sha256.Sum256([]byte(domain + "\x00" + seed + "\x00" + questions[i].ID))
			c := sha256.Sum256([]byte(domain + "\x00" + seed + "\x00" + questions[j].ID))
			if cmp := bytes.Compare(a[:], c[:]); cmp != 0 {
				return cmp < 0
			}
			return questions[i].ID < questions[j].ID
		})
	}
	selected := make([]KeyedQuestion, 0, o.QuestionCount)
	for _, questions := range topics {
		rank("assessment-topic-v1", questions)
		selected = append(selected, questions[:o.Quiz.QuestionsPerTopic]...)
	}
	rank("assessment-order-v1", selected)
	return selected, nil
}

func ScoreOffer(b Bank, o Offer, answers []Answer) (Result, error) {
	result, err := Score(b, answers, o.PassPercent)
	if err != nil || o.Validate() != nil || len(b.Questions) != o.QuestionCount {
		return result, ErrValidation
	}
	if o.Quiz != nil {
		result.Passed = result.Score >= o.Quiz.PassCount
	}
	return result, nil
}
