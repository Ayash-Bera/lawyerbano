package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/go-chi/chi/v5"
)

type assetRepoFixture struct {
	calls                                                                 []string
	id, key, after                                                        string
	limit                                                                 int
	input                                                                 any
	session                                                               identity.Session
	readErr, mutationErr, operationErr, grantErr, downloadErr, historyErr error
	onHistory                                                             func()
	operation                                                             finance.Operation
	document                                                              finance.Document
	documents                                                             finance.DocumentPage
	export                                                                finance.Export
	exports                                                               finance.ExportPage
	scopes                                                                finance.ExportScopes
	attempt                                                               finance.ExportAttempt
	grant                                                                 finance.DownloadGrant
	content                                                               finance.DownloadContent
}

func (f *assetRepoFixture) record(action string, s identity.Session, id, key string, in any) {
	f.calls = append(f.calls, action)
	f.session, f.id, f.key, f.input = s, id, key, in
}
func (f *assetRepoFixture) CheckHistory(context.Context) error {
	if f.onHistory != nil {
		f.onHistory()
	}
	return f.historyErr
}
func (f *assetRepoFixture) FinanceOperation(_ context.Context, s identity.Session, key string) (finance.Operation, error) {
	f.calls = append(f.calls, "operation")
	f.session = s
	if key != financeTestKey {
		return finance.Operation{}, checkout.ErrNotFound
	}
	return f.operation, f.operationErr
}
func (f *assetRepoFixture) Documents(_ context.Context, s identity.Session, id string, limit int, after string) (finance.DocumentPage, error) {
	f.record("documents", s, id, "", nil)
	f.limit, f.after = limit, after
	return f.documents, f.readErr
}
func (f *assetRepoFixture) StaffDocuments(_ context.Context, s identity.Session, limit int, after string) (finance.DocumentPage, error) {
	f.record("staff documents", s, "", "", nil)
	f.limit, f.after = limit, after
	return f.documents, f.readErr
}
func (f *assetRepoFixture) Document(_ context.Context, s identity.Session, id string) (finance.Document, error) {
	f.record("document", s, id, "", nil)
	return f.document, f.readErr
}
func (f *assetRepoFixture) RequestDocumentRender(_ context.Context, s identity.Session, id, key string, in finance.RevisionRequest) (finance.Operation, error) {
	f.record("render", s, id, key, in)
	return finance.Operation{OperationID: "stale-private-result"}, f.mutationErr
}
func (f *assetRepoFixture) ExportScopes(_ context.Context, s identity.Session) (finance.ExportScopes, error) {
	f.record("scopes", s, "", "", nil)
	return f.scopes, f.readErr
}
func (f *assetRepoFixture) CurrentExportAttempt(_ context.Context, s identity.Session, in finance.ExportRequest) (finance.ExportAttempt, error) {
	f.record("attempt", s, "", "", in)
	return f.attempt, f.readErr
}
func (f *assetRepoFixture) CreateExport(_ context.Context, s identity.Session, key string, in finance.ExportRequest) (finance.Operation, error) {
	f.record("create export", s, "", key, in)
	return finance.Operation{OperationID: "stale-private-result"}, f.mutationErr
}
func (f *assetRepoFixture) Exports(_ context.Context, s identity.Session, limit int, after string) (finance.ExportPage, error) {
	f.record("exports", s, "", "", nil)
	f.limit, f.after = limit, after
	return f.exports, f.readErr
}
func (f *assetRepoFixture) Export(_ context.Context, s identity.Session, id string) (finance.Export, error) {
	f.record("export", s, id, "", nil)
	return f.export, f.readErr
}
func (f *assetRepoFixture) CreateDocumentDownload(_ context.Context, s identity.Session, id, key string, in finance.RevisionRequest) (finance.DownloadGrant, error) {
	f.record("document grant", s, id, key, in)
	return f.grant, f.grantErr
}
func (f *assetRepoFixture) CreateExportDownload(_ context.Context, s identity.Session, id, key string) (finance.DownloadGrant, error) {
	f.record("export grant", s, id, key, nil)
	return f.grant, f.grantErr
}
func (f *assetRepoFixture) Download(_ context.Context, s identity.Session, id string) (finance.DownloadContent, error) {
	f.record("content", s, id, "", nil)
	return f.content, f.downloadErr
}

