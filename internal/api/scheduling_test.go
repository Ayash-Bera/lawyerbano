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
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/go-chi/chi/v5"
)

const scheduleID = "10000000-0000-4000-8000-000000000001"
const scheduleKey = "10000000-0000-4000-8000-000000000002"
const scheduleOther = "10000000-0000-4000-8000-000000000003"
const scheduleFourth = "10000000-0000-4000-8000-000000000004"
const scheduleOrigin = "http://127.0.0.1:3104"
const scheduleProposal = `"title":"Evidence","starts_at":"2027-01-01T10:00:00Z","ends_at":"2027-01-01T12:00:00Z","host_account_id":"` + scheduleOther + `","instructor_id":"` + scheduleFourth + `","substitute_id":null`

type scheduleHTTPRepo struct {
	calls                                          []string
	input                                          any
	id, key                                        string
	filter                                         scheduling.ClassFilter
	class                                          scheduling.Class
	classes                                        []scheduling.Class
	hosts                                          []scheduling.HostAccount
	host                                           scheduling.HostAccount
	op                                             live.Operation
	historyErr, readErr, mutationErr, operationErr error
	onHistory, onMutation                          func()
	contexts                                       []context.Context
}

func (f *scheduleHTTPRepo) note(ctx context.Context, call string) {
	f.calls = append(f.calls, call)
	f.contexts = append(f.contexts, ctx)
}
func (f *scheduleHTTPRepo) CheckHistory(ctx context.Context) error {
	f.note(ctx, "history")
	if f.onHistory != nil {
		f.onHistory()
	}
	return f.historyErr
}
func (f *scheduleHTTPRepo) Operation(ctx context.Context, _ identity.Session, key string) (live.Operation, error) {
	f.note(ctx, "operation")
	f.key = key
	return f.op, f.operationErr
}
func (f *scheduleHTTPRepo) Hosts(ctx context.Context, _ identity.Session, cursor string, limit int) (scheduling.HostPage, error) {
	f.note(ctx, "hosts")
	f.filter = scheduling.ClassFilter{Cursor: cursor, Limit: limit}
	return scheduling.HostPage{Hosts: f.hosts}, f.readErr
}
func (f *scheduleHTTPRepo) Host(ctx context.Context, _ identity.Session, id string) (scheduling.HostAccount, error) {
	f.note(ctx, "host")
	f.id = id
	return f.host, f.readErr
}
func (f *scheduleHTTPRepo) mutate(ctx context.Context, call, key, id string, in any) (live.Operation, error) {
	f.note(ctx, call)
	f.key, f.id, f.input = key, id, in
	if f.onMutation != nil {
		f.onMutation()
	}
	return live.Operation{OperationID: "private-stale-body"}, f.mutationErr
}
func (f *scheduleHTTPRepo) ChangeHost(ctx context.Context, _ identity.Session, key, id string, in scheduling.HostChange) (live.Operation, error) {
	return f.mutate(ctx, "host_change", key, id, in)
}
func (f *scheduleHTTPRepo) SetHostReadiness(ctx context.Context, _ identity.Session, key, id string, in scheduling.HostReadiness) (live.Operation, error) {
	return f.mutate(ctx, "host_readiness", key, id, in)
}
func (f *scheduleHTTPRepo) ScheduleChange(ctx context.Context, _ identity.Session, in scheduling.Change) (live.Operation, error) {
	return f.mutate(ctx, "schedule_change", in.OperationID, in.ClassID, in)
}
func (f *scheduleHTTPRepo) StaffClasses(ctx context.Context, _ identity.Session, in scheduling.ClassFilter) (scheduling.ClassPage, error) {
	f.note(ctx, "staff_classes")
	f.filter = in
	return scheduling.ClassPage{Classes: f.classes}, f.readErr
}
func (f *scheduleHTTPRepo) Classes(ctx context.Context, _ identity.Session, in scheduling.ClassFilter) (scheduling.ClassPage, error) {
	f.note(ctx, "classes")
	f.filter = in
	return scheduling.ClassPage{Classes: f.classes}, f.readErr
}
func (f *scheduleHTTPRepo) StaffClass(ctx context.Context, _ identity.Session, id string) (scheduling.Class, error) {
	f.note(ctx, "staff_class")
	f.id = id
	return f.class, f.readErr
}
func (f *scheduleHTTPRepo) Class(ctx context.Context, _ identity.Session, id string) (scheduling.Class, error) {
	f.note(ctx, "class")
	f.id = id
	return f.class, f.readErr
}

