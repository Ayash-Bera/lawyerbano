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
	"github.com/go-chi/chi/v5"
)

type liveHTTPRepo struct {
	calls                                          []string
	lookupKeys                                     []string
	evidenceCalls                                  []liveEvidenceCall
	key, id, original                              string
	input                                          any
	contexts                                       []context.Context
	permit                                         live.Permit
	activity                                       live.ClassActivity
	authorization                                  live.RemovalAuthorization
	op                                             live.Operation
	readErr, historyErr, mutationErr, operationErr error
	onHistory, onMutation                          func()
	loadConsumed                                   func(context.Context, identity.Session, string) (live.CredentialWork, error)
}

type liveEvidenceCall struct {
	classID, requestID, operationID string
	input                           live.RemovalEvidence
}

func (f *liveHTTPRepo) note(ctx context.Context, call string) {
	f.calls = append(f.calls, call)
	f.contexts = append(f.contexts, ctx)
}
func (f *liveHTTPRepo) CheckHistory(ctx context.Context) error {
	f.note(ctx, "history")
	if f.onHistory != nil {
		f.onHistory()
	}
	return f.historyErr
}
func (f *liveHTTPRepo) Operation(ctx context.Context, _ identity.Session, key string) (live.Operation, error) {
	f.note(ctx, "operation")
	f.lookupKeys = append(f.lookupKeys, key)
	f.key = key
	return f.op, f.operationErr
}
func (f *liveHTTPRepo) IssuePermit(ctx context.Context, _ identity.Session, key, id string, in live.PermitRequest) (live.Permit, error) {
	f.note(ctx, "issue")
	f.key, f.id, f.input = key, id, in
	if f.onMutation != nil {
		f.onMutation()
	}
	return live.Permit{ID: "private-stale-permit"}, f.mutationErr
}
func (f *liveHTTPRepo) Permit(ctx context.Context, _ identity.Session, id string) (live.Permit, error) {
	f.note(ctx, "permit")
	f.key = id
	return f.permit, f.readErr
}
func (f *liveHTTPRepo) LoadConsumedPermit(ctx context.Context, session identity.Session, id string) (live.CredentialWork, error) {
	f.note(ctx, "consumed")
	return f.loadConsumed(ctx, session, id)
}
func (f *liveHTTPRepo) Activity(ctx context.Context, _ identity.Session, id string) (live.ClassActivity, error) {
	f.note(ctx, "activity")
	f.id = id
	return f.activity, f.readErr
}
func (f *liveHTTPRepo) mutate(ctx context.Context, call, id, key string, in any) (live.Operation, error) {
	f.note(ctx, call)
	f.id, f.key, f.input = id, key, in
	if f.onMutation != nil {
		f.onMutation()
	}
	return live.Operation{OperationID: "private-stale-result"}, f.mutationErr
}
func (f *liveHTTPRepo) ChangeTeaching(ctx context.Context, _ identity.Session, key, id string, in live.TeachingRequest) (live.Operation, error) {
	return f.mutate(ctx, "teaching", id, key, in)
}
func (f *liveHTTPRepo) RequestRemoval(ctx context.Context, _ identity.Session, key, id string, in live.RemovalRequest) (live.Operation, error) {
	return f.mutate(ctx, "removal", id, key, in)
}
func (f *liveHTTPRepo) AuthorizeRemoval(ctx context.Context, _ identity.Session, id, original string) (live.RemovalAuthorization, error) {
	f.note(ctx, "authorize")
	f.id, f.original = id, original
	return f.authorization, f.readErr
}
func (f *liveHTTPRepo) RecordRemovalEvidence(ctx context.Context, _ identity.Session, id, original, key string, in live.RemovalEvidence) (live.Operation, error) {
	f.evidenceCalls = append(f.evidenceCalls, liveEvidenceCall{id, original, key, in})
	f.original = original
	return f.mutate(ctx, "evidence", id, key, in)
}

type liveRedeemerFixture struct {
	calls       int
	ctx         context.Context
	id          string
	credentials live.JoinCredentials
	err         error
	onCall      func()
}

