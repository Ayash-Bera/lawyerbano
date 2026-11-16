package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/go-chi/chi/v5"
)

const financeTestKey = "00000000-0000-4000-8000-000000000001"
const financeTestID = "00000000-0000-4000-8000-000000000002"
const financeTestOrigin = "http://127.0.0.1:3104"

type financeRepoFixture struct {
	current                          finance.Operation
	mutationErr, readErr, historyErr error
	onHistory                        func()
	calls                            []string
	key, id, after, approval         string
	limit                            int
	input                            any
	session                          identity.Session
	refund                           finance.Refund
}

func (f *financeRepoFixture) CheckHistory(context.Context) error {
	if f.onHistory != nil {
		f.onHistory()
	}
	return f.historyErr
}
func (f *financeRepoFixture) FinanceOperation(_ context.Context, s identity.Session, key string) (finance.Operation, error) {
	f.calls = append(f.calls, "operation")
	f.key, f.session = key, s
	return f.current, f.readErr
}
func (f *financeRepoFixture) mutate(action, id, key string, s identity.Session, input any) (finance.Operation, error) {
	f.calls = append(f.calls, action)
	f.id, f.key, f.session, f.input = id, key, s, input
	return finance.Operation{OperationID: "stale-result"}, f.mutationErr
}
func (f *financeRepoFixture) RequestRefund(_ context.Context, s identity.Session, id, key string, in finance.RequestRefund) (finance.Operation, error) {
	return f.mutate("request", id, key, s, in)
}
func (f *financeRepoFixture) DecideRefund(_ context.Context, s identity.Session, id, key string, in finance.DecideRefund) (finance.Operation, error) {
	return f.mutate("decision", id, key, s, in)
}
func (f *financeRepoFixture) CancelRefund(_ context.Context, s identity.Session, id, key string, in finance.ReasonRequest) (finance.Operation, error) {
	return f.mutate("cancel", id, key, s, in)
}
func (f *financeRepoFixture) QueueRefundReconciliation(_ context.Context, s identity.Session, id, key string, in finance.RevisionRequest) (finance.Operation, error) {
	return f.mutate("reconcile", id, key, s, in)
}
func (f *financeRepoFixture) OrderRefunds(_ context.Context, s identity.Session, id string, limit int, after string) (finance.RefundPage, error) {
	f.calls = append(f.calls, "order")
	f.id, f.limit, f.after, f.session = id, limit, after, s
	return finance.RefundPage{OrderID: id, Refunds: []finance.Refund{f.refund}, ReviewReasons: []string{}, AllowedActions: finance.RequestActions{Request: true}}, f.readErr
}
func (f *financeRepoFixture) Refund(_ context.Context, s identity.Session, id string) (finance.Refund, error) {
	f.calls = append(f.calls, "refund")
	f.id, f.session = id, s
	return f.refund, f.readErr
}
func (f *financeRepoFixture) StaffRefunds(_ context.Context, s identity.Session, limit int, after, approval string) (finance.StaffRefundPage, error) {
	f.calls = append(f.calls, "staff")
	f.limit, f.after, f.approval, f.session = limit, after, approval, s
	return finance.StaffRefundPage{Refunds: []finance.Refund{f.refund}}, f.readErr
}

type financeExecutorFixture struct{ repo *financeRepoFixture }

func (f financeExecutorFixture) Execute(_ context.Context, s identity.Session, id, key string, in finance.RevisionRequest) (finance.Operation, error) {
	return f.repo.mutate("execute", id, key, s, in)
}

type financeHTTPFixture struct {
	repo     *financeRepoFixture
	options  *FinanceOptions
	accounts *accountsFixture
	auth     *authFixture
	router   http.Handler
}

