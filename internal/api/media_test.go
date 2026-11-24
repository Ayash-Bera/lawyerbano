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

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/go-chi/chi/v5"
)

const mediaTestBatch = "00000000-0000-4000-8000-000000000003"
const mediaTestPart = "00000000-0000-4000-8000-000000000004"
const mediaTestPlayerOrigin = "https://customer-example.cloudflarestream.com"

type mediaRepositoryFixture struct {
	media.Repository
	page               media.Page
	staff              media.StaffPage
	operation          live.Operation
	readErr, changeErr error
	calls              []string
	session            identity.Session
	filter             media.Filter
	id, key            string
	change             media.ChangeRequest
	afterRead          func()
}

func (f *mediaRepositoryFixture) called(name string, s identity.Session) {
	f.calls = append(f.calls, name)
	f.session = s
	if f.afterRead != nil {
		f.afterRead()
	}
}
func (f *mediaRepositoryFixture) List(_ context.Context, s identity.Session, in media.Filter) (media.Page, error) {
	f.called("list", s)
	f.filter = in
	return f.page, f.readErr
}
func (f *mediaRepositoryFixture) Get(_ context.Context, s identity.Session, id string) (media.Recording, error) {
	f.called("get", s)
	f.id = id
	return f.page.Recordings[0], f.readErr
}
func (f *mediaRepositoryFixture) StaffList(_ context.Context, s identity.Session, in media.Filter) (media.StaffPage, error) {
	f.called("staff_list", s)
	f.filter = in
	return f.staff, f.readErr
}
func (f *mediaRepositoryFixture) StaffGet(_ context.Context, s identity.Session, id string) (media.StaffRecording, error) {
	f.called("staff_get", s)
	f.id = id
	return f.staff.Recordings[0], f.readErr
}
func (f *mediaRepositoryFixture) Change(_ context.Context, s identity.Session, id, key string, in media.ChangeRequest) (live.Operation, error) {
	f.called("change", s)
	f.id, f.key, f.change = id, key, in
	return live.Operation{OperationID: "unconfirmed-direct-return"}, f.changeErr
}
func (f *mediaRepositoryFixture) Operation(_ context.Context, s identity.Session, key string) (live.Operation, error) {
	f.called("operation", s)
	f.key = key
	return f.operation, f.readErr
}

type mediaPlaybackFixture struct {
	grant   media.PlaybackGrant
	err     error
	calls   int
	session identity.Session
	id      string
	request media.PlaybackRequest
	after   func()
}

func (f *mediaPlaybackFixture) Grant(_ context.Context, s identity.Session, id string, in media.PlaybackRequest) (media.PlaybackGrant, error) {
	f.calls++
	f.session, f.id, f.request = s, id, in
	if f.after != nil {
		f.after()
	}
	return f.grant, f.err
}

type mediaHTTPFixture struct {
	repo     *mediaRepositoryFixture
	player   *mediaPlaybackFixture
	options  MediaOptions
	auth     *authFixture
	accounts *accountsFixture
}

func newMediaHTTPFixture() *mediaHTTPFixture {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	expires := now.Add(time.Hour)
	row := media.Recording{ID: financeTestID, ClassID: financeTestKey, BatchID: mediaTestBatch, Revision: 2, Title: "Class recording", State: media.Ready,
		Visible: true, ExpiresAt: &expires, ServerNow: now, AllowedActions: media.Actions{Play: true},
		Parts: []media.Part{{ID: mediaTestPart, Generation: 3, State: media.Ready, AllowedActions: media.PartActions{Play: true}}}}
	staffRow := media.StaffRecording{Recording: row, SourceStatus: "verified", RecoveryStatus: "clear"}
	staffRow.ExpiresAt = nil
	staffRow.AllowedActions = media.Actions{Retry: true, Recover: true, SetVisibility: true, Remove: true}
	resource, id := media.OperationResource, financeTestID
	f := &mediaHTTPFixture{
		repo: &mediaRepositoryFixture{page: media.Page{Recordings: []media.Recording{row}, ServerNow: now}, staff: media.StaffPage{Recordings: []media.StaffRecording{staffRow}, ServerNow: now},
			operation: live.Operation{OperationID: financeTestKey, Kind: media.OperationVisibility, Status: "confirmed", ResourceKind: &resource, ResourceID: &id}},
		player: &mediaPlaybackFixture{grant: media.PlaybackGrant{RecordingID: financeTestID, PartID: mediaTestPart, RecordingRevision: 2, Generation: 3,
			PlayerURL: mediaTestPlayerOrigin + "/e30.e30.YQ/iframe", IssuedAt: now, ServerNow: now, ExpiresAt: now.Add(15 * time.Minute), RenewAfter: now.Add(14 * time.Minute)}},
		auth:     &authFixture{session: identity.Session{ID: financeTestKey, CSRFToken: "csrf", Generation: 1}},
		accounts: &accountsFixture{account: models.Account{ID: financeTestID, Role: "super_admin", EmailVerified: true, ProfileComplete: true}},
	}
	f.options = MediaOptions{Repository: f.repo, Playback: f.player, PlaybackAvailable: true, ChangesAvailable: true, CustomerOrigin: mediaTestPlayerOrigin}
	return f
}

