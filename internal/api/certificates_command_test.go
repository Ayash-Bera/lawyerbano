package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
)

func TestCertificateCapabilityFollowsCurrentActivation(t *testing.T) {
	f := newFinanceHTTPFixture()
	account := &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}
	account.SetReady(true)
	payment := &PaymentOptions{Repository: &paymentRepoFixture{}}
	payment.SetReady(true)
	held := false
	option := &CertificateOptions{Repository: &countedCertificateHTTPRepo{}, Ready: func() error {
		if held {
			return certificates.ErrUnavailable
		}
		return nil
	}}
	h := New(Options{Identity: account, Payments: payment, Certificates: option})
	for _, state := range []bool{false, true, false} {
		held = state
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/v1/capabilities", nil))
		var body struct {
			Data map[string]bool `json:"data"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Data["certificates"] == held {
			t.Fatal("capability retained stale activation", held, w.Code)
		}
	}
}

type countedCertificateHTTPRepo struct {
	certificateHTTPRepo
	command certificates.CommandRequest
	actor   identity.Session
	channel string
}

func (f *countedCertificateHTTPRepo) ChangeCommand(_ context.Context, actor identity.Session, request certificates.CommandRequest) (certificates.Receipt, error) {
	f.calls++
	f.command, f.actor = request, actor
	return certificates.Receipt{OperationID: request.Change.Key, State: "confirmed"}, f.err
}

func (f *countedCertificateHTTPRepo) CommandHead(_ context.Context, actor identity.Session, channel string) (certificates.CommandHead, error) {
	f.calls++
	f.actor, f.channel = actor, channel
	return certificates.CommandHead{Channel: channel, Generation: 1, State: "initial"}, f.err
}

func TestCertificateCountedHTTPEnvelope(t *testing.T) {
	body := "{\n  \"expected_revision\":0,\"curriculum_sha256\":\"" + strings.Repeat("a", 64) + "\",\"completion_date\":\"2026-01-01\"}\n"
	for _, tc := range []struct {
		name       string
		generation []string
		body       string
		want       int
	}{
		{"exact body", []string{"1"}, body, 200},
		{"missing generation", nil, body, 422},
		{"duplicate generation", []string{"1", "1"}, body, 422},
		{"noncanonical generation", []string{"01"}, body, 422},
		{"negative generation", []string{"-1"}, body, 422},
		{"generation overflow", []string{"9007199254740992"}, body, 422},
		{"duplicate body field", []string{"1"}, strings.TrimSpace(strings.TrimSpace(body)[:len(strings.TrimSpace(body))-1]) + `,"expected_revision":0}`, 422},
		{"oversized body", []string{"1"}, body + strings.Repeat(" ", 16<<10), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			f.accounts.account.Role = "super_admin"
			f.auth.session.Account.ID = f.accounts.account.ID
			repo := &countedCertificateHTTPRepo{}
			router := chi.NewRouter()
			router.Use(requestID)
			MountCertificates(router, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, &CertificateOptions{Repository: repo})
			r := httptest.NewRequest("POST", "/v1/batches/"+financeTestID+"/certificates/finalizations", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", financeTestOrigin)
			r.Header.Set("Idempotency-Key", financeTestKey)
			r.Header.Set("X-CSRF-Token", "csrf")
			for _, generation := range tc.generation {
				r.Header.Add("X-Command-Generation", generation)
			}
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if w.Code != tc.want || (repo.calls == 1) != (tc.want == 200) {
				t.Fatalf("status=%d calls=%d body=%s", w.Code, repo.calls, w.Body.String())
			}
			if tc.want == 200 && (repo.command.Body != body || repo.command.Generation != 1 || repo.command.Change.Key != financeTestKey || repo.command.Change.BatchID != financeTestID || repo.command.Validate() != nil || repo.actor.Account.ID == "" || repo.change.Key != "") {
				t.Fatal("counted request lost its original binding")
			}
		})
	}
}

func TestCertificateCommandHeadRequiresCurrentStaff(t *testing.T) {
	for _, role := range []string{"super_admin", "admin", "student"} {
		t.Run(role, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			f.accounts.account.Role = role
			f.auth.session.Account.ID = f.accounts.account.ID
			repo := &countedCertificateHTTPRepo{}
			router := chi.NewRouter()
			router.Use(requestID)
			MountCertificates(router, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, &CertificateOptions{Repository: repo})
			r := httptest.NewRequest("GET", "/v1/certificate-command-heads/certificate-finalize", nil)
			r.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			want := http.StatusForbidden
			if role == "super_admin" {
				want = http.StatusOK
			}
			if w.Code != want || (repo.calls == 1) != (want == http.StatusOK) {
				t.Fatalf("status=%d calls=%d", w.Code, repo.calls)
			}
			if want == http.StatusOK && (repo.channel != "certificate-finalize" || repo.actor.Account.ID == "") {
				t.Fatal("head binding missing")
			}
		})
	}
}