func newFinanceHTTPFixture() *financeHTTPFixture {
	id := financeTestID
	f := &financeHTTPFixture{
		repo:     &financeRepoFixture{current: finance.Operation{OperationID: financeTestKey, Status: "confirmed", ResourceKind: "refund", ResourceID: &id}, refund: finance.Refund{ID: id, OrderID: id, OperationStatus: "confirmed", AllowedActions: finance.RefundActions{Approve: true, Reject: true, Cancel: true, Execute: true, Reconcile: true}}},
		accounts: &accountsFixture{account: models.Account{ID: id, Role: "super_admin", ProfileComplete: true, EmailVerified: true}},
		auth:     &authFixture{session: identity.Session{ID: "current-session", CSRFToken: "csrf"}},
	}
	f.options = &FinanceOptions{Enabled: true, Repository: f.repo, Service: financeExecutorFixture{f.repo}}
	r := chi.NewRouter()
	r.Use(requestID, recoverJSON(nil), cors([]string{financeTestOrigin}))
	f.options.mount(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin})
	f.router = r
	return f
}
func (f *financeHTTPFixture) request(method, path, body string, change ...func(*http.Request)) *httptest.ResponseRecorder {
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
func financeResponse(t *testing.T, w *httptest.ResponseRecorder, status int) map[string]json.RawMessage {
	t.Helper()
	var out map[string]json.RawMessage
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out["request_id"]) == 0 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("HTTP contract: %d %s", w.Code, w.Body.String())
	}
	return out
}

func TestFinanceMutationsUseCurrentCanonicalReceipt(t *testing.T) {
	for _, tc := range []struct {
		action, path, body, role string
		status                   int
	}{
		{"request", "/v1/orders/" + financeTestID + "/refunds", `{"reason":"Purchased policy request"}`, "student", 201},
		{"decision", "/v1/staff/refunds/" + financeTestID + "/decision", `{"expected_revision":2,"decision":"approve","reason":"Policy reviewed","amount_paise":100,"access_treatment":"retain"}`, "super_admin", 200},
		{"cancel", "/v1/staff/refunds/" + financeTestID + "/cancel", `{"expected_revision":2,"reason":"No dispatch"}`, "super_admin", 200},
		{"execute", "/v1/staff/refunds/" + financeTestID + "/execute", `{"expected_revision":2}`, "super_admin", 200},
		{"reconcile", "/v1/staff/refunds/" + financeTestID + "/reconcile", `{"expected_revision":2}`, "super_admin", 202},
	} {
		t.Run(tc.action, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			f.accounts.account.Role = tc.role
			if tc.action == "request" {
				id := financeTestKey
				f.repo.current.ResourceID = &id
			}
			w := f.request("POST", tc.path, tc.body)
			out := financeResponse(t, w, tc.status)
			var op finance.Operation
			if json.Unmarshal(out["data"], &op) != nil || op.OperationID != financeTestKey || op.Status != "confirmed" || strings.Contains(w.Body.String(), "stale-result") || strings.Join(f.repo.calls, ",") != tc.action+",operation" || f.repo.id != financeTestID || f.repo.key != financeTestKey || f.repo.session.ID != "current-session" {
				t.Fatalf("stale/misrouted receipt: %s calls=%v", w.Body.String(), f.repo.calls)
			}
		})
	}
}

func TestFinanceFinalReadDenialNeverLeaksMutationReceipt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
	}{
		{"signed out", identity.ErrUnauthenticated, 401}, {"rotated", identity.ErrSessionStale, 401}, {"forbidden", identity.ErrForbidden, 403}, {"not owned", checkout.ErrNotFound, 404}, {"recovery", checkout.ErrRecovery, 503}, {"unreachable", errors.New("private database detail"), 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			f.repo.readErr = tc.err
			w := f.request("POST", "/v1/staff/refunds/"+financeTestID+"/execute", `{"expected_revision":2}`)
			out := financeResponse(t, w, tc.status)
			if out["data"] != nil || strings.Contains(w.Body.String(), "stale-result") || strings.Contains(w.Body.String(), "private database") || strings.Join(f.repo.calls, ",") != "execute,operation" {
				t.Fatal(w.Body.String(), f.repo.calls)
			}
		})
	}
}

