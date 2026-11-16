package api

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFinanceRoutesMountedByRouter(t *testing.T) {
	f := newFinanceHTTPFixture()
	reports := newReportHTTPFixture()
	assets := newAssetHTTPFixture()
	identity := &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}
	r := New(Options{Origins: []string{financeTestOrigin}, Identity: identity, Finance: f.options, FinanceReports: reports.options, FinanceAssets: assets.options})
	for _, path := range []string{"/v1/refunds/" + financeTestID, "/v1/staff/disputes", "/v1/documents/" + financeTestID, "/v1/finance/exports", "/v1/finance/operations/" + financeTestKey} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		r.ServeHTTP(w, req)
		if w.Code == 404 || w.Code == 405 {
			t.Fatalf("route missing %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	identity.SetReady(false)
	r.ServeHTTP(w, httptest.NewRequest("GET", "/v1/capabilities", nil))
	for _, key := range []string{"refunds", "finance_reports", "documents", "payment_exports"} {
		if !strings.Contains(w.Body.String(), `"`+key+`":false`) {
			t.Fatal(w.Body.String())
		}
	}
}

func TestUnconfiguredFinanceRoutesRemainUnavailable(t *testing.T) {
	r := New(Options{})
	for _, path := range []string{"/v1/refunds/" + financeTestID, "/v1/documents/" + financeTestID, "/v1/downloads/" + financeTestID, "/v1/finance/exports"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 503 || !strings.Contains(w.Body.String(), "authentication_unavailable") {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
}
