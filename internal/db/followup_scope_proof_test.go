package db_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

func TestDisposableFollowupCurrentExportScopeProof(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.captured(t)
	super, instructor := f.actor(t, "super_admin"), f.actor(t, "instructor")
	grant := followupGrant(t, f, super, instructor, models.Scope{Kind: "course", ID: o.Order.Quote.CourseID})
	auth := discussionHTTPIdentity{sessions: map[string]identity.Session{"instructor": instructor, "learner": f.session}}
	r := chi.NewRouter()
	api.MountFollowup(r, &api.IdentityOptions{Service: auth, Accounts: f.accounts}, &api.FollowupOptions{Repository: db.NewFollowupStore(f.pool, f.accounts, f.store)})
	get := func(actor, query string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest("GET", "/v1/staff/followup/scopes"+query, nil)
		req.AddCookie(&http.Cookie{Name: "lb_session", Value: actor})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("scopes status %d, want %d: %s", w.Code, want, w.Body.String())
		}
		if w.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("authority proof cacheable")
		}
		return w.Body.Bytes()
	}
	check := func(scope followup.Scope, allowed bool) {
		t.Helper()
		query := "?export_scope_kind=" + scope.Kind
		if scope.ID != "" {
			query += "&export_scope_id=" + scope.ID
		}
		var out struct {
			Data struct {
				Read   []followup.Scope `json:"read"`
				Events bool             `json:"events"`
				Check  *struct {
					Scope   followup.Scope `json:"scope"`
					Allowed bool           `json:"allowed"`
				} `json:"export_check"`
			} `json:"data"`
		}
		if err := json.Unmarshal(get("instructor", query, 200), &out); err != nil {
			t.Fatal(err)
		}
		if out.Data.Check == nil || out.Data.Check.Scope != scope || out.Data.Check.Allowed != allowed || len(out.Data.Read) != 0 || out.Data.Events {
			t.Fatalf("scope proof or export-only boundary: %+v", out.Data)
		}
	}
	check(followup.Scope{Kind: "batch", ID: f.request.BatchID}, true)
	check(followup.Scope{Kind: "course", ID: o.Order.Quote.CourseID}, true)
	foreign := announcementBatch(t, f, super, true)
	check(followup.Scope{Kind: "batch", ID: foreign.request.BatchID}, false)
	check(followup.Scope{Kind: "platform"}, false)
	check(followup.Scope{Kind: "batch", ID: uuid.NewString()}, false)
	store := db.NewFollowupStore(f.pool, f.accounts, f.store)
	if v, err := store.Scopes(f.ctx, super, followup.Scope{Kind: "batch", ID: foreign.request.BatchID}); err != nil || v.ExportCheck == nil || !v.ExportCheck.Allowed {
		t.Fatal("current super scope", v, err)
	}
	if _, err := store.Scopes(f.ctx, instructor, followup.Scope{Kind: "platform"}, followup.Scope{Kind: "platform"}); !errors.Is(err, followup.ErrValidation) {
		t.Fatal("multiple exact checks", err)
	}
	var plain struct {
		Data followup.Scopes `json:"data"`
	}
	if err := json.Unmarshal(get("instructor", "", 200), &plain); err != nil || plain.Data.ExportCheck != nil || len(plain.Data.Export) != 1 {
		t.Fatal("no-argument compatibility", plain, err)
	}
	for _, query := range []string{
		"?export_scope_id=" + f.request.BatchID,
		"?export_scope_kind=class",
		"?export_scope_kind=%zz",
		"?export_scope_kind=platform;role=super_admin",
		"?export_scope_kind=batch",
		"?export_scope_kind=batch&export_scope_id=bad",
		"?export_scope_kind=platform&export_scope_id=",
		"?export_scope_kind=batch&export_scope_id=" + f.request.BatchID + "&export_scope_id=" + f.request.BatchID,
		"?export_scope_kind=platform&export_scope_id=" + f.request.BatchID,
		"?export_scope_kind=batch&export_scope_kind=course&export_scope_id=" + f.request.BatchID,
		"?export_scope_kind=batch&export_scope_id=" + f.request.BatchID + "&role=super_admin",
	} {
		get("instructor", query, 422)
	}
	get("learner", "?export_scope_kind=batch&export_scope_id="+f.request.BatchID, 403)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	get("instructor", "?export_scope_kind=batch&export_scope_id="+f.request.BatchID, 503)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false WHERE singleton"); err != nil {
		t.Fatal(err)
	}
	check(followup.Scope{Kind: "batch", ID: f.request.BatchID}, true)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET revoked_at=clock_timestamp() WHERE id=$1", grant); err != nil {
		t.Fatal(err)
	}
	check(followup.Scope{Kind: "batch", ID: f.request.BatchID}, false)
	grant = followupGrant(t, f, super, instructor, models.Scope{Kind: "batch", ID: f.request.BatchID})
	check(followup.Scope{Kind: "batch", ID: f.request.BatchID}, true)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET expires_at=clock_timestamp()+interval '1 day' WHERE id=$1", grant); err != nil {
		t.Fatal(err)
	}
	get("instructor", "?export_scope_kind=batch&export_scope_id="+f.request.BatchID, 503)
}