func (f *mediaHTTPFixture) request(method, path, body string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Use(requestID, recoverJSON(nil))
	MountMedia(router, &IdentityOptions{Service: f.auth, Accounts: f.accounts, FrontendOrigin: financeTestOrigin}, &f.options)
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", financeTestOrigin)
	r.Header.Set("X-CSRF-Token", "csrf")
	r.Header.Set("Idempotency-Key", financeTestKey)
	r.AddCookie(&http.Cookie{Name: "lb_session", Value: "test-only"})
	for _, change := range mutate {
		change(r)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	return w
}

func mediaResponse[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var envelope struct {
		Data T `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Data
}

func TestMediaMetadataIndependentOfDisabledEffects(t *testing.T) {
	f := newMediaHTTPFixture()
	f.options.PlaybackAvailable, f.options.ChangesAvailable = false, false
	f.accounts.account.Role = "student"
	w := f.request("GET", "/v1/batches/"+mediaTestBatch+"/recordings?limit=10", "")
	page := mediaResponse[media.Page](t, w)
	if w.Code != 200 || w.Header().Get("Cache-Control") != "private, no-store" || len(page.Recordings) != 1 || page.Recordings[0].AllowedActions.Play || page.Recordings[0].Parts[0].AllowedActions.Play || f.repo.filter.BatchID != mediaTestBatch || f.repo.filter.Limit != 10 || f.repo.session.ID != f.auth.session.ID {
		t.Fatal("metadata did not preserve current scope with playback unavailable")
	}
	if !f.repo.page.Recordings[0].Parts[0].AllowedActions.Play {
		t.Fatal("response masking mutated repository state")
	}
	f.repo.page.Recordings = nil
	w = f.request("GET", "/v1/batches/"+mediaTestBatch+"/recordings", "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"recordings":[]`) {
		t.Fatal("empty inventory was not explicit")
	}
	f.options.Repository = (*mediaRepositoryFixture)(nil)
	if w = f.request("GET", "/v1/recordings/"+financeTestID, ""); w.Code != 503 || w.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatal("missing repository did not refuse privately")
	}
}

func TestMediaStrictFiltersRejectBeforeRepository(t *testing.T) {
	for _, query := range []string{"limit=0", "limit=101", "limit=01", "limit=+1", "limit=1&limit=2", "cursor=", "cursor=%00", "cursor=%FF", "cursor=%ZZ", "limit=1;other=2", "hidden=true", "batch_id=" + mediaTestBatch, "class_id=" + financeTestID} {
		t.Run(query, func(t *testing.T) {
			f := newMediaHTTPFixture()
			w := f.request("GET", "/v1/batches/"+mediaTestBatch+"/recordings?"+query, "")
			if w.Code != 422 || len(f.repo.calls) != 0 {
				t.Fatalf("invalid query reached repository: %d", w.Code)
			}
		})
	}
	f := newMediaHTTPFixture()
	w := f.request("GET", "/v1/staff/recordings?batch_id="+mediaTestBatch+"&class_id="+financeTestKey+"&cursor=original", "")
	if w.Code != 200 || f.repo.filter.ClassID != financeTestKey || f.repo.filter.Cursor != "original" {
		t.Fatal("staff filters were not retained")
	}
}

