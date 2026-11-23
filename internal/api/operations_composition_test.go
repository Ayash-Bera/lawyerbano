package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
)

func operationCapabilities(t *testing.T, handler http.Handler) map[string]bool {
	t.Helper()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/v1/capabilities", nil))
	var body struct {
		Data map[string]bool `json:"data"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatal("capability response unavailable", w.Code)
	}
	return body.Data
}

func TestOperationsRouterCapabilityUsesRepository(t *testing.T) {
	for _, mode := range []string{"available_without_finance", "identity_absent", "identity_stale", "service_absent", "options_absent", "repository_absent", "repository_typed_nil", "invalid_rules"} {
		t.Run(mode, func(t *testing.T) {
			accounts := &accountsFixture{account: models.Account{Role: "super_admin", EmailVerified: true, ProfileComplete: true}}
			identityOptions := &IdentityOptions{Service: &authFixture{session: identity.Session{ID: "current"}}, Accounts: accounts}
			identityOptions.SetReady(true)
			options := Options{Identity: identityOptions, Operations: &OperationalOptions{Repository: operationalRepoFixture{
				read:    func(context.Context, identity.Session) ([]observability.Observation, error) { return nil, nil },
				release: func(context.Context, identity.Session) error { return nil },
			}}}
			switch mode {
			case "identity_absent":
				options.Identity = nil
			case "identity_stale":
				identityOptions.SetReady(false)
			case "service_absent":
				identityOptions.Service = nil
			case "options_absent":
				options.Operations = nil
			case "repository_absent":
				options.Operations.Repository = nil
			case "repository_typed_nil":
				var empty *operationalRepoFixture
				options.Operations.Repository = empty
			case "invalid_rules":
				options.Operations.Rules = []observability.Rule{{}}
			}
			handler := New(options)
			capabilities := operationCapabilities(t, handler)
			if capabilities["operations"] != (mode == "available_without_finance") || capabilities["purchases"] {
				t.Fatal("capability did not match actual operational dependencies", capabilities["operations"])
			}
			if mode == "available_without_finance" {
				identityOptions.SetReady(false)
				if operationCapabilities(t, handler)["operations"] {
					t.Fatal("capability retained stale identity readiness")
				}
			}
		})
	}
}

func TestOperationsRouterMountAndFinalRelease(t *testing.T) {
	for _, tc := range []struct {
		name, role, query string
		refuse            bool
		status            int
	}{
		{"current", "super_admin", "", false, 200},
		{"role", "admin", "", false, 403},
		{"query", "super_admin", "?filter=all", false, 422},
		{"final_recovery_hold", "super_admin", "", true, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := &accountsFixture{account: models.Account{Role: tc.role, EmailVerified: true, ProfileComplete: true}}
			identityOptions := &IdentityOptions{Service: &authFixture{session: identity.Session{ID: "original"}}, Accounts: accounts}
			identityOptions.SetReady(true)
			reads, releases := 0, 0
			repo := operationalRepoFixture{read: func(ctx context.Context, s identity.Session) ([]observability.Observation, error) {
				reads++
				if s.ID != "original" {
					t.Error("read session changed")
				}
				if _, ok := ctx.Deadline(); !ok {
					t.Error("request budget missing")
				}
				return nil, nil
			}, release: func(_ context.Context, s identity.Session) error {
				releases++
				if reads != 1 || s.ID != "original" {
					t.Error("final guard lost original read/session")
				}
				if tc.refuse {
					return identity.ErrRecoveryUnavailable
				}
				return nil
			}}
			handler := New(Options{Identity: identityOptions, Operations: &OperationalOptions{Repository: repo}})
			request := httptest.NewRequest("GET", "/v1/operations/signals"+tc.query, nil)
			request.AddCookie(&http.Cookie{Name: "lb_session", Value: "local-only"})
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, request)
			if w.Code != tc.status || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
				t.Fatal("operational mount boundary", w.Code)
			}
			if tc.role != "super_admin" || tc.query != "" {
				if reads != 0 || releases != 0 {
					t.Fatal("rejected request reached repository")
				}
			} else if reads != 1 || releases != 1 {
				t.Fatal("mounted request bypassed final release")
			}
			if tc.status != 200 && strings.Contains(w.Body.String(), `"signals"`) {
				t.Fatal("refusal released buffered snapshot")
			}
			if tc.status == 200 && (!strings.Contains(w.Body.String(), `"external_delivery":"not_configured"`) || !strings.Contains(w.Body.String(), `"condition":"unknown"`)) {
				t.Fatal("mounted read invented readiness")
			}
		})
	}
	w := httptest.NewRecorder()
	New(Options{}).ServeHTTP(w, httptest.NewRequest("GET", "/v1/operations/signals", nil))
	if w.Code != 503 {
		t.Fatal("unconfigured central mount did not refuse", w.Code)
	}
}

func TestOperationsRouterCopiesMountedOptions(t *testing.T) {
	accounts := &accountsFixture{account: models.Account{Role: "super_admin", EmailVerified: true, ProfileComplete: true}}
	identityOptions := &IdentityOptions{Service: &authFixture{session: identity.Session{ID: "original"}}, Accounts: accounts}
	identityOptions.SetReady(true)
	reads := 0
	options := &OperationalOptions{Repository: operationalRepoFixture{
		read:    func(context.Context, identity.Session) ([]observability.Observation, error) { reads++; return nil, nil },
		release: func(context.Context, identity.Session) error { return nil },
	}, Rules: []observability.Rule{{Key: observability.Key{Signal: observability.QueueAge, Component: observability.Main}, MaxAge: time.Minute, Threshold: 30}}}
	handler := New(Options{Identity: identityOptions, Operations: options})
	options.Repository = nil
	options.Rules[0].MaxAge = 0
	if !operationCapabilities(t, handler)["operations"] {
		t.Fatal("caller changed mounted capability")
	}
	request := httptest.NewRequest("GET", "/v1/operations/signals", nil)
	request.AddCookie(&http.Cookie{Name: "lb_session", Value: "local-only"})
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, request)
	if w.Code != 200 || reads != 1 {
		t.Fatal("caller changed mounted repository or rules", w.Code)
	}
}