func TestFinanceUncertainExecutionUses202WithoutRepeatingDispatch(t *testing.T) {
	for _, state := range []string{"pending", "confirmed"} {
		f := newFinanceHTTPFixture()
		f.repo.current.Status = state
		f.repo.mutationErr = errors.Join(checkout.ErrPending, errors.New("provider response lost"))
		w := f.request("POST", "/v1/staff/refunds/"+financeTestID+"/execute", `{"expected_revision":2}`)
		out := financeResponse(t, w, 202)
		var op finance.Operation
		_ = json.Unmarshal(out["data"], &op)
		if op.Status != state || strings.Join(f.repo.calls, ",") != "execute,operation" {
			t.Fatal(w.Body.String(), f.repo.calls)
		}
	}
}

func TestFinanceAuthorityAndRequestValidationStopWrites(t *testing.T) {
	path := "/v1/staff/refunds/" + financeTestID + "/execute"
	for _, tc := range []struct {
		name, role, body string
		status           int
		change           func(*financeHTTPFixture, *http.Request)
	}{
		{"admin", "admin", `{"expected_revision":2}`, 403, nil},
		{"student", "student", `{"expected_revision":2}`, 403, nil},
		{"instructor", "instructor", `{"expected_revision":2}`, 403, nil},
		{"incomplete", "super_admin", `{"expected_revision":2}`, 403, func(f *financeHTTPFixture, _ *http.Request) { f.accounts.account.ProfileComplete = false }},
		{"unverified", "super_admin", `{"expected_revision":2}`, 403, func(f *financeHTTPFixture, _ *http.Request) { f.accounts.account.EmailVerified = false }},
		{"csrf", "super_admin", `{"expected_revision":2}`, 403, func(_ *financeHTTPFixture, r *http.Request) { r.Header.Set("X-CSRF-Token", "wrong") }},
		{"origin", "super_admin", `{"expected_revision":2}`, 403, func(_ *financeHTTPFixture, r *http.Request) { r.Header.Set("Origin", "https://foreign.test") }},
		{"key", "super_admin", `{"expected_revision":2}`, 422, func(_ *financeHTTPFixture, r *http.Request) {
			r.Header.Set("Idempotency-Key", "urn:uuid:"+financeTestKey)
		}},
		{"unknown", "super_admin", `{"expected_revision":2,"amount_paise":100}`, 422, nil},
		{"trailing", "super_admin", `{"expected_revision":2} {}`, 422, nil},
		{"missing revision", "super_admin", `{}`, 422, nil},
		{"null", "super_admin", `null`, 422, nil},
		{"oversize", "super_admin", `{"expected_revision":2,"padding":"` + strings.Repeat("x", 17000) + `"}`, 413, nil},
		{"type", "super_admin", `{"expected_revision":2}`, 415, func(_ *financeHTTPFixture, r *http.Request) { r.Header.Set("Content-Type", "text/plain") }},
		{"disabled", "super_admin", `{"expected_revision":2}`, 503, func(f *financeHTTPFixture, _ *http.Request) { f.options.Enabled = false }},
		{"expired", "super_admin", `{"expected_revision":2}`, 401, func(f *financeHTTPFixture, _ *http.Request) { f.auth.err = identity.ErrUnauthenticated }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			f.accounts.account.Role = tc.role
			w := f.request("POST", path, tc.body, func(r *http.Request) {
				if tc.change != nil {
					tc.change(f, r)
				}
			})
			financeResponse(t, w, tc.status)
			if len(f.repo.calls) != 0 {
				t.Fatal("rejected input reached finance", f.repo.calls)
			}
		})
	}
}

