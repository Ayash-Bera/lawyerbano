package api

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

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/go-chi/chi/v5"
)

const reportHTTPDate = "2026-11-17"

type reportRepoFixture struct {
	onHistory                                      func()
	current                                        finance.Operation
	report                                         finance.Reconciliation
	dispute                                        finance.Dispute
	settlements                                    finance.SettlementPage
	readErr, mutationErr, historyErr, operationErr error
	calls                                          []string
	id, key, date, cursor                          string
	limit                                          int
	input                                          any
	session                                        identity.Session
}

func (f *reportRepoFixture) CheckHistory(context.Context) error {
	f.calls = append(f.calls, "history")
	if f.onHistory != nil {
		f.onHistory()
	}
	return f.historyErr
}
func (f *reportRepoFixture) FinanceOperation(_ context.Context, s identity.Session, key string) (finance.Operation, error) {
	f.calls = append(f.calls, "operation")
	f.session, f.key = s, key
	return f.current, f.operationErr
}
func (f *reportRepoFixture) Reconciliation(_ context.Context, s identity.Session, date string) (finance.Reconciliation, error) {
	f.calls = append(f.calls, "report")
	f.session, f.date = s, date
	return f.report, f.readErr
}
func (f *reportRepoFixture) Settlements(_ context.Context, s identity.Session, limit int, cursor string) (finance.SettlementPage, error) {
	f.calls = append(f.calls, "settlements")
	f.session, f.limit, f.cursor = s, limit, cursor
	return f.settlements, f.readErr
}
func (f *reportRepoFixture) Disputes(_ context.Context, s identity.Session, limit int, cursor string) (finance.DisputePage, error) {
	f.calls = append(f.calls, "disputes")
	f.session, f.limit, f.cursor = s, limit, cursor
	return finance.DisputePage{Disputes: []finance.Dispute{f.dispute}}, f.readErr
}
func (f *reportRepoFixture) Dispute(_ context.Context, s identity.Session, id string) (finance.Dispute, error) {
	f.calls = append(f.calls, "dispute")
	f.session, f.id = s, id
	return f.dispute, f.readErr
}
func (f *reportRepoFixture) mutate(action, id, key string, s identity.Session, in any) (finance.Operation, error) {
	f.calls = append(f.calls, action)
	f.id, f.key, f.session, f.input = id, key, s, in
	return finance.Operation{OperationID: "stale-private-result"}, f.mutationErr
}
func (f *reportRepoFixture) RequestReconciliation(_ context.Context, s identity.Session, key string, in finance.ReconciliationRequest) (finance.Operation, error) {
	return f.mutate("request", key, key, s, in)
}
func (f *reportRepoFixture) ReviewDispute(_ context.Context, s identity.Session, id, key string, in finance.ReasonRequest) (finance.Operation, error) {
	return f.mutate("review", id, key, s, in)
}
func (f *reportRepoFixture) ChangeDisputeAccess(_ context.Context, s identity.Session, id, key string, in finance.DisputeAccessRequest) (finance.Operation, error) {
	return f.mutate("access", id, key, s, in)
}
func (f *reportRepoFixture) QueueDisputeReconciliation(_ context.Context, s identity.Session, id, key string, in finance.RevisionRequest) (finance.Operation, error) {
	return f.mutate("reconcile", id, key, s, in)
}

type reportHTTPFixture struct {
	repo     *reportRepoFixture
	options  *FinanceReportOptions
	accounts *accountsFixture
	auth     *authFixture
	router   http.Handler
}