type scheduleHTTPFixture struct {
	repo     *scheduleHTTPRepo
	options  *SchedulingOptions
	accounts *accountsFixture
	auth     *authFixture
	router   http.Handler
}

func testLiveOperation(kind, resource, id string) live.Operation {
	return live.Operation{OperationID: scheduleKey, Kind: kind, Status: "confirmed", ResourceKind: &resource, ResourceID: &id}
}
func newScheduleHTTPFixture(enabled, liveEnabled bool) *scheduleHTTPFixture {
	f := &scheduleHTTPFixture{repo: &scheduleHTTPRepo{op: testLiveOperation("schedule_change", "class", scheduleID)}, accounts: &accountsFixture{account: models.Account{ID: scheduleOther, Role: "super_admin", ProfileComplete: true, EmailVerified: true}}, auth: &authFixture{session: identity.Session{ID: scheduleFourth, CSRFToken: "csrf"}}}
	f.repo.class = scheduling.Class{ID: scheduleID, Revision: 1, OperationStatus: "confirmed", AllowedActions: scheduling.Actions{Reschedule: true, Cancel: true, Replace: true, Substitute: true, Reconcile: true, Join: true, Start: true, Teach: true}}
	f.repo.host = scheduling.HostAccount{ID: scheduleID, Revision: 1}
	f.options = &SchedulingOptions{Enabled: enabled, Repository: f.repo}
	r := chi.NewRouter()
	r.Use(requestID)
	f.options.mount(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: scheduleOrigin}, liveEnabled)
	f.router = r
	return f
}
func liveHTTPRequest(h http.Handler, method, path, body string, changes ...func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", scheduleOrigin)
	r.Header.Set("X-CSRF-Token", "csrf")
	r.Header.Set("Idempotency-Key", scheduleKey)
	r.AddCookie(&http.Cookie{Name: "lb_session", Value: "local-fixture"})
	for _, c := range changes {
		c(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func liveHTTPResponse(t *testing.T, w *httptest.ResponseRecorder, status int) map[string]json.RawMessage {
	t.Helper()
	var out map[string]json.RawMessage
	if w.Code != status || json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out["request_id"]) == 0 || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("response %d %s cache=%q", w.Code, w.Body.String(), w.Header().Get("Cache-Control"))
	}
	if status >= 400 && out["data"] != nil {
		t.Fatal("error leaked data", w.Body.String())
	}
	return out
}
func TestSchedulingHTTPReadRoutesAndActions(t *testing.T) {
	for _, tc := range []struct{ path, call string }{{"/v1/staff/classes", "staff_classes"}, {"/v1/classes", "classes"}, {"/v1/staff/classes/" + scheduleID, "staff_class"}, {"/v1/classes/" + scheduleID, "class"}, {"/v1/staff/live-hosts", "hosts"}, {"/v1/staff/live-hosts/" + scheduleID, "host"}} {
		t.Run(tc.call, func(t *testing.T) {
			f := newScheduleHTTPFixture(false, false)
			out := liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", tc.path, ""), 200)
			if f.repo.calls[len(f.repo.calls)-1] != tc.call {
				t.Fatal(f.repo.calls)
			}
			if strings.Contains(string(out["data"]), `"classes":null`) || strings.Contains(string(out["data"]), `"hosts":null`) || strings.Contains(string(out["data"]), `"blockers":null`) {
				t.Fatal(string(out["data"]))
			}
		})
	}
	for _, role := range []string{"student", "instructor", "admin", "super_admin"} {
		f := newScheduleHTTPFixture(true, true)
		f.accounts.account.Role = role
		out := liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/classes/"+scheduleID, ""), 200)
		var c scheduling.Class
		json.Unmarshal(out["data"], &c)
		if c.AllowedActions.Reschedule != (role == "super_admin") || c.AllowedActions.Join != (role == "student") || c.AllowedActions.Start != (role == "instructor" || role == "super_admin") || c.AllowedActions.Teach != c.AllowedActions.Start {
			t.Fatal(role, c.AllowedActions)
		}
		f.repo.class.OperationStatus = "pending"
		out = liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/classes/"+scheduleID, ""), 200)
		json.Unmarshal(out["data"], &c)
		if c.AllowedActions != (scheduling.Actions{}) {
			t.Fatal(c.AllowedActions)
		}
	}
	f := newScheduleHTTPFixture(true, true)
	f.repo.onHistory = func() { f.repo.readErr = identity.ErrForbidden }
	liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/classes/"+scheduleID, ""), 403)
	f = newScheduleHTTPFixture(true, true)
	f.repo.classes = []scheduling.Class{f.repo.class}
	f.repo.classes[0].AllowedActions = scheduling.Actions{}
	out := liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/classes", ""), 200)
	var p scheduling.ClassPage
	json.Unmarshal(out["data"], &p)
	if p.Classes[0].AllowedActions != (scheduling.Actions{}) {
		t.Fatal("added permission")
	}
}
func TestSchedulingHTTPFilterValidation(t *testing.T) {
	f := newScheduleHTTPFixture(true, true)
	path := "/v1/staff/classes?limit=100&cursor=" + scheduleKey + "&batch_id=" + scheduleOther + "&from=2027-01-01T00:00:00Z&to=2027-01-02T00:00:00Z"
	liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", path, ""), 200)
	if f.repo.filter.Limit != 100 || f.repo.filter.Cursor != scheduleKey || f.repo.filter.BatchID != scheduleOther || f.repo.filter.To.Sub(f.repo.filter.From) != 24*time.Hour {
		t.Fatal(f.repo.filter)
	}
	for _, query := range []string{"limit=0", "limit=101", "limit=x", "cursor=bad", "batch_id=bad", "from=2027-01-01T00:00:00Z", "to=2027-01-01T00:00:00Z", "from=bad&to=bad", "from=2027-01-02T00:00:00Z&to=2027-01-01T00:00:00Z", "limit=1&limit=2"} {
		f = newScheduleHTTPFixture(true, true)
		liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/classes?"+query, ""), 422)
		if len(f.repo.calls) != 0 {
			t.Fatal(query, f.repo.calls)
		}
	}
}
func TestSchedulingHTTPMutationMappings(t *testing.T) {
	for _, tc := range []struct {
		action, body, kind, target string
		status                     int
	}{
		{"create", `{` + scheduleProposal + `,"reason":"approved"}`, "schedule_change", scheduleKey, 201},
		{"reschedule", `{` + scheduleProposal + `,"expected_revision":2,"reason":"approved"}`, "schedule_change", scheduleID, 200},
		{"replace", `{` + scheduleProposal + `,"expected_revision":2,"reason":"approved"}`, "schedule_change", scheduleKey, 200},
		{"cancel", `{"expected_revision":2,"reason":"approved"}`, "schedule_change", scheduleID, 200},
		{"reconcile", `{"expected_revision":2,"reason":"approved"}`, "schedule_change", scheduleID, 200},
		{"substitute", `{"expected_revision":2,"substitute_id":"` + scheduleOther + `","effective_from":"2027-01-01T10:00:00Z","effective_until":"2027-01-01T12:00:00Z","reason":"approved"}`, "schedule_change", scheduleID, 200},
		{"host_create", `{"account_id":"` + scheduleOther + `","provider_user_id":"provider-owner","label":"Host","enabled":false,"reason":"approved"}`, "host_change", scheduleKey, 201},
		{"host_update", `{"expected_revision":2,"account_id":"` + scheduleOther + `","provider_user_id":"provider-owner","label":"Host","enabled":true,"reason":"approved"}`, "host_change", scheduleID, 200},
		{"readiness", `{"expected_revision":2,"purchased_capacity":100,"storage_available":false,"observed_at":"` + time.Now().UTC().Add(-time.Minute).Format(time.RFC3339) + `","approval_reference":"checked","reason":"approved"}`, "host_readiness", scheduleID, 200},
	} {
		t.Run(tc.action, func(t *testing.T) {
			f := newScheduleHTTPFixture(true, true)
			resource := "class"
			path := "/v1/staff/classes/" + scheduleID + "/" + tc.action
			if tc.action == "create" {
				path = "/v1/staff/batches/" + scheduleOther + "/classes"
			}
			if strings.HasPrefix(tc.action, "host_") {
				resource = "host"
				path = "/v1/staff/live-hosts"
				if tc.action == "host_update" {
					path += "/" + scheduleID
				}
			}
			if tc.action == "readiness" {
				resource = "host"
				path = "/v1/staff/live-hosts/" + scheduleID + "/readiness"
			}
			f.repo.op = testLiveOperation(tc.kind, resource, tc.target)
			out := liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, tc.body), tc.status)
			if !reflect.DeepEqual(f.repo.calls, []string{"history", tc.kind, "operation"}) || f.repo.key != scheduleKey || strings.Contains(string(out["data"]), "private") {
				t.Fatal(f.repo.calls, string(out["data"]))
			}
			if tc.kind == "schedule_change" {
				in := f.repo.input.(scheduling.Change)
				if in.OperationID != scheduleKey || in.Kind != tc.action || scheduling.ValidateChange(in) != nil {
					t.Fatal(in)
				}
				if tc.action == "create" {
					if in.BatchID != scheduleOther || in.ClassID != "" {
						t.Fatal(in)
					}
				} else if in.ClassID != scheduleID || in.ExpectedRevision != 2 {
					t.Fatal(in)
				}
			} else if f.repo.id != tc.target {
				t.Fatal(f.repo.id)
			}
		})
	}
}
func TestSchedulingHTTPReceiptRecovery(t *testing.T) {
	path := "/v1/staff/classes/" + scheduleID + "/cancel"
	body := `{"expected_revision":1,"reason":"approved"}`
	for _, tc := range []struct {
		name, status   string
		mutation, read error
		want           int
		lookup         bool
	}{
		{"confirmed", "confirmed", nil, nil, 200, true}, {"pending", "pending", nil, nil, 202, true}, {"uncertain confirmed", "confirmed", checkout.ErrPending, nil, 202, true}, {"recovery confirmed", "confirmed", live.ErrRecovery, nil, 202, true}, {"rejected", "rejected", live.ErrRecovery, nil, 200, true}, {"stale", "confirmed", nil, identity.ErrSessionStale, 401, true}, {"foreign", "confirmed", nil, live.ErrNotFound, 404, true}, {"denied", "confirmed", nil, identity.ErrForbidden, 403, true}, {"recovery read", "confirmed", nil, live.ErrRecovery, 503, true}, {"business", "confirmed", live.ErrConflict, nil, 409, false}, {"joined conflict", "confirmed", errors.Join(live.ErrRecovery, live.ErrConflict), nil, 409, false}, {"joined identity", "confirmed", errors.Join(live.ErrRecovery, identity.ErrForbidden), nil, 403, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newScheduleHTTPFixture(true, true)
			f.repo.op.Status = tc.status
			if tc.status == "rejected" {
				code := "operation_conflict"
				f.repo.op.ErrorCode = &code
			}
			f.repo.mutationErr, f.repo.operationErr = tc.mutation, tc.read
			w := liveHTTPRequest(f.router, "POST", path, body)
			liveHTTPResponse(t, w, tc.want)
			if strings.Contains(w.Body.String(), "private") {
				t.Fatal(w.Body.String())
			}
			want := 2
			if tc.lookup {
				want++
			}
			if len(f.repo.calls) != want {
				t.Fatal(f.repo.calls)
			}
		})
	}
	for name, change := range map[string]func(*live.Operation){"key": func(v *live.Operation) { v.OperationID = scheduleOther }, "kind": func(v *live.Operation) { v.Kind = "host_change" }, "target": func(v *live.Operation) { v.ResourceID = &v.OperationID }, "null target": func(v *live.Operation) { v.ResourceID = nil }, "resource": func(v *live.Operation) { s := "host"; v.ResourceKind = &s }, "error": func(v *live.Operation) { s := "secret\n"; v.Status = "rejected"; v.ErrorCode = &s }} {
		t.Run(name, func(t *testing.T) {
			f := newScheduleHTTPFixture(true, true)
			change(&f.repo.op)
			liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body), 503)
		})
	}
	f := newScheduleHTTPFixture(true, true)
	f.repo.op.Status = "pending"
	f.repo.op.ResourceID = nil
	f.repo.op.ResourceKind = nil
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body), 202)
}
func TestSchedulingHTTPAuthAndValidation(t *testing.T) {
	path := "/v1/staff/classes/" + scheduleID + "/cancel"
	body := `{"expected_revision":1,"reason":"approved"}`
	for _, role := range []string{"student", "instructor", "admin"} {
		f := newScheduleHTTPFixture(true, true)
		f.accounts.account.Role = role
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body), 403)
		if len(f.repo.calls) != 0 {
			t.Fatal(f.repo.calls)
		}
		if role != "admin" {
			liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/staff/classes", ""), 403)
		}
	}
	for _, change := range []func(*http.Request){func(r *http.Request) { r.Header.Del("Cookie") }, func(r *http.Request) { r.Header.Set("Origin", "https://foreign.invalid") }, func(r *http.Request) { r.Header.Del("X-CSRF-Token") }} {
		f := newScheduleHTTPFixture(true, true)
		w := liveHTTPRequest(f.router, "POST", path, body, change)
		if w.Code != 401 && w.Code != 403 {
			t.Fatal(w.Code)
		}
		if len(f.repo.calls) != 0 {
			t.Fatal(f.repo.calls)
		}
	}
	f := newScheduleHTTPFixture(false, true)
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body), 503)
	if len(f.repo.calls) != 0 {
		t.Fatal(f.repo.calls)
	}
	for _, bad := range []string{`null`, `[]`, `{}`, `{"expected_revision":0,"reason":"approved"}`, `{"expected_revision":1,"reason":"x"}`, `{"expected_revision":1,"reason":"a\u0000b"}`, `{"expected_revision":1,"reason":"ok!","extra":1}`, `{"expected_revision":1,"reason":"one","reason":"two"}`, `{"expected_revision":1,"reason":"one","\u0072eason":"two"}`, `{"expected_revision":1,"reason":"one","REASON":"two"}`, body + `{}`, `{"expected_revision":null,"reason":"approved"}`} {
		f := newScheduleHTTPFixture(true, true)
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, bad), 422)
		if len(f.repo.calls) > 1 {
			t.Fatal(bad, f.repo.calls)
		}
	}
	f = newScheduleHTTPFixture(true, true)
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, strings.Repeat(" ", 16385)+body), 413)
	for _, change := range []func(*http.Request){func(r *http.Request) { r.Header.Add("Idempotency-Key", scheduleKey) }, func(r *http.Request) { r.Header.Set("Idempotency-Key", "bad") }} {
		f = newScheduleHTTPFixture(true, true)
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body, change), 422)
		if len(f.repo.calls) > 1 {
			t.Fatal(f.repo.calls)
		}
	}
	f = newScheduleHTTPFixture(true, true)
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }), 415)
}