func (f *liveRedeemerFixture) Redeem(ctx context.Context, _ identity.Session, id string) (live.JoinCredentials, error) {
	f.calls++
	f.ctx, f.id = ctx, id
	if f.onCall != nil {
		f.onCall()
	}
	return f.credentials, f.err
}

type liveHTTPFixture struct {
	repo     *liveHTTPRepo
	redeemer *liveRedeemerFixture
	options  *LiveOptions
	accounts *accountsFixture
	auth     *authFixture
	router   http.Handler
}

func newLiveHTTPFixture(enabled bool) *liveHTTPFixture {
	f := &liveHTTPFixture{repo: &liveHTTPRepo{op: testLiveOperation("teaching_change", "class", scheduleID), permit: live.Permit{ID: scheduleKey, ClassID: scheduleID, ClassRevision: 2, Purpose: "start", Status: "issued", ExpiresAt: time.Now().Add(time.Minute)}, activity: live.ClassActivity{ClassID: scheduleID, ClassRevision: 2, TeachingState: "idle", RecordingStatus: "unknown"}, authorization: live.RemovalAuthorization{ClassID: scheduleID, ClassRevision: 2, ParticipantID: scheduleFourth, OperationID: scheduleOther, OccurrenceID: "occurrence", SDKUserID: 12, ExpiresAt: time.Now().Add(time.Minute)}}, redeemer: &liveRedeemerFixture{credentials: live.JoinCredentials{ClassID: scheduleID, ClassRevision: 2, Role: "host", MeetingNumber: "12345678901", SDKKey: "local-sdk-key", Signature: "private-signature", Password: "private-password", UserName: "Instructor", UserEmail: "instructor@example.test", ZAK: ptrString("private-zak"), ExpiresAt: time.Now().Add(30 * time.Minute), RegistrationStatus: "not_required"}}, accounts: &accountsFixture{account: models.Account{ID: scheduleOther, Role: "instructor", ProfileComplete: true, EmailVerified: true}}, auth: &authFixture{session: identity.Session{ID: scheduleFourth, CSRFToken: "csrf"}}}
	f.repo.loadConsumed = func(_ context.Context, session identity.Session, id string) (live.CredentialWork, error) {
		purpose := "start"
		if f.redeemer.credentials.Role == "student" {
			purpose = "join"
		}
		return live.CredentialWork{PermitID: id, SessionID: session.ID, AccountID: session.Account.ID, ClassID: f.redeemer.credentials.ClassID, ClassRevision: f.redeemer.credentials.ClassRevision, Purpose: purpose, MeetingID: f.redeemer.credentials.MeetingNumber, DisplayName: f.redeemer.credentials.UserName, Email: f.redeemer.credentials.UserEmail, ConsumedAt: f.repo.permit.ExpiresAt.Add(-time.Minute), PermitExpiresAt: f.repo.permit.ExpiresAt}, nil
	}
	f.options = &LiveOptions{Enabled: enabled, Repository: f.repo, Credentials: f.redeemer}
	r := chi.NewRouter()
	r.Use(requestID)
	f.options.mount(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: scheduleOrigin})
	f.router = r
	return f
}
func ptrString(s string) *string { return &s }

func TestLiveHTTPPermitStateProjection(t *testing.T) {
	for _, tc := range []struct {
		state  string
		status int
		code   string
	}{
		{"issued", 201, ""}, {"pending", 503, "recovery_unavailable"}, {"denied", 403, "forbidden"},
		{"consumed", 409, "permit_consumed"}, {"expired", 410, "permit_expired"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			f := newLiveHTTPFixture(true)
			f.repo.permit.Status = tc.state
			expires := f.repo.permit.ExpiresAt
			out := liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/live/permits/"+scheduleKey, ""), 200)
			var p live.Permit
			if json.Unmarshal(out["data"], &p) != nil || p.Status != tc.state || !p.ExpiresAt.Equal(expires) || p.ID != scheduleKey {
				t.Fatal("status projection changed original binding", p)
			}
			for range 2 {
				w := liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/permits", `{"expected_revision":2,"purpose":"start"}`)
				liveHTTPResponse(t, w, tc.status)
				if tc.code != "" && !strings.Contains(w.Body.String(), `"code":"`+tc.code+`"`) {
					t.Fatal(w.Body.String())
				}
			}
			if f.redeemer.calls != 0 || !f.repo.permit.ExpiresAt.Equal(expires) || f.repo.key != scheduleKey {
				t.Fatal("status caused redemption or allocation drift")
			}
		})
	}
}