func TestFinanceHistoryAndOperationRecoveryRemainAvailableWhenDisabled(t *testing.T) {
	for _, path := range []string{"/v1/refunds/" + financeTestID, "/v1/orders/" + financeTestID + "/refunds", "/v1/staff/refunds", "/v1/finance/operations/" + financeTestKey} {
		f := newFinanceHTTPFixture()
		f.options.Enabled = false
		w := f.request("GET", path, "")
		financeResponse(t, w, 200)
		if strings.Contains(w.Body.String(), `:true`) {
			t.Fatal("disabled action exposed", w.Body.String())
		}
	}
	f := newFinanceHTTPFixture()
	f.accounts.account.Role = "instructor"
	financeResponse(t, f.request("GET", "/v1/orders/"+financeTestID+"/refunds", ""), 200)
	f.repo.calls = nil
	financeResponse(t, f.request("GET", "/v1/staff/refunds", ""), 403)
	if len(f.repo.calls) != 0 {
		t.Fatal("instructor reached platform list")
	}
	f.accounts.account.Role = "admin"
	w := f.request("GET", "/v1/staff/refunds?limit=7&cursor="+financeTestKey+"&approval_status=approved", "")
	financeResponse(t, w, 200)
	if f.repo.limit != 7 || f.repo.after != financeTestKey || f.repo.approval != "approved" || strings.Contains(w.Body.String(), `:true`) {
		t.Fatal("staff filters/actions", w.Body.String())
	}
}

func TestFinanceMalformedReceiptsFailClosed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*finance.Operation)
	}{
		{"other key", func(v *finance.Operation) { v.OperationID = financeTestID }},
		{"state", func(v *finance.Operation) { v.Status = "saved" }},
		{"kind", func(v *finance.Operation) { v.ResourceKind = "payment" }},
		{"resource", func(v *finance.Operation) { s := "foreign"; v.ResourceID = &s }},
		{"rejection reason", func(v *finance.Operation) { v.Status = "rejected" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			tc.change(&f.repo.current)
			w := f.request("GET", "/v1/finance/operations/"+financeTestKey, "")
			out := financeResponse(t, w, 503)
			if out["data"] != nil {
				t.Fatal(w.Body.String())
			}
		})
	}
}

func TestFinanceBusinessErrorsDoNotBecomeSuccessfulReceipts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"invalid", finance.ErrValidation, 422, "validation"},
		{"conflict", checkout.ErrConflict, 409, "operation_conflict"},
		{"state", finance.ErrRefundState, 409, "refund_state_conflict"},
		{"balance", finance.ErrRefundBalance, 409, "insufficient_refund_balance"},
		{"evidence", finance.ErrRefundEvidence, 503, "refund_evidence_unavailable"},
		{"unavailable", checkout.ErrUnavailable, 503, "finance_unavailable"},
		{"unknown", errors.New("private failure"), 503, "finance_unavailable"},
		{"pending denied", errors.Join(checkout.ErrPending, identity.ErrForbidden), 403, "forbidden"},
		{"pending stale", errors.Join(checkout.ErrPending, identity.ErrSessionStale), 401, "session_stale"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			f.repo.mutationErr = tc.err
			w := f.request("POST", "/v1/staff/refunds/"+financeTestID+"/decision", `{"expected_revision":2,"decision":"reject","reason":"Policy reviewed"}`)
			out := financeResponse(t, w, tc.status)
			var problem struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(out["error"], &problem)
			if problem.Code != tc.code || out["data"] != nil || strings.Contains(w.Body.String(), "private failure") || strings.Join(f.repo.calls, ",") != "decision" {
				t.Fatal(w.Body.String(), f.repo.calls)
			}
		})
	}
}

func TestFinancePendingReceiptsKeepTheirCanonicalState(t *testing.T) {
	for _, cause := range []error{nil, checkout.ErrPending, checkout.ErrRecovery, errors.Join(checkout.ErrPending, checkout.ErrConflict)} {
		f := newFinanceHTTPFixture()
		f.repo.mutationErr = cause
		f.repo.current.Status = "pending"
		w := f.request("POST", "/v1/staff/refunds/"+financeTestID+"/execute", `{"expected_revision":2}`)
		out := financeResponse(t, w, 202)
		var op finance.Operation
		_ = json.Unmarshal(out["data"], &op)
		if op.Status != "pending" || strings.Join(f.repo.calls, ",") != "execute,operation" {
			t.Fatal(w.Body.String(), f.repo.calls)
		}
	}
	for _, state := range []string{"confirmed", "pending", "rejected"} {
		f := newFinanceHTTPFixture()
		f.options.Enabled = false
		f.repo.current.Status = state
		f.repo.current.ResourceID = nil
		if state == "rejected" {
			code := "refund_state_conflict"
			f.repo.current.ErrorCode = &code
		}
		w := f.request("GET", "/v1/finance/operations/"+financeTestKey, "")
		out := financeResponse(t, w, 200)
		var op finance.Operation
		_ = json.Unmarshal(out["data"], &op)
		if op.Status != state || op.ResourceID != nil || strings.Join(f.repo.calls, ",") != "operation" {
			t.Fatal(w.Body.String(), f.repo.calls)
		}
	}
}

