package db_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/google/uuid"
)

func seedQuizPreview(t *testing.T, f assessmentFixture, content *quizQAContent) (assessmentFixture, []assessments.Choice, *quizQAInfo) {
	t.Helper()
	if content != nil {
		// Two private draft sets and eight flows exceed the shared 90-second fixture budget.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		t.Cleanup(cancel)
		f.ctx = ctx
	}
	f.paid(t)
	f.pass(t, f.offers[0].ID)
	if _, err := f.api.Issue(f.ctx, f.session, f.offers[0].ID, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	offers, err := f.api.Offers(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, offer := range offers {
		choices, err := f.api.Choices(f.ctx, offer.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range choices {
			if seen[c.ID] {
				continue
			}
			seen[c.ID] = true
			if err := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: c.ID, Published: false, ApprovalRef: "nonproduction catalogue replacement"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, offer := range offers {
		if err := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: offer.ID, Published: false, ApprovalRef: "nonproduction catalogue replacement"}); err != nil {
			t.Fatal(err)
		}
	}
	f.offers = nil
	choices := []assessments.Choice{}
	if content != nil {
		info := content.Info
		for _, d := range content.Pending.Drafts {
			if err := f.api.Draft(f.ctx, f.staff, uuid.NewString(), d); err != nil {
				t.Fatal("private pending QA draft rejected")
			}
			if d.Offer != nil {
				err := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: d.Offer.ID, Published: true, ApprovalRef: "SIMULATED TEST FIXTURE denial probe"})
				if !errors.Is(err, assessments.ErrValidation) {
					t.Fatal("private pending QA offer did not fail publication closed")
				}
				info.PendingPublicationDenials++
			}
		}
		for _, d := range content.Approved.Drafts {
			if err := f.api.Draft(f.ctx, f.staff, uuid.NewString(), d); err != nil {
				t.Fatal("simulated approval QA draft rejected")
			}
			if d.Offer != nil {
				f.offers = append(f.offers, *d.Offer)
			}
			if d.Choice != nil {
				choices = append(choices, *d.Choice)
			}
		}
		for _, o := range f.offers {
			if err := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "offer", ID: o.ID, Published: true, ApprovalRef: "SIMULATED TEST FIXTURE: private workbook-content QA, no editorial approval"}); err != nil {
				t.Fatal("simulated approval QA offer rejected")
			}
		}
		for _, c := range choices {
			if err := f.api.Publish(f.ctx, f.staff, uuid.NewString(), assessments.Publication{Kind: "choice", ID: c.ID, Published: true, ApprovalRef: "SIMULATED TEST FIXTURE: private workbook-content QA, no editorial approval"}); err != nil {
				t.Fatal("simulated approval QA choice rejected")
			}
		}
		f.choice = choices[0]
		return f, choices, &info
	}
	for _, route := range [][2]string{{"advocate", "civil"}, {"advocate", "criminal"}, {"advocate", "corporate"}, {"advocate", "cyber_crime"}, {"advocate", "income_tax"}, {"student", ""}, {"hr", ""}, {"business", ""}} {
		b, o, c := quizDraftFixture(route[0], route[1], "Approved")
		storeQuizDraft(t, f, b, o, c, true)
		f.offers = append(f.offers, o)
		choices = append(choices, c)
	}
	f.choice = choices[0]
	return f, choices, nil
}