func TestSchedulingHTTPHostReadinessBounds(t *testing.T) {
	base := scheduling.HostReadiness{ExpectedRevision: 1, PurchasedCapacity: 100, StorageAvailable: false, ObservedAt: time.Now().Add(-time.Minute), ApprovalReference: "checked", Reason: "approved"}
	for name, change := range map[string]func(*scheduling.HostReadiness){
		"revision":        func(v *scheduling.HostReadiness) { v.ExpectedRevision = 0 },
		"capacity low":    func(v *scheduling.HostReadiness) { v.PurchasedCapacity = 0 },
		"capacity high":   func(v *scheduling.HostReadiness) { v.PurchasedCapacity = 100001 },
		"reference blank": func(v *scheduling.HostReadiness) { v.ApprovalReference = " " },
		"reference long":  func(v *scheduling.HostReadiness) { v.ApprovalReference = strings.Repeat("শ", 257) },
		"reference nul":   func(v *scheduling.HostReadiness) { v.ApprovalReference = "a\x00b" },
		"reason":          func(v *scheduling.HostReadiness) { v.Reason = "no" },
		"missing clock":   func(v *scheduling.HostReadiness) { v.ObservedAt = time.Time{} },
		"future":          func(v *scheduling.HostReadiness) { v.ObservedAt = time.Now().Add(time.Minute) },
		"stale":           func(v *scheduling.HostReadiness) { v.ObservedAt = time.Now().Add(-16 * time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newScheduleHTTPFixture(true, true)
			v := base
			change(&v)
			raw, _ := json.Marshal(v)
			liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/staff/live-hosts/"+scheduleID+"/readiness", string(raw)), 422)
			if len(f.repo.calls) > 1 {
				t.Fatal(f.repo.calls)
			}
		})
	}
	for _, capacity := range []int{1, 100000} {
		f := newScheduleHTTPFixture(true, true)
		f.repo.op = testLiveOperation("host_readiness", "host", scheduleID)
		v := base
		v.PurchasedCapacity = capacity
		v.ApprovalReference = strings.Repeat("শ", 256)
		v.Reason = strings.Repeat("শ", 500)
		raw, _ := json.Marshal(v)
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/staff/live-hosts/"+scheduleID+"/readiness", string(raw)), 200)
		if f.repo.input.(scheduling.HostReadiness).StorageAvailable {
			t.Fatal("false evidence changed")
		}
	}
	f := newScheduleHTTPFixture(true, true)
	raw, _ := json.Marshal(base)
	body := strings.Replace(string(raw), `"storage_available":false,`, "", 1)
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/staff/live-hosts/"+scheduleID+"/readiness", body), 422)
}