func TestLiveHTTPMetadataAndDisabledEffects(t *testing.T) {
	for _, tc := range []struct{ path, call string }{{"/v1/live/operations/" + scheduleKey, "operation"}, {"/v1/live/permits/" + scheduleKey, "permit"}, {"/v1/classes/" + scheduleID + "/activity", "activity"}} {
		f := newLiveHTTPFixture(false)
		out := liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", tc.path, ""), 200)
		if f.repo.calls[len(f.repo.calls)-1] != tc.call {
			t.Fatal(f.repo.calls)
		}
		if strings.Contains(string(out["data"]), `"boundaries":null`) || strings.Contains(string(out["data"]), `"incidents":null`) || strings.Contains(string(out["data"]), `"participants":null`) {
			t.Fatal(string(out["data"]))
		}
	}
	for _, path := range []string{"/v1/classes/" + scheduleID + "/permits", "/v1/live/permits/" + scheduleKey + "/redeem", "/v1/classes/" + scheduleID + "/teaching", "/v1/classes/" + scheduleID + "/removals", "/v1/classes/" + scheduleID + "/removals/" + scheduleOther + "/authorize", "/v1/classes/" + scheduleID + "/removals/" + scheduleOther + "/evidence"} {
		f := newLiveHTTPFixture(false)
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, `{}`), 503)
		if len(f.repo.calls) != 0 || f.redeemer.calls != 0 {
			t.Fatal(path, f.repo.calls)
		}
	}
	f := newLiveHTTPFixture(true)
	f.repo.activity.ClassID = scheduleOther
	liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/classes/"+scheduleID+"/activity", ""), 503)
}
func TestLiveHTTPIssuePermitRechecksExactTuple(t *testing.T) {
	for _, tc := range []struct {
		role, purpose string
		want          int
	}{{"student", "join", 201}, {"instructor", "start", 201}, {"super_admin", "start", 201}, {"admin", "start", 403}, {"student", "start", 403}, {"instructor", "join", 403}} {
		f := newLiveHTTPFixture(true)
		f.accounts.account.Role = tc.role
		f.repo.permit.Purpose = tc.purpose
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/permits", `{"expected_revision":2,"purpose":"`+tc.purpose+`"}`), tc.want)
		if tc.want == 201 {
			if !reflect.DeepEqual(f.repo.calls, []string{"history", "issue", "permit"}) || f.repo.key != scheduleKey || f.repo.id != scheduleID || f.repo.input != (live.PermitRequest{ExpectedRevision: 2, Purpose: tc.purpose}) {
				t.Fatal(f.repo.calls, f.repo.input)
			}
		}
	}
	for _, mutate := range []func(*liveHTTPFixture){func(f *liveHTTPFixture) { f.repo.permit.ID = scheduleOther }, func(f *liveHTTPFixture) { f.repo.permit.ClassID = scheduleOther }, func(f *liveHTTPFixture) { f.repo.permit.ClassRevision = 3 }, func(f *liveHTTPFixture) { f.repo.permit.Purpose = "join" }, func(f *liveHTTPFixture) { f.repo.readErr = identity.ErrSessionStale }} {
		f := newLiveHTTPFixture(true)
		mutate(f)
		w := liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/permits", `{"expected_revision":2,"purpose":"start"}`)
		if w.Code != 503 && w.Code != 401 {
			t.Fatal(w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "private") {
			t.Fatal(w.Body.String())
		}
	}
	f := newLiveHTTPFixture(true)
	f.repo.mutationErr = checkout.ErrPending
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/permits", `{"expected_revision":2,"purpose":"start"}`), 503)
	if len(f.repo.calls) != 2 {
		t.Fatal("invented permit recovery", f.repo.calls)
	}
}
func TestLiveHTTPThreeRemovalIdentifiersAndReplay(t *testing.T) {
	f := newLiveHTTPFixture(true)
	f.repo.op = testLiveOperation("removal_evidence", "participant", scheduleFourth)
	path := "/v1/classes/" + scheduleID + "/removals/" + scheduleOther + "/evidence"
	body := `{"expected_revision":2,"participant_id":"` + scheduleFourth + `","outcome":"sdk_acknowledged"}`
	for i := 0; i < 2; i++ {
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body), 200)
	}
	want := liveEvidenceCall{scheduleID, scheduleOther, scheduleKey, live.RemovalEvidence{ExpectedRevision: 2, ParticipantID: scheduleFourth, Outcome: "sdk_acknowledged"}}
	if !reflect.DeepEqual(f.repo.evidenceCalls, []liveEvidenceCall{want, want}) {
		t.Fatalf("evidence arguments: got %+v want %+v twice", f.repo.evidenceCalls, want)
	}
	if !reflect.DeepEqual(f.repo.lookupKeys, []string{scheduleKey, scheduleKey}) {
		t.Fatal("receipt lookup changed operation key", f.repo.lookupKeys)
	}
	if !reflect.DeepEqual(f.repo.calls, []string{"history", "evidence", "operation", "history", "evidence", "operation"}) {
		t.Fatal(f.repo.calls)
	}
}
func TestLiveHTTPTeachingRemovalAuthorization(t *testing.T) {
	for _, action := range []string{"start", "pause", "resume", "end"} {
		f := newLiveHTTPFixture(true)
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/teaching", `{"expected_revision":2,"action":"`+action+`","reason":"teaching"}`), 200)
		if f.repo.input != (live.TeachingRequest{ExpectedRevision: 2, Action: action, Reason: "teaching"}) {
			t.Fatal(f.repo.input)
		}
	}
	f := newLiveHTTPFixture(true)
	f.repo.op = testLiveOperation("removal_request", "participant", scheduleFourth)
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/removals", `{"expected_revision":2,"participant_id":"`+scheduleFourth+`","reason":"reviewed"}`), 200)
	if f.repo.input != (live.RemovalRequest{ExpectedRevision: 2, ParticipantID: scheduleFourth, Reason: "reviewed"}) {
		t.Fatal(f.repo.input)
	}
	f = newLiveHTTPFixture(true)
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/removals/"+scheduleOther+"/authorize", `{}`, func(r *http.Request) { r.Header.Del("Idempotency-Key") }), 200)
	if f.repo.id != scheduleID || f.repo.original != scheduleOther || !reflect.DeepEqual(f.repo.calls, []string{"history", "authorize"}) {
		t.Fatal(f.repo.calls)
	}
	for _, mutate := range []func(*live.RemovalAuthorization){func(v *live.RemovalAuthorization) { v.ClassID = scheduleKey }, func(v *live.RemovalAuthorization) { v.OperationID = scheduleKey }, func(v *live.RemovalAuthorization) { v.ParticipantID = "bad" }, func(v *live.RemovalAuthorization) { v.ClassRevision = 0 }, func(v *live.RemovalAuthorization) { v.SDKUserID = 0 }, func(v *live.RemovalAuthorization) { v.OccurrenceID = "" }, func(v *live.RemovalAuthorization) { v.ExpiresAt = time.Now().Add(-time.Second) }} {
		f = newLiveHTTPFixture(true)
		mutate(&f.repo.authorization)
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/removals/"+scheduleOther+"/authorize", `{}`), 503)
	}
}