func newReportHTTPFixture() *reportHTTPFixture {
	id, key, money := financeTestID, financeTestKey, "9223372036854775807"
	now := time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	f := &reportHTTPFixture{
		repo: &reportRepoFixture{
			current:     finance.Operation{OperationID: key, Status: "confirmed", ResourceKind: "dispute", ResourceID: &id},
			report:      finance.Reconciliation{ID: &id, Revision: 1, Date: reportHTTPDate, Timezone: "Asia/Kolkata", Status: "held", Exceptions: []finance.ReportException{{Code: "provider_window_unverified"}}, LastOperationID: &key, OperationStatus: "confirmed", AllowedActions: finance.ReportActions{Reconcile: true}},
			dispute:     finance.Dispute{ID: id, ProviderDisputeID: "disp_local", ProviderPaymentID: "pay_local", ProviderStatus: "open", ReasonCode: "local", AmountPaise: money, Currency: "USD", CreatedAt: now, ObservedAt: now, Revision: 1, ReviewStatus: "open", Evidence: finance.DisputeEvidence{DocumentIDs: []string{}}, LastOperationID: &key, OperationStatus: "confirmed", AllowedActions: finance.DisputeActions{Review: true, Suspend: true, ReleaseSuspension: true, Reconcile: true}},
			settlements: finance.SettlementPage{Settlements: []finance.Settlement{{ID: id, ProviderSettlementID: "setl_local", Status: "processed", FeesPaise: &money, ObservedAt: now, ReconciliationStatus: "pending"}}},
		},
		accounts: &accountsFixture{account: models.Account{ID: id, Role: "super_admin", ProfileComplete: true, EmailVerified: true}},
		auth:     &authFixture{session: identity.Session{ID: "report-session", CSRFToken: "csrf"}},
	}
	f.options = &FinanceReportOptions{Enabled: true, Repository: f.repo}
	r := chi.NewRouter()
	r.Use(requestID, recoverJSON(nil), cors([]string{financeTestOrigin}))
	f.options.mount(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin})
	f.router = r
	return f
}
func (f *reportHTTPFixture) request(method, path, body string, change ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Origin", financeTestOrigin)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-CSRF-Token", "csrf")
	r.Header.Set("Idempotency-Key", financeTestKey)
	r.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
	for _, fn := range change {
		fn(r)
	}
	w := httptest.NewRecorder()
	f.router.ServeHTTP(w, r)
	return w
}

func TestReportHTTPReadEnvelopesAndExactEvidence(t *testing.T) {
	for _, role := range []string{"super_admin", "admin"} {
		for _, path := range []string{"/v1/staff/finance/reconciliation?date=" + reportHTTPDate, "/v1/staff/finance/settlements?limit=7&cursor=" + financeTestKey, "/v1/staff/disputes?limit=7&cursor=" + financeTestKey, "/v1/staff/disputes/" + financeTestID} {
			t.Run(role+path, func(t *testing.T) {
				f := newReportHTTPFixture()
				f.accounts.account.Role = role
				w := f.request("GET", path, "")
				out := financeResponse(t, w, 200)
				var data map[string]json.RawMessage
				if json.Unmarshal(out["data"], &data) != nil {
					t.Fatal(w.Body.String())
				}
				switch {
				case strings.Contains(path, "reconciliation"):
					if string(data["date"]) != `"`+reportHTTPDate+`"` || data["reconciliation"] != nil || f.repo.date != reportHTTPDate {
						t.Fatal(w.Body.String())
					}
				case strings.Contains(path, "settlements"):
					if !strings.Contains(w.Body.String(), `"fees_paise":"9223372036854775807"`) || !strings.Contains(w.Body.String(), `"currency":null`) || !strings.Contains(w.Body.String(), `"net_paise":null`) || !strings.Contains(w.Body.String(), `"reconciliation_status":"pending"`) {
						t.Fatal(w.Body.String())
					}
				case strings.Contains(path, "?"):
					if data["disputes"] == nil {
						t.Fatal(w.Body.String())
					}
				default:
					if data["dispute"] == nil || f.repo.id != financeTestID {
						t.Fatal(w.Body.String())
					}
				}
				if strings.Contains(path, "limit=") && (f.repo.limit != 7 || f.repo.cursor != financeTestKey) {
					t.Fatal("lost pagination", f.repo.limit, f.repo.cursor)
				}
				if strings.Contains(path, "disputes") && (!strings.Contains(w.Body.String(), `"amount_paise":"9223372036854775807"`) || !strings.Contains(w.Body.String(), `"currency":"USD"`) || !strings.Contains(w.Body.String(), `"review_status":"open"`)) {
					t.Fatal(w.Body.String())
				}
				if role == "admin" && strings.Contains(w.Body.String(), `:true`) {
					t.Fatal("admin received write action", w.Body.String())
				}
				if role == "super_admin" && !strings.Contains(path, "settlements") && !strings.Contains(w.Body.String(), `:true`) {
					t.Fatal("current repository action was lost", w.Body.String())
				}
				if f.repo.session.ID != "report-session" {
					t.Fatal("wrong session")
				}
			})
		}
	}
}