func TestQuizPreviewCatalogueReplacement(t *testing.T) {
	f := newAssessmentFixture(t)
	const address = "127.0.0.1:19194"
	handler := assessmentCashfreePreviewMode(t, f, "http://127.0.0.1:3002", address, make(chan struct{}), true)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "http://"+address+"/__test/cashfree/fixture", nil))
	var metadata struct {
		Workbook bool
		Offers   []assessments.Offer
		Choices  []assessments.Choice
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &metadata) != nil || !metadata.Workbook || len(metadata.Offers) != 8 || len(metadata.Choices) != 8 {
		t.Fatal("quiz preview metadata", w.Code)
	}
	for _, o := range metadata.Offers {
		if o.Quiz == nil || o.DurationSeconds != 600 || o.QuestionCount != 15 || o.Quiz.PassCount != 8 {
			t.Fatal("preview policy")
		}
	}
	for _, c := range metadata.Choices {
		if c.Kind != "single" || c.TotalPaise != 99900 {
			t.Fatal("preview price")
		}
	}
	public, err := f.api.Offers(f.ctx)
	if err != nil || len(public) != 8 {
		t.Fatal("replacement catalogue", len(public), err)
	}
	history, err := f.api.Certificates(f.ctx, f.session)
	if err != nil || len(history) != 1 || history[0].Status != "valid" || history[0].Result != nil {
		t.Fatal("legacy history after replacement", err)
	}
	if _, err := f.api.PurchasedOffer(f.ctx, f.session, f.offers[0].ID); err != nil {
		t.Fatal("legacy purchased version", err)
	}

	var cookie *http.Cookie
	request := func(method, path, key string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, "http://"+address+path, strings.NewReader(string(raw)))
		r.Header.Set("Origin", "http://127.0.0.1:3002")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", "local")
		r.Header.Set("Idempotency-Key", key)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, r)
		return out
	}
	w = request("GET", "/__test/session/cashfree-success", "", nil)
	if w.Code != 303 || len(w.Result().Cookies()) != 1 {
		t.Fatal("quiz session", w.Code)
	}
	cookie = w.Result().Cookies()[0]
	offerID := metadata.Offers[0].ID
	start := assessments.Start{OfferID: offerID, Name: "HTTP quiz learner"}
	if w = request("POST", "/v1/assessment-attempts", uuid.NewString(), start); w.Code != 403 {
		t.Fatal("unpaid mounted start", w.Code, w.Body.String())
	}
	orderID := uuid.NewString()
	w = request("POST", "/v1/assessment-orders", orderID, assessments.CreateOrder{ChoiceID: metadata.Choices[0].ID, AcceptTerms: true, CustomerPhone: "9876543210"})
	var created struct {
		Data struct{ Order assessments.Order }
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &created) != nil || created.Data.Order.Choice.TotalPaise != 99900 || created.Data.Order.Checkout == nil || created.Data.Order.Checkout.Provider != "cashfree" {
		t.Fatal("quiz order", w.Code)
	}
	if w = request("POST", "/__test/cashfree/payment/"+orderID+"/success", "", nil); w.Code != 204 {
		t.Fatal("quiz fixture payment", w.Code)
	}
	if w = request("POST", "/v1/assessment-orders/"+orderID+"/reconcile", "", struct{}{}); w.Code != 200 {
		t.Fatal("quiz payment confirmation", w.Code)
	}
	if w = request("POST", "/v1/assessment-offers/"+offerID+"/certificate", uuid.NewString(), struct{}{}); w.Code != 409 {
		t.Fatal("purchase granted automatic pass", w.Code)
	}
	id := uuid.NewString()
	w = request("POST", "/v1/assessment-attempts", id, start)
	var attempt struct {
		Data struct{ Attempt assessments.Attempt }
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &attempt) != nil {
		t.Fatal("mounted quiz start", w.Code)
	}
	a := attempt.Data.Attempt
	if len(a.Questions) != 15 || a.DeadlineAt.Sub(a.StartedAt) != 600*time.Second {
		t.Fatal("mounted quiz selection/deadline")
	}
	for _, private := range []string{"seed", "correct_option_id", "review_status", "topic_id"} {
		if strings.Contains(w.Body.String(), private) {
			t.Fatal("mounted private bank data")
		}
	}
	w = request("POST", "/v1/assessment-attempts", id, start)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &attempt) != nil || !reflect.DeepEqual(a.Questions, attempt.Data.Attempt.Questions) || !a.DeadlineAt.Equal(attempt.Data.Attempt.DeadlineAt) {
		t.Fatal("mounted start replay", w.Code)
	}
	answers := []assessments.Answer{}
	for _, question := range a.Questions[:8] {
		answers = append(answers, assessments.Answer{QuestionID: question.ID, OptionID: "square"})
	}
	w = request("PUT", "/v1/assessment-attempts/"+id+"/answers", "", assessments.Save{Revision: a.Revision, Answers: answers})
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &attempt) != nil {
		t.Fatal("mounted quiz save", w.Code)
	}
	w = request("POST", "/v1/assessment-attempts/"+id+"/submit", "", assessments.Submit{Revision: attempt.Data.Attempt.Revision})
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &attempt) != nil || attempt.Data.Attempt.Result == nil || *attempt.Data.Attempt.Result != (assessments.Result{Score: 8, Total: 15, Passed: true}) {
		t.Fatal("mounted quiz result", w.Code)
	}
	w = request("POST", "/v1/assessment-offers/"+offerID+"/certificate", uuid.NewString(), struct{}{})
	var issued struct {
		Data struct{ Certificate assessments.Certificate }
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &issued) != nil || issued.Data.Certificate.Result == nil || issued.Data.Certificate.CertificateNumber != "TEST-"+issued.Data.Certificate.ID {
		t.Fatal("mounted quiz certificate", w.Code)
	}
	c := issued.Data.Certificate
	w = request("GET", "/v1/assessment-certificates/"+c.ID+"/download", "", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "53.33%") || !strings.Contains(w.Body.String(), c.CertificateNumber) || !strings.Contains(w.Body.String(), c.AssessmentTitle) {
		t.Fatal("mounted certificate download", w.Code)
	}
	cookie = nil
	w = request("GET", "/v1/assessment-certificates/"+c.ID+"/verification", "", nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), `"result"`) || strings.Contains(w.Body.String(), start.Name) {
		t.Fatal("mounted verification privacy", w.Code)
	}
}