func TestLiveHTTPTeachingAndRemovalBindOriginalKey(t *testing.T) {
	for _, tc := range []struct{ action, kind, resource, target, body string }{
		{"teaching", "teaching_change", "class", scheduleID, `{"expected_revision":2,"action":"start","reason":"teaching"}`},
		{"removals", "removal_request", "participant", scheduleFourth, `{"expected_revision":2,"participant_id":"` + scheduleFourth + `","reason":"reviewed"}`},
	} {
		t.Run(tc.action, func(t *testing.T) {
			f := newLiveHTTPFixture(true)
			f.repo.op = testLiveOperation(tc.kind, tc.resource, tc.target)
			var mutations [][2]string
			f.repo.onMutation = func() { mutations = append(mutations, [2]string{f.repo.key, f.repo.id}) }
			for i := 0; i < 2; i++ {
				liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/"+tc.action, tc.body), 200)
			}
			want := [][2]string{{scheduleKey, scheduleID}, {scheduleKey, scheduleID}}
			if !reflect.DeepEqual(mutations, want) {
				t.Fatalf("mutation key/class before receipt read: got %v want %v", mutations, want)
			}
			if f.repo.key != scheduleKey || !reflect.DeepEqual(f.repo.calls, []string{"history", strings.TrimSuffix(tc.action, "s"), "operation", "history", strings.TrimSuffix(tc.action, "s"), "operation"}) {
				t.Fatal(f.repo.calls, f.repo.key)
			}
		})
	}
}
func TestLiveHTTPRedemptionPrivateAndOneShot(t *testing.T) {
	f := newLiveHTTPFixture(true)
	path := "/v1/live/permits/" + scheduleKey + "/redeem"
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, `{}`, func(r *http.Request) { r.Header.Del("Idempotency-Key") }), 200)
	if f.redeemer.calls != 1 || f.redeemer.id != scheduleKey || !reflect.DeepEqual(f.repo.calls, []string{"history", "consumed"}) {
		t.Fatal(f.repo.calls, f.redeemer.calls)
	}
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{{live.ErrPermitExpired, 410, "permit_expired"}, {live.ErrPermitConsumed, 409, "permit_consumed"}, {live.ErrRegistrationPending, 503, "registration_pending"}, {identity.ErrSessionStale, 401, "session_stale"}, {live.ErrNotFound, 404, "not_found"}, {errors.New("private-signature"), 503, "live_unavailable"}} {
		f = newLiveHTTPFixture(true)
		f.redeemer.err = tc.err
		w := liveHTTPRequest(f.router, "POST", path, `{}`)
		out := liveHTTPResponse(t, w, tc.status)
		if !strings.Contains(string(out["error"]), tc.code) || strings.Contains(w.Body.String(), "private-signature") || f.redeemer.calls != 1 {
			t.Fatal(w.Body.String())
		}
	}
	for name, mutate := range map[string]func(*live.JoinCredentials){"id": func(v *live.JoinCredentials) { v.ClassID = "bad" }, "revision": func(v *live.JoinCredentials) { v.ClassRevision = 0 }, "role": func(v *live.JoinCredentials) { v.Role = "student" }, "signature": func(v *live.JoinCredentials) { v.Signature = "" }, "key": func(v *live.JoinCredentials) { v.SDKKey = "" }, "meeting": func(v *live.JoinCredentials) { v.MeetingNumber = "not-a-number" }, "expiry": func(v *live.JoinCredentials) { v.ExpiresAt = time.Time{} }, "zak": func(v *live.JoinCredentials) { v.ZAK = nil }, "role permission": func(v *live.JoinCredentials) {
		v.Role = "student"
		v.RegistrantToken = ptrString("private-tk")
		v.ZAK = nil
		v.RegistrationStatus = "approved"
	}} {
		t.Run(name, func(t *testing.T) {
			f := newLiveHTTPFixture(true)
			mutate(&f.redeemer.credentials)
			w := liveHTTPRequest(f.router, "POST", path, `{}`)
			liveHTTPResponse(t, w, 503)
			if strings.Contains(w.Body.String(), "private-") {
				t.Fatal(w.Body.String())
			}
		})
	}
	f = newLiveHTTPFixture(true)
	f.accounts.account.Role = "student"
	f.redeemer.credentials.Role = "student"
	f.redeemer.credentials.ZAK = nil
	f.redeemer.credentials.RegistrantToken = ptrString("private-tk")
	f.redeemer.credentials.RegistrationStatus = "approved"
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, `{}`), 200)
}
func TestLiveHTTPErrorsCancelAndValidation(t *testing.T) {
	path := "/v1/classes/" + scheduleID + "/teaching"
	body := `{"expected_revision":2,"action":"start","reason":"teaching"}`
	for _, tc := range []struct {
		err    error
		status int
		lookup bool
	}{{nil, 200, true}, {live.ErrRecovery, 202, true}, {checkout.ErrPending, 202, true}, {live.ErrConflict, 409, false}, {errors.Join(live.ErrRecovery, identity.ErrForbidden), 403, false}, {errors.Join(live.ErrRecovery, live.ErrNotFound), 404, false}, {errors.Join(live.ErrRecovery, live.ErrConflict), 409, false}} {
		f := newLiveHTTPFixture(true)
		f.repo.mutationErr = tc.err
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body), tc.status)
		if (len(f.repo.calls) == 3) != tc.lookup {
			t.Fatal(f.repo.calls)
		}
	}
	for _, err := range []error{identity.ErrForbidden, identity.ErrSessionStale, live.ErrNotFound, live.ErrRecovery} {
		f := newLiveHTTPFixture(true)
		f.repo.operationErr = err
		w := liveHTTPRequest(f.router, "POST", path, body)
		if w.Code < 400 || strings.Contains(w.Body.String(), "private") {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	for _, role := range []string{"student", "admin"} {
		f := newLiveHTTPFixture(true)
		f.accounts.account.Role = role
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body), 403)
		if len(f.repo.calls) != 0 {
			t.Fatal(f.repo.calls)
		}
	}
	for _, bad := range []string{`{}`, `{"expected_revision":2,"action":"unknown","reason":"teaching"}`, `{"expected_revision":2,"action":"start","reason":"x"}`, `{"expected_revision":2,"action":"start","reason":"teaching","extra":1}`, `{"expected_revision":2,"action":"start","reason":"teaching","action":"end"}`} {
		f := newLiveHTTPFixture(true)
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, bad), 422)
		if len(f.repo.calls) > 1 {
			t.Fatal(f.repo.calls)
		}
	}
	for _, path := range []string{"/v1/live/permits/" + scheduleKey + "/redeem", "/v1/classes/" + scheduleID + "/removals/" + scheduleOther + "/authorize"} {
		for _, body := range []string{`null`, `[]`, `{"unexpected":true}`, `{} {}`} {
			f := newLiveHTTPFixture(true)
			liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body), 422)
			if f.redeemer.calls != 0 || len(f.repo.calls) > 1 {
				t.Fatal(f.repo.calls)
			}
		}
	}
	f := newLiveHTTPFixture(true)
	ctx, cancel := context.WithCancel(context.Background())
	f.repo.onMutation = cancel
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, body, func(r *http.Request) { *r = *r.WithContext(ctx) }), 503)
	if len(f.repo.calls) != 2 {
		t.Fatal("read after cancellation", f.repo.calls)
	}
	f = newLiveHTTPFixture(true)
	ctx, cancel = context.WithCancel(context.Background())
	f.redeemer.onCall = cancel
	w := liveHTTPRequest(f.router, "POST", "/v1/live/permits/"+scheduleKey+"/redeem", `{}`, func(r *http.Request) { *r = *r.WithContext(ctx) })
	liveHTTPResponse(t, w, 503)
	if strings.Contains(w.Body.String(), "private-") {
		t.Fatal(w.Body.String())
	}
}