func TestReportHTTPMutationsUseOriginalCurrentReceipt(t *testing.T) {
	for _, tc := range []struct {
		action, path, body, kind, id string
		input                        any
	}{
		{"request", "/v1/staff/finance/reconciliation", `{"date":"2026-11-17"}`, "reconciliation", financeTestKey, finance.ReconciliationRequest{Date: reportHTTPDate}},
		{"review", "/v1/staff/disputes/" + financeTestID + "/review", `{"expected_revision":2,"reason":"Reviewed"}`, "dispute", financeTestID, finance.ReasonRequest{ExpectedRevision: 2, Reason: "Reviewed"}},
		{"access", "/v1/staff/disputes/" + financeTestID + "/access", `{"expected_revision":2,"decision":"release_suspension","reason":"Reviewed"}`, "dispute", financeTestID, finance.DisputeAccessRequest{ExpectedRevision: 2, Decision: "release_suspension", Reason: "Reviewed"}},
		{"reconcile", "/v1/staff/disputes/" + financeTestID + "/reconcile", `{"expected_revision":2}`, "dispute", financeTestID, finance.RevisionRequest{ExpectedRevision: 2}},
	} {
		t.Run(tc.action, func(t *testing.T) {
			f := newReportHTTPFixture()
			f.repo.current.ResourceKind = tc.kind
			f.repo.current.ResourceID = &tc.id
			w := f.request("POST", tc.path, tc.body)
			out := financeResponse(t, w, 200)
			var op finance.Operation
			if json.Unmarshal(out["data"], &op) != nil || op.OperationID != financeTestKey || op.ResourceKind != tc.kind || op.ResourceID == nil || *op.ResourceID != tc.id || strings.Contains(w.Body.String(), "stale-private") || strings.Join(f.repo.calls, ",") != "history,"+tc.action+",operation" || f.repo.id != tc.id || f.repo.key != financeTestKey || !reflect.DeepEqual(f.repo.input, tc.input) {
				t.Fatal(w.Body.String(), f.repo.calls, f.repo.input)
			}
		})
	}
}

func TestReportHTTPWriteGuards(t *testing.T) {
	path := "/v1/staff/disputes/" + financeTestID + "/access"
	valid := `{"expected_revision":2,"decision":"suspend","reason":"Reviewed"}`
	for _, tc := range []struct {
		name, body string
		status     int
		change     func(*reportHTTPFixture, *http.Request)
	}{
		{"admin", valid, 403, func(f *reportHTTPFixture, _ *http.Request) { f.accounts.account.Role = "admin" }},
		{"instructor", valid, 403, func(f *reportHTTPFixture, _ *http.Request) { f.accounts.account.Role = "instructor" }},
		{"student", valid, 403, func(f *reportHTTPFixture, _ *http.Request) { f.accounts.account.Role = "student" }},
		{"incomplete", valid, 403, func(f *reportHTTPFixture, _ *http.Request) { f.accounts.account.ProfileComplete = false }},
		{"unverified", valid, 403, func(f *reportHTTPFixture, _ *http.Request) { f.accounts.account.EmailVerified = false }},
		{"stale", valid, 401, func(f *reportHTTPFixture, _ *http.Request) { f.auth.err = identity.ErrSessionStale }},
		{"current account denied", valid, 403, func(f *reportHTTPFixture, _ *http.Request) { f.accounts.viewErr = identity.ErrForbidden }},
		{"no credential", valid, 401, func(_ *reportHTTPFixture, r *http.Request) { r.Header.Del("Cookie") }},
		{"csrf", valid, 403, func(_ *reportHTTPFixture, r *http.Request) { r.Header.Set("X-CSRF-Token", "wrong") }},
		{"origin", valid, 403, func(_ *reportHTTPFixture, r *http.Request) { r.Header.Del("Origin") }},
		{"key", valid, 422, func(_ *reportHTTPFixture, r *http.Request) {
			r.Header.Set("Idempotency-Key", "urn:uuid:"+financeTestKey)
		}},
		{"disabled", valid, 503, func(f *reportHTTPFixture, _ *http.Request) { f.options.Enabled = false }},
		{"history", valid, 503, func(f *reportHTTPFixture, _ *http.Request) { f.repo.historyErr = checkout.ErrRecovery }},
		{"unknown", `{"expected_revision":2,"decision":"suspend","reason":"Reviewed","role":"super_admin"}`, 422, nil},
		{"zero revision", `{"expected_revision":0,"decision":"suspend","reason":"Reviewed"}`, 422, nil},
		{"revision overflow", `{"expected_revision":9223372036854775808,"decision":"suspend","reason":"Reviewed"}`, 422, nil},
		{"float revision", `{"expected_revision":2.0,"decision":"suspend","reason":"Reviewed"}`, 422, nil},
		{"decision", `{"expected_revision":2,"decision":"release","reason":"Reviewed"}`, 422, nil},
		{"reason NUL", `{"expected_revision":2,"decision":"suspend","reason":"bad\u0000value"}`, 422, nil},
		{"blank reason", `{"expected_revision":2,"decision":"suspend","reason":" "}`, 422, nil},
		{"reason limit", `{"expected_revision":2,"decision":"suspend","reason":"` + strings.Repeat("ক", 2001) + `"}`, 422, nil},
		{"null", `null`, 422, nil},
		{"trailing", valid + ` {}`, 422, nil},
		{"large", `{"expected_revision":2,"padding":"` + strings.Repeat("x", 17000) + `"}`, 413, nil},
		{"media", valid, 415, func(_ *reportHTTPFixture, r *http.Request) { r.Header.Set("Content-Type", "text/plain") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReportHTTPFixture()
			w := f.request("POST", path, tc.body, func(r *http.Request) {
				if tc.change != nil {
					tc.change(f, r)
				}
			})
			financeResponse(t, w, tc.status)
			for _, call := range f.repo.calls {
				if call != "history" {
					t.Fatal("rejected request reached repository action", f.repo.calls)
				}
			}
		})
	}
}