func TestSchedulingHTTPReadAndWriteFences(t *testing.T) {
	for _, config := range []struct{ enabled, live bool }{{false, false}, {false, true}, {true, false}} {
		f := newScheduleHTTPFixture(config.enabled, config.live)
		out := liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/classes/"+scheduleID, ""), 200)
		var v scheduling.Class
		json.Unmarshal(out["data"], &v)
		if v.AllowedActions.Reschedule != config.enabled || v.AllowedActions.Start != config.live {
			t.Fatal(config, v.AllowedActions)
		}
	}
	f := newScheduleHTTPFixture(true, true)
	f.repo.historyErr = live.ErrRecovery
	out := liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/classes/"+scheduleID, ""), 200)
	var v scheduling.Class
	json.Unmarshal(out["data"], &v)
	if v.AllowedActions != (scheduling.Actions{}) {
		t.Fatal(v.AllowedActions)
	}
	path := "/v1/staff/classes/" + scheduleID + "/cancel"
	body := `{"expected_revision":1,"reason":"approved"}`
	for _, field := range []string{"verified", "profile"} {
		f = newScheduleHTTPFixture(true, true)
		if field == "verified" {
			f.accounts.account.EmailVerified = false
		} else {
			f.accounts.account.ProfileComplete = false
		}
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body), 403)
		if len(f.repo.calls) != 0 {
			t.Fatal(f.repo.calls)
		}
	}
	f = newScheduleHTTPFixture(true, true)
	f.repo.historyErr = live.ErrRecovery
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body), 503)
	if !reflect.DeepEqual(f.repo.calls, []string{"history"}) {
		t.Fatal(f.repo.calls)
	}
	f = newScheduleHTTPFixture(true, true)
	ctx, cancel := context.WithCancel(context.Background())
	f.repo.onMutation = cancel
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body, func(r *http.Request) { *r = *r.WithContext(ctx) }), 503)
	if len(f.repo.calls) != 2 {
		t.Fatal(f.repo.calls)
	}
	for _, missing := range []string{"options", "repository", "identity", "service", "accounts"} {
		f = newScheduleHTTPFixture(true, true)
		a := &IdentityOptions{Service: f.auth, Accounts: f.accounts}
		switch missing {
		case "options":
			f.options = nil
		case "repository":
			f.options.Repository = nil
		case "identity":
			a = nil
		case "service":
			a.Service = nil
		case "accounts":
			a.Accounts = nil
		}
		r := chi.NewRouter()
		f.options.mount(r, a, true)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/v1/classes", nil))
		if w.Code != 404 {
			t.Fatal(missing, w.Code)
		}
	}
}

