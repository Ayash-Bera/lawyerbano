package db_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/google/uuid"
)

type quizQAInfo struct {
	Source                    string `json:"source"`
	SourceSHA256              string `json:"source_sha256"`
	ReviewApproval            string `json:"review_approval"`
	OriginalReviewStatus      string `json:"original_review_status"`
	Questions                 int    `json:"questions"`
	Options                   int    `json:"options"`
	PendingPublicationDenials int    `json:"pending_publication_denials"`
}

type quizQAContent struct {
	Pending, Approved assessments.ContentPackage
	Info              quizQAInfo
}

func loadQuizQA(path, expectedSHA string) (quizQAContent, error) {
	var out quizQAContent
	invalid := errors.New("private workbook QA input rejected")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4<<20 {
		return out, invalid
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return out, invalid
	}
	hash := sha256.Sum256(raw)
	if hex.EncodeToString(hash[:]) != expectedSHA {
		return out, invalid
	}
	p, err := assessments.DecodeContent(bytes.NewReader(raw))
	if err != nil || len(p.Drafts) != 24 || len(p.Publications) != 0 {
		return out, invalid
	}
	used, routes, choices := map[string]bool{}, map[string]bool{}, map[string]bool{}
	banks, offers, questionCount, optionCount := 0, 0, 0, 0
	for _, d := range p.Drafts {
		switch {
		case d.Bank != nil:
			banks++
			used[d.Bank.ID], used[d.Bank.SubjectID] = true, true
			for _, q := range d.Bank.Questions {
				if q.ReviewStatus != "Pending" {
					return out, invalid
				}
				questionCount++
				optionCount += len(q.Options)
			}
		case d.Offer != nil:
			o := d.Offer
			if o.Quiz == nil {
				return out, invalid
			}
			offers++
			used[o.ID] = true
			routes[o.Quiz.Audience+"/"+o.Quiz.AdvocateField] = true
			probe := p
			probe.Publications = []assessments.Publication{{Kind: "offer", ID: o.ID, Published: true, ApprovalRef: "SIMULATED TEST FIXTURE denial probe"}}
			if probe.Validate() == nil {
				return out, invalid
			}
		case d.Choice != nil:
			c := d.Choice
			if c.Kind != "single" || c.TotalPaise != 99900 || choices[c.Items[0].OfferID] {
				return out, invalid
			}
			used[c.ID], choices[c.Items[0].OfferID] = true, true
		}
	}
	if banks != 8 || offers != 8 || len(routes) != 8 || len(choices) != 8 {
		return out, invalid
	}
	fresh := func() string {
		for {
			id := uuid.NewString()
			if !used[id] {
				used[id] = true
				return id
			}
		}
	}
	for n, target := range []*assessments.ContentPackage{&out.Pending, &out.Approved} {
		if json.Unmarshal(raw, target) != nil {
			return quizQAContent{}, invalid
		}
		subjectIDs, bankIDs, offerIDs := map[string]string{}, map[string]string{}, map[string]string{}
		for _, d := range target.Drafts {
			switch {
			case d.Bank != nil:
				b := d.Bank
				if subjectIDs[b.SubjectID] == "" {
					subjectIDs[b.SubjectID] = fresh()
				}
				bankIDs[b.ID] = fresh()
				b.ID, b.SubjectID = bankIDs[b.ID], subjectIDs[b.SubjectID]
				if n == 1 {
					for i := range b.Questions {
						b.Questions[i].ReviewStatus = "Approved"
					}
				}
			case d.Offer != nil:
				o := d.Offer
				offerIDs[o.ID] = fresh()
				o.ID, o.BankID, o.SubjectID = offerIDs[o.ID], bankIDs[o.BankID], subjectIDs[o.SubjectID]
			case d.Choice != nil:
				c := d.Choice
				c.ID = fresh()
				for i := range c.Items {
					c.Items[i].OfferID = offerIDs[c.Items[i].OfferID]
				}
			}
		}
		if target.Validate() != nil {
			return quizQAContent{}, invalid
		}
	}
	out.Info = quizQAInfo{Source: "private_workbook_content_qa_copy", SourceSHA256: expectedSHA, ReviewApproval: "SIMULATED TEST FIXTURE", OriginalReviewStatus: "Pending", Questions: questionCount, Options: optionCount}
	return out, nil
}