func TestFinanceMutationRejectsMismatchedFinalAssociation(t *testing.T) {
	for _, change := range []func(*finance.Operation){
		func(v *finance.Operation) { other := financeTestKey; v.ResourceID = &other },
		func(v *finance.Operation) { v.ResourceKind = "document" },
		func(v *finance.Operation) { v.OperationID = financeTestID },
	} {
		f := newFinanceHTTPFixture()
		change(&f.repo.current)
		w := f.request("POST", "/v1/staff/refunds/"+financeTestID+"/execute", `{"expected_revision":2}`)
		out := financeResponse(t, w, 503)
		if out["data"] != nil || strings.Join(f.repo.calls, ",") != "execute,operation" {
			t.Fatal(w.Body.String(), f.repo.calls)
		}
	}
}

func TestFinanceRecoveryHoldAndMissingExecutorKeepHistoryReadable(t *testing.T) {
	for _, path := range []string{"/v1/refunds/" + financeTestID, "/v1/orders/" + financeTestID + "/refunds", "/v1/staff/refunds"} {
		f := newFinanceHTTPFixture()
		f.repo.historyErr = checkout.ErrRecovery
		w := f.request("GET", path, "")
		financeResponse(t, w, 200)
		if strings.Contains(w.Body.String(), `:true`) {
			t.Fatal("held action exposed", w.Body.String())
		}
	}
	f := newFinanceHTTPFixture()
	f.repo.historyErr = checkout.ErrRecovery
	w := f.request("POST", "/v1/staff/refunds/"+financeTestID+"/execute", `{"expected_revision":2}`)
	financeResponse(t, w, 503)
	if len(f.repo.calls) != 0 {
		t.Fatal("recovery hold dispatched", f.repo.calls)
	}
	f = newFinanceHTTPFixture()
	f.options.Service = nil
	w = f.request("POST", "/v1/staff/refunds/"+financeTestID+"/execute", `{"expected_revision":2}`)
	financeResponse(t, w, 503)
	if len(f.repo.calls) != 0 {
		t.Fatal("missing executor reached repository", f.repo.calls)
	}
	w = f.request("GET", "/v1/refunds/"+financeTestID, "")
	out := financeResponse(t, w, 200)
	var detail struct {
		Refund finance.Refund `json:"refund"`
	}
	_ = json.Unmarshal(out["data"], &detail)
	if detail.Refund.AllowedActions.Execute || !detail.Refund.AllowedActions.Approve {
		t.Fatal("executor gate changed unrelated authority", w.Body.String())
	}
}

func TestFinanceStudentRequestRequiresCurrentCompleteStudent(t *testing.T) {
	for _, role := range []string{"super_admin", "admin", "instructor", "student"} {
		f := newFinanceHTTPFixture()
		f.accounts.account.Role = role
		if role == "student" {
			f.accounts.account.ProfileComplete = false
		}
		w := f.request("POST", "/v1/orders/"+financeTestID+"/refunds", `{"reason":"Policy request"}`)
		financeResponse(t, w, 403)
		if len(f.repo.calls) != 0 {
			t.Fatal("nonstudent/incomplete request", f.repo.calls)
		}
	}
	f := newFinanceHTTPFixture()
	f.accounts.account.Role = "student"
	f.accounts.account.EmailVerified = false
	financeResponse(t, f.request("POST", "/v1/orders/"+financeTestID+"/refunds", `{"reason":"Policy request"}`), 403)
	if len(f.repo.calls) != 0 {
		t.Fatal("unverified request", f.repo.calls)
	}
}