type assetHTTPFixture struct {
	*financeHTTPFixture
	repo    *assetRepoFixture
	options *FinanceAssetOptions
}

const assetExportBody = `{"dataset":"refunds","scope":{"kind":"batch","id":"00000000-0000-4000-8000-000000000002"},"from":"2027-01-01","to":"2027-02-01"}`
const assetAttemptPath = "/v1/finance/export-attempt?dataset=refunds&scope_kind=batch&scope_id=" + financeTestID + "&from=2027-01-01&to=2027-02-01"

func newAssetHTTPFixture() *assetHTTPFixture {
	f := &assetHTTPFixture{financeHTTPFixture: newFinanceHTTPFixture(), repo: &assetRepoFixture{}}
	id := financeTestID
	f.repo.operation = finance.Operation{OperationID: financeTestKey, Status: "confirmed", ResourceKind: "document", ResourceID: &id}
	f.repo.document = finance.Document{ID: id, OrderID: id, Status: "ready", Revision: 2, OperationStatus: "confirmed", AllowedActions: finance.DocumentActions{Download: true, Render: true}}
	f.repo.documents = finance.DocumentPage{Documents: []finance.Document{f.repo.document}}
	f.repo.export = finance.Export{ID: id, Status: "ready", OperationStatus: "confirmed", AllowedActions: finance.ExportActions{Download: true}}
	f.repo.exports = finance.ExportPage{Exports: []finance.Export{f.repo.export}}
	f.repo.scopes = finance.ExportScopes{Scopes: []finance.ExportScope{{Kind: "batch", ID: id}}, Datasets: []string{"payments", "refunds"}, MaxRows: 10000, MaxDays: 31}
	f.repo.attempt = finance.ExportAttempt{AllowedActions: finance.ExportAttemptActions{CreateNew: true}}
	f.repo.grant = finance.DownloadGrant{DownloadID: financeTestKey, ContentPath: "/v1/downloads/" + financeTestKey, ExpiresAt: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)}
	f.repo.content = finance.DownloadContent{Body: []byte("private artifact bytes"), MIME: "application/pdf", Filename: id + ".pdf"}
	f.options = &FinanceAssetOptions{Enabled: true, Repository: f.repo, Service: f.repo}
	r := chi.NewRouter()
	r.Use(requestID, recoverJSON(nil), cors([]string{financeTestOrigin}))
	f.options.mount(r, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin})
	f.router = r
	return f
}

func TestFinanceAssetsExactRoutesAndOwnedProjection(t *testing.T) {
	for _, tc := range []struct{ path, call, field string }{
		{"/v1/orders/" + financeTestID + "/documents", "documents", "documents"},
		{"/v1/documents/" + financeTestID, "document", "document"},
		{"/v1/staff/documents?limit=7&cursor=" + financeTestKey, "staff documents", "documents"},
		{"/v1/finance/export-scopes", "scopes", "scopes"},
		{assetAttemptPath, "attempt", "allowed_actions"},
		{"/v1/finance/exports?limit=7&cursor=" + financeTestKey, "exports", "exports"},
		{"/v1/finance/exports/" + financeTestID, "export", "export"},
	} {
		t.Run(tc.call, func(t *testing.T) {
			f := newAssetHTTPFixture()
			w := f.request("GET", tc.path, "")
			out := financeResponse(t, w, 200)
			var data map[string]json.RawMessage
			_ = json.Unmarshal(out["data"], &data)
			if data[tc.field] == nil || strings.Join(f.repo.calls, ",") != tc.call || f.repo.session.ID != "current-session" {
				t.Fatal(w.Body.String(), f.repo.calls)
			}
			if tc.call == "documents" && (f.repo.limit != 100 || f.repo.after != "" || data["next_cursor"] != nil) {
				t.Fatal("owned bounded documents", w.Body.String())
			}
			if (tc.call == "staff documents" || tc.call == "exports") && (f.repo.limit != 7 || f.repo.after != financeTestKey) {
				t.Fatal("pagination lost")
			}
			if tc.call == "attempt" {
				var want finance.ExportRequest
				_ = json.Unmarshal([]byte(assetExportBody), &want)
				if f.repo.input != want {
					t.Fatal("tuple changed", f.repo.input)
				}
			}
		})
	}
}

