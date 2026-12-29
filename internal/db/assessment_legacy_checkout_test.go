package db_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

func TestAssessmentLegacyCheckoutHTTPReplay(t *testing.T) {
	f := newAssessmentFixture(t)
	attempt, original, err := db.SeedLegacyAssessmentForTest(f.ctx, f.api, f.session, f.offers[0].ID, f.choice.ID)
	if err != nil {
		t.Fatal(err)
	}
	const origin = "http://127.0.0.1:3002"
	const address = "127.0.0.1:19193"
	handler := assessmentPaidPreview(t, f, origin, address, make(chan struct{}))
	login := httptest.NewRecorder()
	handler.ServeHTTP(login, httptest.NewRequest("GET", "http://"+address+"/__test/session/learner", nil))
	if login.Code != 303 || len(login.Result().Cookies()) != 1 {
		t.Fatal("fixture login", login.Code)
	}
	body := `{"choice_id":"` + f.choice.ID + `","attempt_id":"` + attempt + `","accept_terms":true}`
	r := httptest.NewRequest("POST", "http://"+address+"/v1/assessment-orders", strings.NewReader(body))
	r.Header.Set("Origin", origin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", f.session.CSRFToken)
	r.Header.Set("Idempotency-Key", original.ID)
	r.AddCookie(login.Result().Cookies()[0])
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var result struct {
		Data struct {
			Order assessments.Order `json:"order"`
		} `json:"data"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Data.Order.ID != original.ID || result.Data.Order.Checkout == nil {
		t.Fatal("legacy saved request cannot recover original checkout", w.Code, w.Body.String())
	}
}

func TestAssessmentLegacyCheckoutUnsentRecovery(t *testing.T) {
	f := newAssessmentFixture(t)
	id, original, err := db.SeedLegacyAssessmentForTest(f.ctx, f.api, f.session, f.offers[0].ID, f.choice.ID)
	if err != nil {
		t.Fatal(err)
	}
	provider := &assessmentProvider{unsent: true}
	service := assessments.NewService(f.api, provider)
	in := assessments.CreateOrder{ChoiceID: f.choice.ID, AttemptID: id, AcceptTerms: true}
	if got, err := service.Create(f.ctx, f.session, original.ID, in); !errors.Is(err, checkout.ErrPaymentUnavailable) || got.ID != original.ID || provider.calls != 1 {
		t.Fatal("original unsent dispatch", got, err, provider.calls)
	}
	work, err := f.api.Work(f.ctx, original.ID)
	if err != nil || work.Dispatch != "prepared" || work.ProviderOrderID != "" {
		t.Fatal("unsent recovery not prepared", work, err)
	}
	for n := 0; n < 3; n++ {
		got, err := service.Create(f.ctx, f.session, original.ID, in)
		if err != nil || got.ID != original.ID || got.Choice.ID != original.Choice.ID || got.Checkout == nil || provider.calls != 2 {
			t.Fatal("legacy recovery created another provider order", got, err, provider.calls)
		}
	}
	var orders, creations int
	if err := f.owner.QueryRow(f.ctx, `SELECT (SELECT count(*) FROM app.assessment_orders),count(*) FROM app.financial_operations WHERE kind='assessment_order'`).Scan(&orders, &creations); err != nil || orders != 1 || creations != 1 {
		t.Fatal("legacy recovery changed original creation", orders, creations, err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAssessmentLegacyCheckoutReplayBoundaries(t *testing.T) {
	f := newAssessmentFixture(t)
	id, order, err := db.SeedLegacyAssessmentForTest(f.ctx, f.api, f.session, f.offers[0].ID, f.choice.ID)
	if err != nil {
		t.Fatal(err)
	}
	other := f.actor(t, "student")
	in := assessments.CreateOrder{ChoiceID: f.choice.ID, AttemptID: id, AcceptTerms: true}
	provider := &assessmentProvider{}
	service := assessments.NewService(f.api, provider)
	for _, tc := range []struct {
		name    string
		session identity.Session
		key     string
		body    assessments.CreateOrder
		want    error
	}{
		{"new legacy key", f.session, uuid.NewString(), in, assessments.ErrNotFound},
		{"foreign account", other, order.ID, in, assessments.ErrNotFound},
		{"changed choice", f.session, order.ID, assessments.CreateOrder{ChoiceID: uuid.NewString(), AttemptID: id, AcceptTerms: true}, assessments.ErrConflict},
		{"changed attempt", f.session, order.ID, assessments.CreateOrder{ChoiceID: f.choice.ID, AttemptID: uuid.NewString(), AcceptTerms: true}, assessments.ErrConflict},
		{"missing attempt", f.session, order.ID, assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true}, assessments.ErrConflict},
		{"invalid attempt", f.session, order.ID, assessments.CreateOrder{ChoiceID: f.choice.ID, AttemptID: "legacy", AcceptTerms: true}, assessments.ErrValidation},
		{"unaccepted terms", f.session, order.ID, assessments.CreateOrder{ChoiceID: f.choice.ID, AttemptID: id}, assessments.ErrValidation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := service.Create(f.ctx, tc.session, tc.key, tc.body); !errors.Is(err, tc.want) || provider.calls != 0 {
				t.Fatal("legacy replay boundary", err, provider.calls)
			}
		})
	}
	var count int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.financial_operations WHERE kind='assessment_order'").Scan(&count); err != nil || count != 1 {
		t.Fatal("rejected replay reserved another order", count, err)
	}
	for _, corruption := range []string{"missing", "changed"} {
		t.Run(corruption+" receipt", func(t *testing.T) {
			f.journal.mu.Lock()
			receipt := f.journal.records[order.ID+"applied"]
			if corruption == "missing" {
				delete(f.journal.records, order.ID+"applied")
			} else {
				f.journal.records[order.ID+"applied"] = "nonproduction altered order receipt"
			}
			f.journal.mu.Unlock()
			if _, err := service.Create(f.ctx, f.session, order.ID, in); !errors.Is(err, checkout.ErrRecovery) || provider.calls != 0 {
				t.Fatal("unverified original replay", err, provider.calls)
			}
			f.journal.mu.Lock()
			f.journal.records[order.ID+"applied"] = receipt
			f.journal.mu.Unlock()
		})
	}
	if got, err := service.Create(f.ctx, f.session, order.ID, in); err != nil || got.ID != order.ID || provider.calls != 1 {
		t.Fatal("restored original receipt replay", got, err)
	}
}

func TestAssessmentLegacyCheckoutCannotReplayV2(t *testing.T) {
	f := newAssessmentFixture(t)
	key := uuid.NewString()
	in := assessments.CreateOrder{ChoiceID: f.choice.ID, AcceptTerms: true}
	provider := &assessmentProvider{unsent: true}
	service := assessments.NewService(f.api, provider)
	if _, err := service.Create(f.ctx, f.session, key, in); !errors.Is(err, checkout.ErrPaymentUnavailable) {
		t.Fatal(err)
	}
	legacy := in
	legacy.AttemptID = uuid.NewString()
	if _, err := service.Create(f.ctx, f.session, key, legacy); !errors.Is(err, assessments.ErrConflict) || provider.calls != 1 {
		t.Fatal("legacy body changed v2 creation", err, provider.calls)
	}
	for n := 0; n < 2; n++ {
		if got, err := service.Create(f.ctx, f.session, key, in); err != nil || got.ID != key || got.Checkout == nil || provider.calls != 2 {
			t.Fatal("v2 recovery changed", got, err, provider.calls)
		}
	}
}