func TestDisposableFollowupExportScopeProofAfterWait(t *testing.T) {
	for _, change := range []string{"current", "revoked", "expired", "blocked", "unknown"} {
		t.Run(change, func(t *testing.T) {
			f := newFinanceFixture(t)
			o := f.captured(t)
			super, staff := f.actor(t, "super_admin"), f.actor(t, "instructor")
			a, _, err := f.accounts.AccountView(f.ctx, staff)
			if err != nil {
				t.Fatal(err)
			}
			var until *time.Time
			if change == "expired" {
				v := time.Now().UTC().Add(2 * time.Second)
				until = &v
			}
			grant := uuid.NewString()
			_, err = f.accounts.Change(f.ctx, super, models.SecurityChange{
				OperationID: grant, TargetID: a.ID, Kind: "grant", Action: "contacts.export",
				Scope: models.Scope{Kind: "course", ID: o.Order.Quote.CourseID}, ExpiresAt: until,
				ExpectedRevision: a.Revision, Reason: "Current export check",
			})
			if err != nil {
				t.Fatal(err)
			}
			scope := followup.Scope{Kind: "batch", ID: f.request.BatchID}
			base := db.NewFollowupStore(f.pool, f.accounts, f.store)
			before, err := base.Scopes(f.ctx, staff, scope)
			if err != nil || before.ExportCheck == nil || !before.ExportCheck.Allowed {
				t.Fatal("positive control", before, err)
			}
			journal := &learningBlockedJournal{EvidenceJournal: f.journal, entered: make(chan struct{}), release: make(chan struct{})}
			t.Cleanup(func() {
				select {
				case <-journal.release:
				default:
					close(journal.release)
				}
			})
			s := db.NewFollowupStore(f.pool, f.accounts, db.NewPaymentStore(f.pool, f.accounts, journal, db.PaymentOptions{MerchantContext: "acc_test:test"}))
			type outcome struct {
				value followup.Scopes
				err   error
			}
			done := make(chan outcome, 1)
			go func() { v, e := s.Scopes(f.ctx, staff, scope); done <- outcome{v, e} }()
			select {
			case <-journal.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("scope proof wait not reached")
			}
			switch change {
			case "revoked":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.permission_grants SET revoked_at=clock_timestamp() WHERE id=$1", grant)
			case "expired":
				time.Sleep(time.Until(*until) + 20*time.Millisecond)
			case "blocked":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", staff.Account.ID)
			case "unknown":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true WHERE singleton")
			}
			close(journal.release)
			if err != nil {
				t.Fatal(err)
			}
			var result outcome
			select {
			case result = <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("scope proof did not finish")
			}
			if change == "unknown" || change == "blocked" {
				if result.err == nil || result.value.ExportCheck != nil {
					t.Fatal("unknown authority became a decision", result)
				}
				if change == "unknown" && !errors.Is(result.err, followup.ErrUnavailable) {
					t.Fatal(result.err)
				}
			} else if result.err != nil || result.value.ExportCheck == nil || result.value.ExportCheck.Scope != scope || result.value.ExportCheck.Allowed != (change == "current") {
				t.Fatal("post-wait decision", change, result)
			}
		})
	}
}
