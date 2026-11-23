package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/go-chi/chi/v5"
)

type operationalRepoFixture struct {
	read    func(context.Context, identity.Session) ([]observability.Observation, error)
	release func(context.Context, identity.Session) error
}

func (f operationalRepoFixture) OperationalObservations(ctx context.Context, s identity.Session) ([]observability.Observation, error) {
	return f.read(ctx, s)
}

func (f operationalRepoFixture) AuthorizeOperationalRelease(ctx context.Context, s identity.Session) error {
	return f.release(ctx, s)
}

func TestOperationalReadBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, role               string
		history, source, revoked bool
		want                     int
	}{
		{"allowed", "super_admin", false, false, false, 200},
		{"student", "student", false, false, false, 403},
		{"admin", "admin", false, false, false, 403},
		{"recovery", "super_admin", true, false, false, 503},
		{"source failure", "super_admin", false, true, false, 503},
		{"revoked during read", "super_admin", false, false, true, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := &accountsFixture{account: models.Account{Role: tc.role, EmailVerified: true, ProfileComplete: true}}
			if tc.history {
				accounts.historyErr = identity.ErrRecoveryUnavailable
			}
			calls, releases := 0, 0
			repo := operationalRepoFixture{read: func(ctx context.Context, s identity.Session) ([]observability.Observation, error) {
				calls++
				if _, ok := ctx.Deadline(); !ok {
					t.Error("unbounded request")
				}
				if s.ID != "current" {
					t.Error("session not server bound")
				}
				if tc.source {
					return nil, errors.New("contact@example.invalid provider-token")
				}
				if tc.revoked {
					accounts.account.Role = "student"
				}
				return nil, nil
			}, release: func(ctx context.Context, s identity.Session) error {
				releases++
				if calls != 1 || s.ID != "current" {
					t.Error("release lost original read/session")
				}
				if _, ok := ctx.Deadline(); !ok {
					t.Error("unbounded release")
				}
				if accounts.account.Role != "super_admin" {
					return identity.ErrForbidden
				}
				return nil
			}}
			r := chi.NewRouter()
			r.Use(requestID)
			MountOperations(r, &IdentityOptions{Service: &authFixture{session: identity.Session{ID: "current"}}, Accounts: accounts}, &OperationalOptions{Repository: repo})
			request := httptest.NewRequest("GET", "/v1/operations/signals", nil)
			request.AddCookie(&http.Cookie{Name: "lb_session", Value: "local-test"})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, request)
			if w.Code != tc.want {
				t.Fatal(w.Code, w.Body.String())
			}
			if (tc.history || tc.role != "super_admin") && calls != 0 {
				t.Fatal("denied read reached repository")
			}
			if (tc.want == 200 || tc.revoked) && releases != 1 {
				t.Fatal("final release guard bypassed")
			}
			if (tc.history || tc.source || tc.role != "super_admin") && releases != 0 {
				t.Fatal("failed read reached release")
			}
			if strings.Contains(w.Body.String(), "provider-token") || strings.Contains(w.Body.String(), "contact@") {
				t.Fatal("private error leaked")
			}
			if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
				t.Fatal("private response cached")
			}
			if tc.want == 200 && (!strings.Contains(w.Body.String(), `"evidence":"missing"`) || !strings.Contains(w.Body.String(), `"external_delivery":"not_configured"`)) {
				t.Fatal("missing evidence falsely healthy")
			}
		})
	}
}

func TestOperationalUnavailableMount(t *testing.T) {
	r := chi.NewRouter()
	MountOperations(r, nil, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/v1/operations/signals", nil))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
}