func TestFinanceAssetsMutationsReadOriginalCanonicalReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, path, body, kind, resource, role string
		status                                 int
	}{
		{"render", "/v1/staff/documents/" + financeTestID + "/render", `{"expected_revision":2}`, "document", financeTestID, "super_admin", 200},
		{"create export", "/v1/finance/exports", assetExportBody, "export", financeTestKey, "instructor", 201},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAssetHTTPFixture()
			f.accounts.account.Role = tc.role
			f.repo.operation.ResourceKind = tc.kind
			f.repo.operation.ResourceID = &tc.resource
			w := f.request("POST", tc.path, tc.body)
			out := financeResponse(t, w, tc.status)
			var op finance.Operation
			_ = json.Unmarshal(out["data"], &op)
			if op.OperationID != financeTestKey || op.ResourceKind != tc.kind || strings.Contains(w.Body.String(), "stale-private") || f.repo.key != financeTestKey || strings.Join(f.repo.calls, ",") != tc.name+",operation" {
				t.Fatal(w.Body.String(), f.repo.calls)
			}
		})
	}
}

func TestFinanceAssetsFinalReceiptDenialsAndPending(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{identity.ErrUnauthenticated, 401}, {identity.ErrForbidden, 403}, {checkout.ErrNotFound, 404}, {checkout.ErrRecovery, 503},
	} {
		f := newAssetHTTPFixture()
		f.repo.operationErr = tc.err
		w := f.request("POST", "/v1/staff/documents/"+financeTestID+"/render", `{"expected_revision":2}`)
		out := financeResponse(t, w, tc.status)
		if out["data"] != nil || strings.Contains(w.Body.String(), "stale-private") || strings.Join(f.repo.calls, ",") != "render,operation" {
			t.Fatal(w.Body.String(), f.repo.calls)
		}
	}
	for _, state := range []string{"pending", "confirmed"} {
		f := newAssetHTTPFixture()
		f.repo.operation.Status = state
		f.repo.mutationErr = checkout.ErrPending
		w := f.request("POST", "/v1/staff/documents/"+financeTestID+"/render", `{"expected_revision":2}`)
		out := financeResponse(t, w, 202)
		var op finance.Operation
		_ = json.Unmarshal(out["data"], &op)
		if op.Status != state || strings.Join(f.repo.calls, ",") != "render,operation" {
			t.Fatal(w.Body.String(), f.repo.calls)
		}
	}
}

func TestFinanceAssetsScopedInstructorAndExpiredLearningHistory(t *testing.T) {
	f := newAssetHTTPFixture()
	f.accounts.account.Role = "instructor"
	for _, path := range []string{"/v1/orders/" + financeTestID + "/documents", "/v1/documents/" + financeTestID, "/v1/finance/export-scopes", assetAttemptPath, "/v1/finance/exports", "/v1/finance/exports/" + financeTestID} {
		financeResponse(t, f.request("GET", path, ""), 200)
	}
	f.repo.calls = nil
	financeResponse(t, f.request("GET", "/v1/staff/documents", ""), 403)
	financeResponse(t, f.request("POST", "/v1/staff/documents/"+financeTestID+"/render", `{"expected_revision":2}`), 403)
	if len(f.repo.calls) != 0 {
		t.Fatal("instructor reached platform document controls")
	}
	f.accounts.account.Role = "admin"
	financeResponse(t, f.request("POST", "/v1/staff/documents/"+financeTestID+"/render", `{"expected_revision":2}`), 403)
	if len(f.repo.calls) != 0 {
		t.Fatal("admin reached render")
	}
	f.accounts.account.Role = "student"
	f.accounts.account.ProfileComplete = false
	f.accounts.account.EmailVerified = false
	financeResponse(t, f.request("GET", "/v1/orders/"+financeTestID+"/documents", ""), 200)
}