func TestLiveHTTPCredentialBounds(t *testing.T) {
	path := "/v1/live/permits/" + scheduleKey + "/redeem"
	for name, change := range map[string]func(*live.JoinCredentials){
		"encoded budget":    func(v *live.JoinCredentials) { v.Signature = strings.Repeat("<", 16384) },
		"signature bytes":   func(v *live.JoinCredentials) { v.Signature = strings.Repeat("s", 16385) },
		"sdk bytes":         func(v *live.JoinCredentials) { v.SDKKey = strings.Repeat("s", 4097) },
		"password bytes":    func(v *live.JoinCredentials) { v.Password = strings.Repeat("s", 129) },
		"zak bytes":         func(v *live.JoinCredentials) { v.ZAK = ptrString(strings.Repeat("s", 8193)) },
		"nul":               func(v *live.JoinCredentials) { v.Signature = "secret\x00" },
		"C1":                func(v *live.JoinCredentials) { v.UserName = "name\u0085" },
		"name count":        func(v *live.JoinCredentials) { v.UserName = strings.Repeat("শ", 201) },
		"mail display":      func(v *live.JoinCredentials) { v.UserEmail = "Name <instructor@example.test>" },
		"mail invalid":      func(v *live.JoinCredentials) { v.UserEmail = "not-an-address" },
		"both credentials":  func(v *live.JoinCredentials) { v.RegistrantToken = ptrString("private-token") },
		"host registration": func(v *live.JoinCredentials) { v.RegistrationStatus = "approved" },
		"expired":           func(v *live.JoinCredentials) { v.ExpiresAt = time.Now().Add(-time.Second) },
		"short meeting":     func(v *live.JoinCredentials) { v.MeetingNumber = "12345678" },
		"leading zero":      func(v *live.JoinCredentials) { v.MeetingNumber = "023456789" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newLiveHTTPFixture(true)
			change(&f.redeemer.credentials)
			w := liveHTTPRequest(f.router, "POST", path, `{}`)
			liveHTTPResponse(t, w, 503)
			if strings.Contains(w.Body.String(), "private-") {
				t.Fatal(w.Body.String())
			}
		})
	}
	f := newLiveHTTPFixture(true)
	f.redeemer.credentials.UserName = strings.Repeat("শ", 200)
	f.redeemer.credentials.Password = ""
	f.redeemer.credentials.Signature = strings.Repeat("s", 16384)
	f.redeemer.credentials.SDKKey = strings.Repeat("k", 4096)
	f.redeemer.credentials.ZAK = ptrString(strings.Repeat("z", 8192))
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", path, `{}`), 200)
}