func TestFinanceRefundInputBoundaries(t *testing.T) {
	for _, tc := range []struct{ name, action, body string }{
		{"approval minimum", "decision", `{"expected_revision":2,"decision":"approve","reason":"Reviewed","amount_paise":99,"access_treatment":"retain"}`},
		{"approval maximum", "decision", `{"expected_revision":2,"decision":"approve","reason":"Reviewed","amount_paise":9000000000000001,"access_treatment":"retain"}`},
		{"explicit access", "decision", `{"expected_revision":2,"decision":"approve","reason":"Reviewed","amount_paise":100}`},
		{"reject amount", "decision", `{"expected_revision":2,"decision":"reject","reason":"Reviewed","amount_paise":100}`},
		{"reject access", "decision", `{"expected_revision":2,"decision":"reject","reason":"Reviewed","access_treatment":"retain"}`},
		{"missing reason", "cancel", `{"expected_revision":2}`},
		{"nul reason", "cancel", `{"expected_revision":2,"reason":"No\u0000dispatch"}`},
		{"revision upper", "reconcile", `{"expected_revision":9223372036854775808}`},
		{"fraction revision", "reconcile", `{"expected_revision":1.5}`},
		{"negative revision", "reconcile", `{"expected_revision":-1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			financeResponse(t, f.request("POST", "/v1/staff/refunds/"+financeTestID+"/"+tc.action, tc.body), 422)
			if len(f.repo.calls) != 0 {
				t.Fatal("invalid refund reached repository", f.repo.calls)
			}
		})
	}
	for _, size := range []int{2000, 2001} {
		f := newFinanceHTTPFixture()
		f.accounts.account.Role = "student"
		id := financeTestKey
		f.repo.current.ResourceID = &id
		body, _ := json.Marshal(finance.RequestRefund{Reason: strings.Repeat("অ", size)})
		status := 201
		if size > 2000 {
			status = 422
		}
		financeResponse(t, f.request("POST", "/v1/orders/"+financeTestID+"/refunds", string(body)), status)
		if size > 2000 && len(f.repo.calls) != 0 {
			t.Fatal("over-limit reason reached repository")
		}
		if size == 2000 && f.repo.input.(finance.RequestRefund).Reason != strings.Repeat("অ", size) {
			t.Fatal("reason changed")
		}
	}
}

func TestFinanceInvalidReadIdentifiersAndFiltersStopBeforeRepository(t *testing.T) {
	for _, path := range []string{
		"/v1/refunds/00000000-0000-0000-0000-000000000000",
		"/v1/refunds/urn:uuid:" + financeTestID,
		"/v1/finance/operations/invalid",
		"/v1/orders/" + financeTestID + "/refunds?limit=101",
		"/v1/staff/refunds?limit=0",
		"/v1/staff/refunds?limit=invalid",
		"/v1/staff/refunds?cursor=invalid",
		"/v1/staff/refunds?approval_status=processed",
	} {
		f := newFinanceHTTPFixture()
		financeResponse(t, f.request("GET", path, ""), 422)
		if len(f.repo.calls) != 0 {
			t.Fatal("invalid lookup reached repository", path)
		}
	}
}

func TestFinanceReadAuthorityFollowsBlockedHistory(t *testing.T) {
	for _, path := range []string{"/v1/orders/" + financeTestID + "/refunds", "/v1/refunds/" + financeTestID, "/v1/staff/refunds"} {
		t.Run(path, func(t *testing.T) {
			f := newFinanceHTTPFixture()
			entered, resume := make(chan struct{}), make(chan struct{})
			f.repo.onHistory = func() { close(entered); <-resume }
			finished := make(chan *httptest.ResponseRecorder, 1)
			go func() { finished <- f.request("GET", path, "") }()
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				close(resume)
				t.Fatal("history check did not start")
			}
			f.repo.readErr = identity.ErrForbidden
			close(resume)
			select {
			case w := <-finished:
				out := financeResponse(t, w, 403)
				if out["data"] != nil {
					t.Fatal("authority changed during history wait but metadata escaped")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("read did not finish")
			}
		})
	}
}