func TestFinanceAssetsDisabledAndRecoveryHold(t *testing.T) {
	for _, hold := range []string{"disabled", "history"} {
		for _, path := range []string{"/v1/orders/" + financeTestID + "/documents", "/v1/documents/" + financeTestID, "/v1/staff/documents", "/v1/finance/export-scopes", assetAttemptPath, "/v1/finance/exports", "/v1/finance/exports/" + financeTestID} {
			f := newAssetHTTPFixture()
			if hold == "disabled" {
				f.options.Enabled = false
			} else {
				f.repo.historyErr = checkout.ErrRecovery
			}
			w := f.request("GET", path, "")
			financeResponse(t, w, 200)
			if strings.Contains(w.Body.String(), `:true`) {
				t.Fatal("held authority exposed", path, w.Body.String())
			}
			if path == "/v1/finance/export-scopes" && strings.Contains(w.Body.String(), `"kind":"batch"`) {
				t.Fatal("held creation scope exposed")
			}
		}
		for _, tc := range []struct{ path, body string }{
			{"/v1/staff/documents/" + financeTestID + "/render", `{"expected_revision":2}`},
			{"/v1/finance/exports", assetExportBody},
			{"/v1/documents/" + financeTestID + "/download", `{"expected_revision":2}`},
			{"/v1/finance/exports/" + financeTestID + "/download", `{}`},
		} {
			f := newAssetHTTPFixture()
			if hold == "disabled" {
				f.options.Enabled = false
			} else {
				f.repo.historyErr = checkout.ErrRecovery
			}
			financeResponse(t, f.request("POST", tc.path, tc.body), 503)
			if len(f.repo.calls) != 0 {
				t.Fatal("held mutation dispatched")
			}
		}
	}
	f := newAssetHTTPFixture()
	f.options.Enabled = false
	financeResponse(t, f.request("GET", "/v1/downloads/"+financeTestKey, ""), 503)
	if len(f.repo.calls) != 0 {
		t.Fatal("disabled content dispatched")
	}
}

func TestFinanceAssetsGrantsKeepOriginalKeyAndServerExpiry(t *testing.T) {
	for _, tc := range []struct{ path, body, call string }{
		{"/v1/documents/" + financeTestID + "/download", `{"expected_revision":2}`, "document grant"},
		{"/v1/finance/exports/" + financeTestID + "/download", `{}`, "export grant"},
	} {
		f := newAssetHTTPFixture()
		f.accounts.account.Role = "instructor"
		for range 2 {
			w := f.request("POST", tc.path, tc.body)
			out := financeResponse(t, w, 200)
			var grant finance.DownloadGrant
			_ = json.Unmarshal(out["data"], &grant)
			if grant != f.repo.grant || f.repo.id != financeTestID || f.repo.key != financeTestKey {
				t.Fatal("grant changed", w.Body.String())
			}
		}
		if strings.Join(f.repo.calls, ",") != tc.call+","+tc.call {
			t.Fatal("grant automatically retried", f.repo.calls)
		}
	}
}