func TestLiveHTTPDependenciesHistoryAndCurrentDenials(t *testing.T) {
	for _, missing := range []string{"options", "repository", "typed repository", "identity", "service", "accounts"} {
		f := newLiveHTTPFixture(true)
		a := &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: scheduleOrigin}
		switch missing {
		case "options":
			f.options = nil
		case "repository":
			f.options.Repository = nil
		case "typed repository":
			var repo *liveHTTPRepo
			f.options.Repository = repo
		case "identity":
			a = nil
		case "service":
			a.Service = nil
		case "accounts":
			a.Accounts = nil
		}
		r := chi.NewRouter()
		f.options.mount(r, a)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/v1/live/permits/"+scheduleKey, nil))
		if w.Code != 404 {
			t.Fatal(missing, w.Code)
		}
	}
	f := newLiveHTTPFixture(true)
	f.options.Credentials = nil
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/live/permits/"+scheduleKey+"/redeem", `{}`), 503)
	for _, path := range []string{"/v1/classes/" + scheduleID + "/activity", "/v1/live/permits/" + scheduleKey} {
		f = newLiveHTTPFixture(true)
		f.repo.readErr = identity.ErrForbidden
		liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", path, ""), 403)
	}
	f = newLiveHTTPFixture(true)
	f.repo.historyErr = identity.ErrForbidden
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/teaching", `{"expected_revision":1,"action":"start","reason":"teaching"}`), 403)
	if !reflect.DeepEqual(f.repo.calls, []string{"history"}) {
		t.Fatal(f.repo.calls)
	}
	for _, bad := range []string{"00000000-0000-0000-0000-000000000000", "10000000-0000-4000-8000-00000000000A", "not-a-uuid"} {
		f = newLiveHTTPFixture(true)
		liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/classes/"+bad+"/activity", ""), 422)
		if len(f.repo.calls) != 0 {
			t.Fatal(f.repo.calls)
		}
	}
}

