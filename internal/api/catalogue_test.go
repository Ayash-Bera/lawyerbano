package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
)

type catalogueFixture struct {
	catalog.AdminRepository
	calls  int
	change catalog.Change
}

func (f *catalogueFixture) CatalogueChange(_ context.Context, _ identity.Session, c catalog.Change) (models.OperationStatus, error) {
	f.calls++
	f.change = c
	return models.OperationStatus{OperationID: c.OperationID, Status: "confirmed", ResourceType: "course", ResourceID: c.CourseID, Revision: 2}, nil
}
func TestCatalogueMutationBoundary(t *testing.T) {
	const origin = "http://127.0.0.1:3104"
	now := time.Now()
	auth := &authFixture{session: identity.Session{ID: "session", Account: identity.Account{ID: "account"}, CSRFToken: "csrf", AccessExpiresAt: now.Add(time.Minute), AbsoluteExpiresAt: now.Add(time.Hour), IdleExpiresAt: now.Add(time.Hour)}}
	accounts := &accountsFixture{account: models.Account{ID: "account", Role: "super_admin", ProfileComplete: true, EmailVerified: true}}
	store := &catalogueFixture{}
	router := New(Options{Origins: []string{origin}, Identity: &IdentityOptions{Service: auth, Accounts: accounts, Catalogue: store, FrontendOrigin: origin}})
	request := func(body, csrf string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/v1/staff/courses/"+uuid.NewString()+"/publication", strings.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Idempotency-Key", uuid.NewString())
		r.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	for _, body := range []string{`{"expected_revision":1,"reason":"Test"}`, `{"published":null,"expected_revision":1,"reason":"Test"}`, `{"published":false,"expected_revision":1,"reason":"Test","blocked":false}`} {
		w := request(body, "csrf")
		if w.Code != 422 || store.calls != 0 {
			t.Fatal("invalid publication intent accepted", w.Code, w.Body.String())
		}
	}
	w := request(`{"published":false,"expected_revision":1,"reason":"Test"}`, "csrf")
	if w.Code != 200 || store.calls != 1 || store.change.Published {
		t.Fatal("explicit false rejected", w.Code, w.Body.String())
	}
	accounts.account.Role = "admin"
	w = request(`{"published":true,"expected_revision":1,"reason":"Test"}`, "csrf")
	if w.Code != 403 || store.calls != 1 {
		t.Fatal("admin write allowed", w.Code)
	}
	accounts.account.Role = "super_admin"
	w = request(`{"published":true,"expected_revision":1,"reason":"Test"}`, "wrong")
	if w.Code != 403 || store.calls != 1 {
		t.Fatal("CSRF bypass", w.Code)
	}
}