func TestFinanceAssetsGrantFailuresNeverReturnOldGrantOr410(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{checkout.ErrPending, 503, "recovery_unavailable"}, {finance.ErrDownloadExpired, 503, "finance_unavailable"},
		{fmt.Errorf("grant: %w", finance.ErrDownloadExpired), 503, "finance_unavailable"},
		{identity.ErrUnauthenticated, 401, "authentication_required"}, {identity.ErrForbidden, 403, "forbidden"}, {checkout.ErrNotFound, 404, "not_found"}, {errors.New("private storage detail"), 503, "finance_unavailable"},
	} {
		f := newAssetHTTPFixture()
		f.repo.grantErr = tc.err
		w := f.request("POST", "/v1/documents/"+financeTestID+"/download", `{"expected_revision":2}`)
		out := financeResponse(t, w, tc.status)
		var problem struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(out["error"], &problem)
		if out["data"] != nil || problem.Code != tc.code || strings.Contains(w.Body.String(), "private storage") || strings.Join(f.repo.calls, ",") != "document grant" {
			t.Fatal(w.Body.String(), f.repo.calls)
		}
	}
}

func TestFinanceAssetsContentErrorsNeverLeakBytes(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{finance.ErrDownloadExpired, 410, "download_expired"}, {identity.ErrUnauthenticated, 401, "authentication_required"}, {identity.ErrForbidden, 403, "forbidden"}, {checkout.ErrNotFound, 404, "not_found"}, {checkout.ErrRecovery, 503, "recovery_unavailable"},
		{fmt.Errorf("content: %w", finance.ErrDownloadExpired), 410, "download_expired"},
		{errors.Join(finance.ErrDownloadExpired, fmt.Errorf("grant: %w", finance.ErrDownloadExpired)), 410, "download_expired"},
	} {
		f := newAssetHTTPFixture()
		f.repo.downloadErr = tc.err
		w := f.request("GET", "/v1/downloads/"+financeTestKey, "")
		out := financeResponse(t, w, tc.status)
		var problem struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(out["error"], &problem)
		if problem.Code != tc.code || strings.Contains(w.Body.String(), "private artifact") || w.Header().Get("Content-Disposition") != "" || w.Header().Get("Content-Type") != "application/json" || strings.Join(f.repo.calls, ",") != "content" {
			t.Fatal(w.Header(), w.Body.String(), f.repo.calls)
		}
	}
}

func TestFinanceAssetsContentIsPrivateAttachment(t *testing.T) {
	for _, tc := range []struct{ mime, extension string }{{"application/pdf", ".pdf"}, {"text/csv", ".csv"}} {
		f := newAssetHTTPFixture()
		f.repo.content.MIME = tc.mime
		f.repo.content.Filename = financeTestID + tc.extension
		w := f.request("GET", "/v1/downloads/"+financeTestKey, "")
		if w.Code != 200 || w.Body.String() != string(f.repo.content.Body) || w.Header().Get("Content-Type") != tc.mime || w.Header().Get("Cache-Control") != "private, no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Content-Disposition") != `attachment; filename="`+f.repo.content.Filename+`"` || w.Header().Get("Location") != "" || f.repo.id != financeTestKey {
			t.Fatal(w.Code, w.Header(), w.Body.String())
		}
	}
}