func TestMediaReadsRejectForeignOrStaleScope(t *testing.T) {
	for _, kind := range []string{"batch", "id", "hidden", "expired", "duplicate", "cursor", "canceled"} {
		t.Run(kind, func(t *testing.T) {
			f := newMediaHTTPFixture()
			path := "/v1/batches/" + mediaTestBatch + "/recordings"
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch kind {
			case "batch":
				f.repo.page.Recordings[0].BatchID = financeTestKey
			case "id":
				path = "/v1/recordings/" + mediaTestPart
			case "hidden":
				f.repo.page.Recordings[0].Visible = false
			case "expired":
				f.repo.page.Recordings[0].ExpiresAt = &f.repo.page.ServerNow
			case "duplicate":
				f.repo.page.Recordings = append(f.repo.page.Recordings, f.repo.page.Recordings[0])
			case "cursor":
				cursor := "same"
				f.repo.page.NextCursor = &cursor
				path += "?cursor=same"
			case "canceled":
				f.repo.afterRead = cancel
			}
			w := f.request("GET", path, "", func(r *http.Request) { *r = *r.WithContext(ctx) })
			if w.Code != 503 || strings.Contains(w.Body.String(), "Class recording") {
				t.Fatalf("invalid scope escaped: %d", w.Code)
			}
		})
	}
}

const mediaVisibilityBody = `{"action":"visibility","expected_revision":2,"reason":"Staff request","visible":false}`
const mediaPlaybackBody = `{"expected_revision":2,"part_id":"00000000-0000-4000-8000-000000000004","expected_generation":3}`

func TestMediaStaffRoleAndMutationBoundaries(t *testing.T) {
	for _, role := range []string{"student", "instructor", "admin", "super_admin"} {
		t.Run(role, func(t *testing.T) {
			f := newMediaHTTPFixture()
			f.accounts.account.Role = role
			w := f.request("GET", "/v1/staff/recordings/"+financeTestID, "")
			if role == "student" {
				if w.Code != 403 || len(f.repo.calls) != 0 {
					t.Fatal("student reached staff repository")
				}
			} else {
				row := mediaResponse[media.StaffRecording](t, w)
				if w.Code != 200 || row.AllowedActions.Play || row.Parts[0].AllowedActions.Play || row.AllowedActions.SetVisibility != (role == "super_admin") {
					t.Fatal("staff actions do not match role")
				}
			}
			f.repo.calls = nil
			w = f.request("POST", "/v1/staff/recordings/"+financeTestID+"/visibility", mediaVisibilityBody)
			if role != "super_admin" {
				if w.Code != 403 || len(f.repo.calls) != 0 {
					t.Fatal("non-manager reached mutation")
				}
			} else if w.Code != 200 || strings.Join(f.repo.calls, ",") != "change,operation" {
				t.Fatal("manager did not reload receipt")
			}
		})
	}
	for _, header := range []string{"Origin", "X-CSRF-Token", "Idempotency-Key"} {
		f := newMediaHTTPFixture()
		w := f.request("POST", "/v1/staff/recordings/"+financeTestID+"/visibility", mediaVisibilityBody, func(r *http.Request) { r.Header.Del(header) })
		if w.Code < 400 || len(f.repo.calls) != 0 {
			t.Fatal("missing mutation header reached repository")
		}
	}
}

func TestMediaStrictActionBodies(t *testing.T) {
	cases := []struct{ action, body string }{
		{"visibility", strings.Replace(mediaVisibilityBody, `"visible":false`, `"visible":false,"visible":true`, 1)},
		{"visibility", strings.Replace(mediaVisibilityBody, `"visible":false`, `"Visible":false`, 1)},
		{"visibility", strings.Replace(mediaVisibilityBody, `,"visible":false`, "", 1)},
		{"visibility", strings.Replace(mediaVisibilityBody, `"visible":false`, `"visible":null`, 1)},
		{"visibility", strings.Replace(mediaVisibilityBody, `"expected_revision":2`, `"expected_revision":9007199254740992`, 1)},
		{"retry", `{"action":"recover","expected_revision":2,"reason":"Staff request"}`},
		{"retry", `{"action":"retry","expected_revision":2,"reason":"Staff request","visible":null}`},
		{"retry", `{"action":"retry","expected_revision":2,"reason":"Staff request","remedy_reference":null}`},
		{"remove", `{"action":"remove","expected_revision":2,"reason":"Staff request","remedy_reference":"https://private.example"}`},
		{"visibility", mediaVisibilityBody + `{}`},
	}
	for _, tc := range cases {
		t.Run(tc.body, func(t *testing.T) {
			f := newMediaHTTPFixture()
			w := f.request("POST", "/v1/staff/recordings/"+financeTestID+"/"+tc.action, tc.body)
			if w.Code != 422 || len(f.repo.calls) != 0 {
				t.Fatalf("invalid body reached mutation: %d", w.Code)
			}
		})
	}
}