func TestReportHTTPReadAndInputBoundaries(t *testing.T) {
	for _, path := range []string{"/v1/staff/finance/reconciliation", "/v1/staff/finance/reconciliation?date=2026-02-30", "/v1/staff/finance/reconciliation?date=2026-1-01", "/v1/staff/disputes/not-a-uuid", "/v1/staff/disputes?limit=101", "/v1/staff/finance/settlements?cursor=bad"} {
		f := newReportHTTPFixture()
		financeResponse(t, f.request("GET", path, ""), 422)
		if len(f.repo.calls) != 0 {
			t.Fatal(f.repo.calls)
		}
	}
	for _, tc := range []struct{ path, body string }{
		{"/v1/staff/finance/reconciliation", `{"date":"2026-02-30"}`},
		{"/v1/staff/finance/reconciliation", `{"date":"2026-11-17","unknown":1}`},
		{"/v1/staff/disputes/bad/review", `{"expected_revision":2,"reason":"Reviewed"}`},
		{"/v1/staff/disputes/" + financeTestID + "/review", `{"expected_revision":2}`},
		{"/v1/staff/disputes/" + financeTestID + "/reconcile", `{}`},
	} {
		f := newReportHTTPFixture()
		financeResponse(t, f.request("POST", tc.path, tc.body), 422)
		if strings.Join(f.repo.calls, ",") != "history" {
			t.Fatal(f.repo.calls)
		}
	}
	for _, role := range []string{"student", "instructor"} {
		f := newReportHTTPFixture()
		f.accounts.account.Role = role
		financeResponse(t, f.request("GET", "/v1/staff/disputes", ""), 403)
		if len(f.repo.calls) != 0 {
			t.Fatal(f.repo.calls)
		}
	}
}

func TestReportHTTPHeldReadsClampActionsWithoutHidingHistory(t *testing.T) {
	for _, mode := range []string{"disabled", "history", "pending"} {
		for _, path := range []string{"/v1/staff/finance/reconciliation?date=" + reportHTTPDate, "/v1/staff/disputes", "/v1/staff/disputes/" + financeTestID} {
			f := newReportHTTPFixture()
			if mode == "disabled" {
				f.options.Enabled = false
			} else if mode == "history" {
				f.repo.historyErr = checkout.ErrRecovery
			} else {
				f.repo.report.OperationStatus = "pending"
				f.repo.dispute.OperationStatus = "pending"
			}
			w := f.request("GET", path, "")
			financeResponse(t, w, 200)
			if strings.Contains(w.Body.String(), `:true`) {
				t.Fatal("held action exposed", w.Body.String())
			}
		}
	}
}