func TestFinanceAssetsStrictMutationInputAndProof(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		status           int
		change           func(*assetHTTPFixture, *http.Request)
	}{
		{"origin", "/v1/finance/exports", assetExportBody, 403, func(_ *assetHTTPFixture, r *http.Request) { r.Header.Set("Origin", "https://foreign.test") }},
		{"csrf", "/v1/finance/exports", assetExportBody, 403, func(_ *assetHTTPFixture, r *http.Request) { r.Header.Del("X-CSRF-Token") }},
		{"session", "/v1/finance/exports", assetExportBody, 401, func(f *assetHTTPFixture, _ *http.Request) { f.auth.err = identity.ErrSessionStale }},
		{"key", "/v1/finance/exports", assetExportBody, 422, func(_ *assetHTTPFixture, r *http.Request) {
			r.Header.Set("Idempotency-Key", "urn:uuid:"+financeTestKey)
		}},
		{"null export", "/v1/finance/exports", `null`, 422, nil},
		{"unknown field", "/v1/finance/exports", strings.TrimSuffix(assetExportBody, "}") + `,"user_id":"other"}`, 422, nil},
		{"unknown scope field", "/v1/finance/exports", strings.Replace(assetExportBody, `"kind":"batch"`, `"kind":"batch","owner":"other"`, 1), 422, nil},
		{"overlong range", "/v1/finance/exports", strings.Replace(assetExportBody, "2027-02-01", "2027-02-02", 1), 422, nil},
		{"invalid date", "/v1/finance/exports", strings.Replace(assetExportBody, "2027-01-01", "2027-02-30", 1), 422, nil},
		{"unknown dataset", "/v1/finance/exports", strings.Replace(assetExportBody, `"refunds"`, `"contacts"`, 1), 422, nil},
		{"wrong platform id", "/v1/finance/exports", strings.Replace(assetExportBody, `"batch"`, `"platform"`, 1), 422, nil},
		{"nul scope", "/v1/finance/exports", strings.Replace(assetExportBody, financeTestID, `\u0000`, 1), 422, nil},
		{"trailing body", "/v1/finance/exports", assetExportBody + ` {}`, 422, nil},
		{"oversize", "/v1/finance/exports", strings.Repeat(" ", 17<<10) + assetExportBody, 413, nil},
		{"media", "/v1/finance/exports", assetExportBody, 415, func(_ *assetHTTPFixture, r *http.Request) { r.Header.Set("Content-Type", "text/plain") }},
		{"missing revision", "/v1/documents/" + financeTestID + "/download", `{}`, 422, nil},
		{"bad revision", "/v1/staff/documents/" + financeTestID + "/render", `{"expected_revision":9223372036854775808}`, 422, nil},
		{"null empty body", "/v1/finance/exports/" + financeTestID + "/download", `null`, 422, nil},
		{"array empty body", "/v1/finance/exports/" + financeTestID + "/download", `[]`, 422, nil},
		{"unknown empty body", "/v1/finance/exports/" + financeTestID + "/download", `{"expires_at":"2030-01-01"}`, 422, nil},
		{"unknown revision field", "/v1/documents/" + financeTestID + "/download", `{"expected_revision":2,"grant_id":"other"}`, 422, nil},
		{"incomplete render", "/v1/staff/documents/" + financeTestID + "/render", `{"expected_revision":2}`, 403, func(f *assetHTTPFixture, _ *http.Request) { f.accounts.account.ProfileComplete = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAssetHTTPFixture()
			w := f.request("POST", tc.path, tc.body, func(r *http.Request) {
				if tc.change != nil {
					tc.change(f, r)
				}
			})
			financeResponse(t, w, tc.status)
			if len(f.repo.calls) != 0 {
				t.Fatal("invalid input dispatched", f.repo.calls)
			}
		})
	}
}

func TestFinanceAssetsMalformedGrantFailsClosed(t *testing.T) {
	for _, change := range []func(*finance.DownloadGrant){
		func(v *finance.DownloadGrant) { v.DownloadID = financeTestID },
		func(v *finance.DownloadGrant) { v.ContentPath = "https://foreign.test/file.pdf" },
		func(v *finance.DownloadGrant) { v.ContentPath += "?token=private" },
		func(v *finance.DownloadGrant) { v.ExpiresAt = time.Time{} },
		func(v *finance.DownloadGrant) { v.ExpiresAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) },
	} {
		f := newAssetHTTPFixture()
		change(&f.repo.grant)
		w := f.request("POST", "/v1/finance/exports/"+financeTestID+"/download", `{}`)
		out := financeResponse(t, w, 503)
		if out["data"] != nil || strings.Join(f.repo.calls, ",") != "export grant" {
			t.Fatal(w.Body.String(), f.repo.calls)
		}
	}
}