func TestLiveHTTPOperationVocabularyAndAssociation(t *testing.T) {
	for _, tc := range []struct{ kind, resource string }{
		{"host_change", "host"}, {"host_facts", "host"}, {"host_readiness", "host"}, {"schedule_change", "class"}, {"schedule_dispatch", "class"}, {"schedule_result", "class"}, {"teaching_change", "class"}, {"recording_alert", "class"}, {"permit_issue", "permit"}, {"permit_consume", "permit"}, {"registration_request", "registration"}, {"registration_dispatch", "registration"}, {"registration_result", "registration"}, {"removal_request", "participant"}, {"removal_evidence", "participant"}, {"webhook_apply", "webhook"},
	} {
		f := newLiveHTTPFixture(false)
		f.repo.op = testLiveOperation(tc.kind, tc.resource, scheduleID)
		out := liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/live/operations/"+scheduleKey, ""), 200)
		var op live.Operation
		json.Unmarshal(out["data"], &op)
		if op.Kind != tc.kind || *op.ResourceKind != tc.resource {
			t.Fatal(op)
		}
		f.repo.op.ResourceKind = ptrString("foreign")
		liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/live/operations/"+scheduleKey, ""), 503)
	}
	f := newLiveHTTPFixture(true)
	f.repo.op.Kind = "unknown"
	liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/live/operations/"+scheduleKey, ""), 503)
	f = newLiveHTTPFixture(true)
	f.repo.op.Status = "pending"
	f.repo.op.ResourceKind = nil
	f.repo.op.ResourceID = nil
	liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/live/operations/"+scheduleKey, ""), 200)
	f.repo.op.Status = "confirmed"
	liveHTTPResponse(t, liveHTTPRequest(f.router, "GET", "/v1/live/operations/"+scheduleKey, ""), 503)
}