func TestQuizWorkbookQACopyIsolation(t *testing.T) {
	p := assessments.ContentPackage{Version: 1, Publications: []assessments.Publication{}}
	for _, route := range [][2]string{{"advocate", "civil"}, {"advocate", "criminal"}, {"advocate", "corporate"}, {"advocate", "cyber_crime"}, {"advocate", "income_tax"}, {"student", ""}, {"hr", ""}, {"business", ""}} {
		b, o, c := quizDraftFixture(route[0], route[1], "Pending")
		p.Drafts = append(p.Drafts, assessments.Draft{Bank: &b}, assessments.Draft{Offer: &o}, assessments.Draft{Choice: &c})
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/private.json"
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256(raw)
	expected := hex.EncodeToString(hash[:])
	qa, err := loadQuizQA(path, expected)
	if err != nil {
		t.Fatal(err)
	}
	if qa.Info.OriginalReviewStatus != "Pending" || qa.Info.ReviewApproval != "SIMULATED TEST FIXTURE" {
		t.Fatal("fixture approval provenance missing")
	}
	ids := map[string]bool{}
	for n, copy := range []assessments.ContentPackage{p, qa.Pending, qa.Approved} {
		for i, d := range copy.Drafts {
			var id string
			switch {
			case d.Bank != nil:
				id = d.Bank.ID
				if ids[d.Bank.SubjectID] {
					t.Fatal("source or fixture subject reused")
				}
				ids[d.Bank.SubjectID] = true
				for j, q := range d.Bank.Questions {
					want := p.Drafts[i].Bank.Questions[j]
					if n == 2 {
						want.ReviewStatus = "Approved"
					}
					if !reflect.DeepEqual(q, want) {
						t.Fatal("question, options, key or source review changed")
					}
				}
			case d.Offer != nil:
				id = d.Offer.ID
			case d.Choice != nil:
				id = d.Choice.ID
			}
			if ids[id] {
				t.Fatal("source or fixture identity reused")
			}
			ids[id] = true
		}
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, after) {
		t.Fatal("source package modified")
	}
	if _, err = loadQuizQA(path, "wrong"); err == nil {
		t.Fatal("unverified source hash accepted")
	}
	if err = os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = loadQuizQA(path, expected); err == nil {
		t.Fatal("publicly readable private package accepted")
	}
}

func TestQuizPrivateWorkbookContent(t *testing.T) {
	path, expected := os.Getenv("TEST_ASSESSMENT_PREVIEW_WORKBOOK_FILE"), os.Getenv("TEST_ASSESSMENT_PREVIEW_WORKBOOK_SHA256")
	if path == "" {
		t.Skip("explicit private workbook QA input not requested")
	}
	qa, err := loadQuizQA(path, expected)
	if err != nil || qa.Info.Questions != 215 || qa.Info.Options != 860 {
		t.Fatal("private workbook QA package provenance rejected")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("private source unavailable")
	}
	original, err := assessments.DecodeContent(bytes.NewReader(raw))
	if err != nil {
		t.Fatal("private source invalid")
	}
	for i, d := range original.Drafts {
		if d.Bank == nil {
			continue
		}
		for j, q := range d.Bank.Questions {
			if !reflect.DeepEqual(q, qa.Pending.Drafts[i].Bank.Questions[j]) {
				t.Fatal("pending question projection changed")
			}
			q.ReviewStatus = "Approved"
			if !reflect.DeepEqual(q, qa.Approved.Drafts[i].Bank.Questions[j]) {
				t.Fatal("simulated QA question projection changed")
			}
		}
	}
	f := newAssessmentFixture(t)
	legacyOffer := f.offers[0].ID
	f, choices, info := seedQuizPreview(t, f, &qa)
	if info.PendingPublicationDenials != 8 {
		t.Fatal("private pending publication proof incomplete")
	}
	f = cashfreeFixtureStore(f)
	provider := newCashfreeFixtureProvider()
	service := cashfreeFixtureService(t, f, provider)
	banks, offers := map[string]assessments.Bank{}, map[string]assessments.Offer{}
	for _, d := range qa.Approved.Drafts {
		if d.Bank != nil {
			banks[d.Bank.ID] = *d.Bank
		}
		if d.Offer != nil {
			offers[d.Offer.ID] = *d.Offer
		}
	}
	for n, choice := range choices {
		offer := offers[choice.Items[0].OfferID]
		start := assessments.Start{OfferID: offer.ID, Name: "Private QA learner"}
		if _, err := f.api.Start(f.ctx, f.session, uuid.NewString(), start); !errors.Is(err, assessments.ErrAccess) {
			t.Fatal("legacy entitlement transferred to a QA subject")
		}
		f.choice = choice
		payQuiz(t, f, provider, service)
		a, err := f.api.Start(f.ctx, f.session, uuid.NewString(), start)
		if err != nil || len(a.Questions) != 15 || a.DeadlineAt.Sub(a.StartedAt) != 600*time.Second {
			t.Fatal("private QA start failed")
		}
		byID, topics := map[string]assessments.KeyedQuestion{}, map[string]int{}
		for _, q := range banks[offer.BankID].Questions {
			byID[q.ID] = q
		}
		answers := []assessments.Answer{}
		for i, q := range a.Questions {
			original, ok := byID[q.ID]
			if !ok || !reflect.DeepEqual(q, original.Question) {
				t.Fatal("private QA selected question/options changed")
			}
			topics[original.TopicID]++
			if i < 8 {
				answers = append(answers, assessments.Answer{QuestionID: q.ID, OptionID: original.CorrectOptionID})
			}
		}
		if len(topics) != 5 {
			t.Fatal("private QA topic count")
		}
		for _, count := range topics {
			if count != 3 {
				t.Fatal("private QA topic quota")
			}
		}
		saved, err := f.api.Save(f.ctx, f.session, a.ID, assessments.Save{Revision: a.Revision, Answers: answers})
		if err != nil {
			t.Fatal("private QA save failed")
		}
		refreshed, err := f.api.Attempt(f.ctx, f.session, a.ID)
		if err != nil || !reflect.DeepEqual(refreshed.Questions, a.Questions) || !reflect.DeepEqual(refreshed.Answers, answers) || !refreshed.DeadlineAt.Equal(a.DeadlineAt) {
			t.Fatalf("private QA refresh: case=%d error=%t context_expired=%t questions_equal=%t answers_equal=%t deadline_equal=%t", n+1, err != nil, f.ctx.Err() != nil, reflect.DeepEqual(refreshed.Questions, a.Questions), reflect.DeepEqual(refreshed.Answers, answers), refreshed.DeadlineAt.Equal(a.DeadlineAt))
		}
		submitted, err := f.api.Submit(f.ctx, f.session, a.ID, assessments.Submit{Revision: saved.Revision})
		if err != nil || submitted.Result == nil || *submitted.Result != (assessments.Result{Score: 8, Total: 15, Passed: true}) {
			t.Fatal("private QA selected scoring failed")
		}
		certificate, err := f.api.Issue(f.ctx, f.session, offer.ID, uuid.NewString())
		if err != nil || certificate.CertificateNumber != offer.Quiz.CertificatePrefix+certificate.ID || certificate.Title != offer.Quiz.CertificateTitle {
			t.Fatal("private QA certificate metadata failed")
		}
		public, err := f.api.PublicCertificate(f.ctx, certificate.ID)
		if err != nil || public.Name != "" || public.Result != nil {
			t.Fatal("private QA verification privacy failed")
		}
		t.Logf("private workbook-content QA copy: completed_quizzes=%d", n+1)
	}
	history, err := f.api.Certificates(f.ctx, f.session)
	if err != nil || len(history) != 9 {
		t.Fatal("private QA legacy history lost")
	}
	if _, err := f.api.PurchasedOffer(f.ctx, f.session, legacyOffer); err != nil {
		t.Fatal("private QA legacy purchased version lost")
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, after) {
		t.Fatal("private workbook source changed")
	}
	t.Logf("private workbook-content QA copy: source_sha256=%s banks=8 questions=215 options=860 pending_publication_denials=8 completed_quizzes=8; simulated approval only", expected)
}