func TestFinanceAssetsMalformedContentFailsBeforeHeadersOrBytes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*finance.DownloadContent)
	}{
		{"html", func(v *finance.DownloadContent) { v.MIME = "text/html" }},
		{"csv filename for pdf", func(v *finance.DownloadContent) { v.Filename = financeTestID + ".csv" }},
		{"path traversal", func(v *finance.DownloadContent) { v.Filename = "../" + v.Filename }},
		{"header injection", func(v *finance.DownloadContent) { v.Filename = "file\r\nX-Private: value.pdf" }},
		{"noncanonical", func(v *finance.DownloadContent) { v.Filename = "urn:uuid:" + v.Filename }},
		{"empty", func(v *finance.DownloadContent) { v.Body = nil }},
		{"pdf limit", func(v *finance.DownloadContent) { v.Body = make([]byte, (10<<20)+1) }},
		{"csv limit", func(v *finance.DownloadContent) {
			v.MIME = "text/csv"
			v.Filename = financeTestID + ".csv"
			v.Body = make([]byte, finance.ExportMaxBytes+1)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAssetHTTPFixture()
			tc.change(&f.repo.content)
			w := f.request("GET", "/v1/downloads/"+financeTestKey, "")
			out := financeResponse(t, w, 503)
			if out["data"] != nil || w.Header().Get("Content-Disposition") != "" || strings.Contains(w.Body.String(), "private artifact") {
				t.Fatal(w.Header(), w.Body.String())
			}
		})
	}
}

func TestFinanceAssetsAuthorizationErrorsCannotBecomeExpiry(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{identity.ErrSessionStale, 401}, {identity.ErrForbidden, 403}, {checkout.ErrNotFound, 404}, {checkout.ErrRecovery, 503},
		{finance.ErrArtifactUnavailable, 503}, {finance.ErrArtifactConflict, 503}, {checkout.ErrConflict, 409},
	} {
		f := newAssetHTTPFixture()
		f.repo.downloadErr = errors.Join(finance.ErrDownloadExpired, tc.err)
		w := f.request("GET", "/v1/downloads/"+financeTestKey, "")
		financeResponse(t, w, tc.status)
		if strings.Contains(w.Body.String(), `"download_expired"`) || strings.Contains(w.Body.String(), "private artifact") {
			t.Fatal(w.Body.String())
		}
	}
}

func TestFinanceAssetsMixedExpiryIsUnresolved(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"unknown", errors.New("private storage detail")},
		{"unavailable", checkout.ErrUnavailable},
		{"canceled", context.Canceled},
		{"deadline", context.DeadlineExceeded},
		{"nested unknown", fmt.Errorf("storage: %w", errors.Join(finance.ErrDownloadExpired, errors.New("private storage detail")))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAssetHTTPFixture()
			f.repo.downloadErr = fmt.Errorf("content: %w", errors.Join(finance.ErrDownloadExpired, tc.err))
			w := f.request("GET", "/v1/downloads/"+financeTestKey, "")
			out := financeResponse(t, w, 503)
			var problem struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(out["error"], &problem)
			if out["data"] != nil || problem.Code != "finance_unavailable" || strings.Contains(w.Body.String(), "private") || w.Header().Get("Content-Disposition") != "" || w.Header().Get("Content-Type") != "application/json" || strings.Join(f.repo.calls, ",") != "content" {
				t.Fatal(w.Header(), w.Body.String(), f.repo.calls)
			}
		})
	}
}