func TestReportHTTPReceiptRecoveryAndDenials(t *testing.T) {
	path, body := "/v1/staff/disputes/"+financeTestID+"/review", `{"expected_revision":2,"reason":"Reviewed"}`
	for _, tc := range []struct {
		name                 string
		mutationErr, readErr error
		state                string
		status               int
		reread               bool
	}{
		{"confirmed", nil, nil, "confirmed", 200, true}, {"pending", nil, nil, "pending", 202, true},
		{"lost pending", checkout.ErrPending, nil, "pending", 202, true}, {"recovery confirmed", checkout.ErrRecovery, nil, "confirmed", 202, true},
		{"rejected", nil, nil, "rejected", 200, true}, {"pending rejected", checkout.ErrPending, nil, "rejected", 200, true},
		{"mutation forbidden", identity.ErrForbidden, nil, "confirmed", 403, false}, {"mutation stale joined", errors.Join(checkout.ErrPending, identity.ErrSessionStale), nil, "confirmed", 401, false},
		{"mutation foreign", checkout.ErrNotFound, nil, "confirmed", 404, false}, {"mutation unknown", errors.New("private DB error"), nil, "confirmed", 503, false},
		{"read stale", nil, identity.ErrSessionStale, "confirmed", 401, true}, {"read forbidden", nil, identity.ErrForbidden, "confirmed", 403, true},
		{"read foreign", nil, checkout.ErrNotFound, "confirmed", 404, true}, {"read recovery", nil, checkout.ErrRecovery, "confirmed", 503, true}, {"read unknown", nil, errors.New("private DB error"), "confirmed", 503, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReportHTTPFixture()
			f.repo.current.Status = tc.state
			f.repo.mutationErr = tc.mutationErr
			f.repo.operationErr = tc.readErr
			if tc.state == "rejected" {
				code := "operation_conflict"
				f.repo.current.ErrorCode = &code
			}
			w := f.request("POST", path, body)
			out := financeResponse(t, w, tc.status)
			want := "history,review"
			if tc.reread {
				want += ",operation"
			}
			if strings.Join(f.repo.calls, ",") != want {
				t.Fatal("unexpected retry/read", f.repo.calls)
			}
			if strings.Contains(w.Body.String(), "stale-private") || strings.Contains(w.Body.String(), "private DB") || (tc.status >= 400 && out["data"] != nil) {
				t.Fatal(w.Body.String())
			}
		})
	}
	for name, change := range map[string]func(*finance.Operation){
		"wrong key":                func(v *finance.Operation) { v.OperationID = financeTestID },
		"wrong kind":               func(v *finance.Operation) { v.ResourceKind = "refund" },
		"wrong target":             func(v *finance.Operation) { id := financeTestKey; v.ResourceID = &id },
		"confirmed missing target": func(v *finance.Operation) { v.ResourceID = nil },
		"unsafe error":             func(v *finance.Operation) { v.Status = "rejected"; code := "private error\n"; v.ErrorCode = &code },
	} {
		t.Run(name, func(t *testing.T) {
			f := newReportHTTPFixture()
			change(&f.repo.current)
			out := financeResponse(t, f.request("POST", path, body), 503)
			if out["data"] != nil {
				t.Fatal("bad receipt exposed")
			}
		})
	}
	f := newReportHTTPFixture()
	f.repo.current.Status = "pending"
	f.repo.current.ResourceID = nil
	financeResponse(t, f.request("POST", path, body), 202)
}

func TestReportHTTPReadsRecheckAuthorityAfterHistoryWait(t *testing.T) {
	for _, path := range []string{"/v1/staff/finance/reconciliation?date=" + reportHTTPDate, "/v1/staff/disputes", "/v1/staff/disputes/" + financeTestID} {
		f := newReportHTTPFixture()
		f.repo.onHistory = func() { f.repo.readErr = identity.ErrForbidden }
		out := financeResponse(t, f.request("GET", path, ""), 403)
		if out["data"] != nil {
			t.Fatal("authority loss during history wait exposed earlier data")
		}
	}
}

func TestReportHTTPReadFailuresAndAbsentDependencies(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{{identity.ErrSessionStale, 401}, {identity.ErrForbidden, 403}, {checkout.ErrNotFound, 404}, {checkout.ErrRecovery, 503}, {errors.New("private DB error"), 503}} {
		f := newReportHTTPFixture()
		f.repo.readErr = tc.err
		out := financeResponse(t, f.request("GET", "/v1/staff/disputes/"+financeTestID, ""), tc.status)
		if out["data"] != nil {
			t.Fatal("failed read exposed body")
		}
	}
	for _, options := range []*FinanceReportOptions{nil, {}, {Repository: &reportRepoFixture{}}} {
		r := chi.NewRouter()
		options.mount(r, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/v1/staff/disputes", nil))
		if w.Code != 404 {
			t.Fatal("unconfigured route mounted", w.Code)
		}
	}
}