func TestMediaAllStaffActionsRetainReasonHeadAndOriginalKey(t *testing.T) {
	for _, action := range []string{"visibility", "retry", "recover", "remove"} {
		t.Run(action, func(t *testing.T) {
			f := newMediaHTTPFixture()
			body := `{"action":"` + action + `","expected_revision":2,"reason":"Staff request"`
			if action == "visibility" {
				body += `,"visible":false`
			}
			if action == "remove" {
				body += `,"remedy_reference":"case-123","replacement_id":null`
			}
			body += `}`
			f.repo.operation.Kind, _ = media.OperationKind(action)
			w := f.request("POST", "/v1/staff/recordings/"+financeTestID+"/"+action, body)
			if w.Code != 200 || f.repo.change.Action != action || f.repo.change.ExpectedRevision != 2 || f.repo.change.Reason != "Staff request" || f.repo.key != financeTestKey {
				t.Fatalf("action lost original intent: %d", w.Code)
			}
			if action == "remove" && (f.repo.change.RemedyReference == nil || *f.repo.change.RemedyReference != "case-123" || strings.Contains(w.Body.String(), `"status":"removed"`)) {
				t.Fatal("removal request lost remedy or claimed deletion")
			}
		})
	}
	for _, header := range []string{"Origin", "Content-Type", "X-CSRF-Token", "Idempotency-Key"} {
		f := newMediaHTTPFixture()
		w := f.request("POST", "/v1/staff/recordings/"+financeTestID+"/visibility", mediaVisibilityBody, func(r *http.Request) { r.Header.Add(header, r.Header.Get(header)) })
		if w.Code != 422 || len(f.repo.calls) != 0 {
			t.Fatal("duplicate security header reached mutation")
		}
	}
}

func TestMediaStaffStatusDoesNotExposeProviderValues(t *testing.T) {
	for _, field := range []string{"source", "recovery", "blocker", "remedy", "replacement"} {
		for _, suffix := range []string{"", "/" + financeTestID} {
			f := newMediaHTTPFixture()
			row := &f.repo.staff.Recordings[0]
			value := "https://private.example/token"
			switch field {
			case "source":
				row.SourceStatus = value
			case "recovery":
				row.RecoveryStatus = value
			case "blocker":
				row.BlockerCode = &value
			case "remedy":
				row.RemedyReference = &value
			case "replacement":
				row.ReplacementID = &row.ID
			}
			w := f.request("GET", "/v1/staff/recordings"+suffix, "")
			if w.Code != 503 || strings.Contains(w.Body.String(), "private.example") {
				t.Fatal("unsafe staff status escaped")
			}
		}
	}
}