func TestFinanceAssetsOriginalOperationAndTupleRecovery(t *testing.T) {
	f := newAssetHTTPFixture()
	f.repo.operation.ResourceKind = "export"
	f.repo.operation.Status = "pending"
	id := financeTestKey
	f.repo.operation.ResourceID = &id
	f.repo.attempt = finance.ExportAttempt{Attempt: &f.repo.operation, AllowedActions: finance.ExportAttemptActions{CreateNew: false}}
	w := f.request("GET", assetAttemptPath, "")
	out := financeResponse(t, w, 200)
	var attempt finance.ExportAttempt
	_ = json.Unmarshal(out["data"], &attempt)
	if attempt.Attempt == nil || attempt.Attempt.OperationID != financeTestKey || attempt.AllowedActions.CreateNew || strings.Join(f.repo.calls, ",") != "attempt" {
		t.Fatal(w.Body.String(), f.repo.calls)
	}
	f.repo.calls = nil
	f.repo.readErr = checkout.ErrRecovery
	out = financeResponse(t, f.request("GET", assetAttemptPath, ""), 503)
	if out["data"] != nil || strings.Join(f.repo.calls, ",") != "attempt" {
		t.Fatal("inconclusive lookup replaced receipt")
	}
	f.repo.readErr = nil
	f.repo.operation.Status = "rejected"
	code := "operation_aborted"
	f.repo.operation.ErrorCode = &code
	f.repo.attempt.AllowedActions.CreateNew = true
	out = financeResponse(t, f.request("GET", assetAttemptPath, ""), 200)
	_ = json.Unmarshal(out["data"], &attempt)
	if attempt.Attempt.Status != "rejected" || !attempt.AllowedActions.CreateNew {
		t.Fatal("terminal lookup lost explicit permission")
	}
	for _, change := range []func(*finance.Operation){
		func(v *finance.Operation) { v.OperationID = financeTestID },
		func(v *finance.Operation) { v.ResourceKind = "refund" },
		func(v *finance.Operation) { other := financeTestKey; v.ResourceID = &other },
		func(v *finance.Operation) { v.Status = "saved" },
	} {
		f := newAssetHTTPFixture()
		change(&f.repo.operation)
		w := f.request("POST", "/v1/staff/documents/"+financeTestID+"/render", `{"expected_revision":2}`)
		out := financeResponse(t, w, 503)
		if out["data"] != nil || strings.Join(f.repo.calls, ",") != "render,operation" {
			t.Fatal(w.Body.String(), f.repo.calls)
		}
	}
}

func TestFinanceAssetsReadAuthorityAndMissingDownloader(t *testing.T) {
	for _, path := range []string{"/v1/documents/" + financeTestID, "/v1/orders/" + financeTestID + "/documents", "/v1/finance/export-scopes", assetAttemptPath, "/v1/finance/exports", "/v1/finance/exports/" + financeTestID} {
		f := newAssetHTTPFixture()
		f.repo.readErr = identity.ErrForbidden
		out := financeResponse(t, f.request("GET", path, ""), 403)
		if out["data"] != nil {
			t.Fatal("denial exposed metadata")
		}
	}
	f := newAssetHTTPFixture()
	f.options.Service = nil
	for _, path := range []string{"/v1/documents/" + financeTestID, "/v1/finance/exports/" + financeTestID} {
		w := f.request("GET", path, "")
		financeResponse(t, w, 200)
		if strings.Contains(w.Body.String(), `"download":true`) {
			t.Fatal("missing service allowed download")
		}
	}
	f.repo.calls = nil
	financeResponse(t, f.request("GET", "/v1/downloads/"+financeTestKey, ""), 503)
	financeResponse(t, f.request("POST", "/v1/documents/"+financeTestID+"/download", `{"expected_revision":2}`), 503)
	financeResponse(t, f.request("POST", "/v1/finance/exports/"+financeTestID+"/download", `{}`), 503)
	if len(f.repo.calls) != 0 {
		t.Fatal("unavailable downloader invoked", f.repo.calls)
	}
}

func TestFinanceAssetsReadAuthorityFollowsBlockedHistory(t *testing.T) {
	for _, path := range []string{"/v1/orders/" + financeTestID + "/documents", "/v1/documents/" + financeTestID, "/v1/staff/documents", "/v1/finance/export-scopes", assetAttemptPath, "/v1/finance/exports", "/v1/finance/exports/" + financeTestID} {
		t.Run(path, func(t *testing.T) {
			f := newAssetHTTPFixture()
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