func TestSchedulingHTTPRejectsUnsupportedChangeShapes(t *testing.T) {
	for _, tc := range []struct{ path, body string }{
		{"/v1/staff/classes/" + scheduleID + "/cancel", `{"expected_revision":1,"reason":"approved","title":"unused"}`},
		{"/v1/staff/classes/" + scheduleID + "/substitute", `{"expected_revision":1,"substitute_id":"bad","effective_from":"2027-01-01T10:00:00Z","effective_until":"2027-01-01T11:00:00Z","reason":"approved"}`},
		{"/v1/staff/classes/" + scheduleID + "/reschedule", `{` + strings.Replace(scheduleProposal, `12:00:00Z`, `10:00:00Z`, 1) + `,"expected_revision":1,"reason":"approved"}`},
		{"/v1/staff/batches/" + scheduleOther + "/classes", `{` + scheduleProposal + `,"class_id":"` + scheduleID + `","reason":"approved"}`},
		{"/v1/staff/live-hosts", `{"expected_revision":1,"account_id":"` + scheduleOther + `","provider_user_id":"owner","label":"Host","enabled":true,"reason":"approved"}`},
		{"/v1/staff/live-hosts/" + scheduleID, `{"expected_revision":0,"account_id":"` + scheduleOther + `","provider_user_id":"owner","label":"Host","enabled":true,"reason":"approved"}`},
		{"/v1/staff/live-hosts", `{"account_id":"` + scheduleOther + `","provider_user_id":"owner","label":"Host","reason":"approved"}`},
	} {
		f := newScheduleHTTPFixture(true, true)
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", tc.path, tc.body), 422)
		if len(f.repo.calls) > 1 {
			t.Fatal(f.repo.calls)
		}
	}
	f := newScheduleHTTPFixture(true, true)
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/staff/classes/"+scheduleID+"/invented", `{}`), 404)
	if len(f.repo.calls) > 1 {
		t.Fatal(f.repo.calls)
	}
}