func TestMediaMutationReturnsOnlyReloadedBoundReceipt(t *testing.T) {
	for _, state := range []string{"confirmed", "pending", "rejected", "foreign_target", "foreign_kind", "foreign_key", "missing_target", "unretained", "conflict"} {
		t.Run(state, func(t *testing.T) {
			f := newMediaHTTPFixture()
			f.repo.changeErr = media.ErrProviderUncertain
			want := 200
			switch state {
			case "confirmed":
			case "pending":
				f.repo.operation.Status = "pending"
				want = 202
			case "rejected":
				code := "conclusive_failure"
				f.repo.operation.Status, f.repo.operation.ErrorCode = "rejected", &code
			case "foreign_target":
				other := mediaTestPart
				f.repo.operation.ResourceID = &other
				want = 503
			case "foreign_kind":
				f.repo.operation.Kind = media.OperationRetry
				want = 503
			case "foreign_key":
				f.repo.operation.OperationID = mediaTestPart
				want = 503
			case "missing_target":
				f.repo.operation.Status, f.repo.operation.ResourceID = "pending", nil
				want = 503
			case "unretained":
				f.repo.readErr = media.ErrRecovery
				want = 503
			case "conflict":
				f.repo.changeErr = media.ErrConflict
				want = 409
			}
			w := f.request("POST", "/v1/staff/recordings/"+financeTestID+"/visibility", mediaVisibilityBody)
			if w.Code != want || strings.Contains(w.Body.String(), "unconfirmed-direct-return") || f.repo.id != financeTestID || f.repo.key != financeTestKey {
				t.Fatalf("incorrect readback: %d, want %d", w.Code, want)
			}
			if state == "conflict" && len(f.repo.calls) != 1 {
				t.Fatal("conflict queried unrelated receipt")
			}
		})
	}
	f := newMediaHTTPFixture()
	f.repo.operation.Status = "pending"
	if w := f.request("GET", "/v1/media/operations/"+financeTestKey, ""); w.Code != 200 {
		t.Fatal("status read used mutation status")
	}
}

func TestMediaPlaybackStrictPrivateAndBound(t *testing.T) {
	for _, kind := range []string{"good", "disabled", "missing", "origin", "foreign_id", "generation", "url", "query", "expired", "renewal", "too_long", "denied", "canceled", "csrf", "duplicate", "unknown"} {
		t.Run(kind, func(t *testing.T) {
			f := newMediaHTTPFixture()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			body, want := mediaPlaybackBody, 503
			switch kind {
			case "good":
				want = 200
			case "disabled":
				f.options.PlaybackAvailable = false
			case "missing":
				f.options.Playback = (*mediaPlaybackFixture)(nil)
			case "origin":
				f.options.CustomerOrigin = "https://arbitrary.example"
			case "foreign_id":
				f.player.grant.RecordingID = mediaTestPart
			case "generation":
				f.player.grant.Generation++
			case "url":
				f.player.grant.PlayerURL = "https://private.example/raw.mp4"
			case "query":
				f.player.grant.PlayerURL += "?download=1"
			case "expired":
				f.player.grant.ExpiresAt = f.player.grant.ServerNow
			case "renewal":
				f.player.grant.RenewAfter = f.player.grant.ExpiresAt
			case "too_long":
				f.player.grant.ExpiresAt = f.player.grant.IssuedAt.Add(time.Hour)
			case "denied":
				f.player.err = errors.Join(identity.ErrForbidden, errors.New("private provider token"))
				want = 403
			case "canceled":
				f.player.after = cancel
			case "csrf":
				want = 403
			case "duplicate":
				body = strings.Replace(body, `"expected_revision":2`, `"expected_revision":2,"expected_revision":3`, 1)
				want = 422
			case "unknown":
				body = strings.Replace(body, `"expected_revision":2`, `"url":"https://private.example","expected_revision":2`, 1)
				want = 422
			}
			w := f.request("POST", "/v1/recordings/"+financeTestID+"/playback-tokens", body, func(r *http.Request) {
				*r = *r.WithContext(ctx)
				r.Header.Del("Idempotency-Key")
				if kind == "csrf" {
					r.Header.Del("X-CSRF-Token")
				}
			})
			if w.Code != want || w.Header().Get("Cache-Control") != "private, no-store" {
				t.Fatalf("playback boundary: %d want %d", w.Code, want)
			}
			if kind != "good" && (strings.Contains(w.Body.String(), "e30.e30.YQ") || strings.Contains(w.Body.String(), "private.example") || strings.Contains(w.Body.String(), "provider token")) {
				t.Fatal("discarded grant leaked")
			}
			if (kind == "disabled" || kind == "missing" || kind == "origin" || kind == "csrf" || kind == "duplicate" || kind == "unknown") && f.player.calls != 0 {
				t.Fatal("invalid request reached playback")
			}
			if kind == "good" && (f.player.session.ID != f.auth.session.ID || f.player.request.ExpectedGeneration != 3) {
				t.Fatal("playback lost session or requested generation")
			}
		})
	}
}