func TestLiveHTTPMutationProofAndParentContext(t *testing.T) {
	for _, tc := range []struct{ path, body string }{
		{"/v1/classes/" + scheduleID + "/permits", `{"expected_revision":2,"purpose":"start"}`},
		{"/v1/live/permits/" + scheduleKey + "/redeem", `{}`},
		{"/v1/classes/" + scheduleID + "/teaching", `{"expected_revision":2,"action":"start","reason":"teaching"}`},
		{"/v1/classes/" + scheduleID + "/removals/" + scheduleOther + "/authorize", `{}`},
		{"/v1/classes/" + scheduleID + "/removals/" + scheduleOther + "/evidence", `{"expected_revision":2,"participant_id":"` + scheduleFourth + `","outcome":"sdk_failed"}`},
	} {
		for _, header := range []string{"Origin", "X-CSRF-Token"} {
			f := newLiveHTTPFixture(true)
			liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", tc.path, tc.body, func(r *http.Request) { r.Header.Del(header) }), 403)
			if len(f.repo.calls) != 0 || f.redeemer.calls != 0 {
				t.Fatal(tc.path, f.repo.calls)
			}
		}
	}
	for _, complete := range []bool{false, true} {
		f := newLiveHTTPFixture(true)
		f.accounts.account.ProfileComplete = complete
		f.accounts.account.EmailVerified = !complete
		liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/live/permits/"+scheduleKey+"/redeem", `{}`), 403)
		if f.redeemer.calls != 0 {
			t.Fatal("incomplete account redeemed")
		}
	}
	type requestMarker struct{}
	ctx := context.WithValue(context.Background(), requestMarker{}, "same-parent")
	f := newLiveHTTPFixture(true)
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/teaching", `{"expected_revision":2,"action":"start","reason":"teaching"}`, func(r *http.Request) { *r = *r.WithContext(ctx) }), 200)
	for _, seen := range f.repo.contexts {
		if seen.Value(requestMarker{}) != "same-parent" || seen != f.repo.contexts[0] {
			t.Fatal("request context replaced")
		}
	}
	f = newLiveHTTPFixture(true)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	liveHTTPResponse(t, liveHTTPRequest(f.router, "POST", "/v1/classes/"+scheduleID+"/teaching", `{}`, func(r *http.Request) { *r = *r.WithContext(canceled) }), 503)
	if len(f.repo.calls) != 0 {
		t.Fatal("work after request cancellation", f.repo.calls)
	}
}
