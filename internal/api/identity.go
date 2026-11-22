package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/leads"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type AuthService interface {
	Begin(context.Context, string) (identity.LoginStart, error)
	Complete(context.Context, string, string, string, string) (identity.LoginResult, error)
	Authenticate(context.Context, string) (identity.Authentication, error)
	Refresh(context.Context, string, identity.Proof) (identity.LoginResult, error)
	Activity(context.Context, string, identity.Proof) (identity.Authentication, error)
	Logout(context.Context, string, identity.Proof) error
}
type AccountRepository interface {
	CheckHistory(context.Context) error
	AccountView(context.Context, identity.Session) (models.Account, []models.Permission, error)
	ListAccounts(context.Context, identity.Session, models.StaffQuery, bool) (models.AccountPage, error)
	ListLeads(context.Context, identity.Session, models.StaffQuery) (models.LeadPage, error)
	Permissions(context.Context, identity.Session, string) (models.Permissions, error)
	Change(context.Context, identity.Session, models.SecurityChange) (models.OperationStatus, error)
	Operation(context.Context, identity.Session, string) (models.OperationStatus, error)
}
type IdentityOptions struct {
	Service        AuthService
	Accounts       AccountRepository
	Catalogue      catalog.AdminRepository
	Cookies        identity.CookieConfig
	FrontendOrigin string
	ready          atomic.Bool
}

func (o *IdentityOptions) SetReady(ready bool) { o.ready.Store(ready) }
func (o *IdentityOptions) checkHistory(ctx context.Context) error {
	err := o.Accounts.CheckHistory(ctx)
	o.SetReady(err == nil)
	return err
}

type authContextKey struct{}
type identityContext struct {
	Session     identity.Session
	Account     models.Account
	Permissions []models.Permission
}
type meSession struct {
	ExpiresAt         time.Time `json:"expires_at"`
	AbsoluteExpiresAt time.Time `json:"absolute_expires_at"`
	IdleExpiresAt     time.Time `json:"idle_expires_at"`
	RefreshAfter      time.Time `json:"refresh_after"`
	CSRFToken         string    `json:"csrf_token"`
}

func meData(v identityContext) any {
	return struct {
		Account     models.Account      `json:"account"`
		Session     meSession           `json:"session"`
		Permissions []models.Permission `json:"permissions"`
	}{v.Account, meSession{v.Session.AccessExpiresAt, v.Session.AbsoluteExpiresAt, v.Session.IdleExpiresAt, v.Session.AccessExpiresAt.Add(-identity.RefreshWindow), v.Session.CSRFToken}, v.Permissions}
}
func identityError(w http.ResponseWriter, r *http.Request, err error) {
	var validation *catalog.ValidationError
	switch {
	case errors.As(err, &validation):
		failure(w, r, 422, "validation", "Check the highlighted fields.", validation.Fields)
	case errors.Is(err, catalog.ErrPublicationBlocked):
		failure(w, r, 409, "publication_blocked", "Resolve the publication requirements and reload before publishing.", nil)
	case errors.Is(err, identity.ErrSessionStale):
		failure(w, r, 401, "session_stale", "This session changed. Sign in again if needed.", nil)
	case errors.Is(err, identity.ErrReauthenticationRequired):
		failure(w, r, 401, "reauthentication_required", "Sign in again to restore this session.", nil)
	case errors.Is(err, identity.ErrUnauthenticated), errors.Is(err, identity.ErrInvalidToken), errors.Is(err, identity.ErrTransaction):
		failure(w, r, 401, "authentication_required", "Sign in to continue.", nil)
	case errors.Is(err, identity.ErrForbidden):
		failure(w, r, 403, "forbidden", "This account cannot perform that action.", nil)
	case errors.Is(err, identity.ErrRecoveryUnavailable):
		failure(w, r, 503, "recovery_unavailable", "Account access is temporarily held for recovery verification.", nil)
	case errors.Is(err, db.ErrRevision):
		failure(w, r, 409, "revision_conflict", "This account changed. Reload before saving.", nil)
	case errors.Is(err, db.ErrLastAdmin):
		failure(w, r, 409, "last_super_admin", "At least one active super admin is required.", nil)
	case errors.Is(err, db.ErrOperation):
		failure(w, r, 409, "operation_conflict", "This operation cannot be applied.", nil)
	case errors.Is(err, db.ErrNotFound):
		failure(w, r, 404, "not_found", "Resource not found.", nil)
	default:
		failure(w, r, 503, "identity_unavailable", "Account access is temporarily unavailable.", nil)
	}
}
func (o *IdentityOptions) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := o.checkHistory(r.Context()); err != nil {
			identityError(w, r, err)
			return
		}
		raw, _, err := identity.Credentials(r)
		if err != nil {
			identityError(w, r, err)
			return
		}
		auth, err := o.Service.Authenticate(r.Context(), raw)
		if err != nil {
			identityError(w, r, err)
			return
		}
		if err := o.checkHistory(r.Context()); err != nil {
			identityError(w, r, err)
			return
		}
		account, permissions, err := o.Accounts.AccountView(r.Context(), auth.Session)
		if err != nil {
			identityError(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), authContextKey{}, identityContext{auth.Session, account, permissions})))
	})
}
func (o *IdentityOptions) mutation(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := r.Context().Value(authContextKey{}).(identityContext)
		if r.Header.Get("Origin") != o.FrontendOrigin || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(v.Session.CSRFToken)) != 1 || v.Session.CSRFToken == "" {
			identityError(w, r, identity.ErrForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func staffOnly(super bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			v := r.Context().Value(authContextKey{}).(identityContext)
			if !v.Account.ProfileComplete || !v.Account.EmailVerified || (v.Account.Role != "super_admin" && (super || v.Account.Role != "admin")) {
				identityError(w, r, identity.ErrForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
func decodeIdentityBody(w http.ResponseWriter, r *http.Request, out any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		failure(w, r, 415, "unsupported_media_type", "Use application/json.", nil)
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err = d.Decode(out)
	if err == nil {
		var extra any
		if d.Decode(&extra) != io.EOF {
			err = errors.New("trailing JSON")
		}
	}
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			failure(w, r, 413, "body_too_large", "Request exceeds 16 KiB.", nil)
		} else {
			failure(w, r, 422, "validation", "Use supported fields in one JSON object.", nil)
		}
		return false
	}
	return true
}
func parseStaffQuery(w http.ResponseWriter, r *http.Request) (models.StaffQuery, bool) {
	q := models.StaffQuery{Limit: 20, Q: strings.TrimSpace(r.URL.Query().Get("q")), Role: r.URL.Query().Get("role")}
	var err error
	if raw := r.URL.Query().Get("limit"); raw != "" {
		q.Limit, err = strconv.Atoi(raw)
	}
	if err != nil || q.Limit < 1 || q.Limit > 100 || len(q.Q) > 120 {
		failure(w, r, 422, "validation", "Invalid list filters.", nil)
		return q, false
	}
	q.After, err = catalog.DecodeCursor(r.URL.Query().Get("cursor"))
	if err == nil && q.After != "" {
		_, err = uuid.Parse(q.After)
	}
	if err != nil {
		failure(w, r, 422, "validation", "Invalid cursor.", nil)
		return q, false
	}
	if q.Role != "" && q.Role != "student" && q.Role != "admin" && q.Role != "instructor" && q.Role != "super_admin" {
		failure(w, r, 422, "validation", "Invalid role.", nil)
		return q, false
	}
	return q, true
}
func (o *IdentityOptions) mount(router chi.Router) {
	router.Get("/auth/security", o.securityEntry)
	router.Get("/auth/login", func(w http.ResponseWriter, r *http.Request) {
		if err := o.checkHistory(r.Context()); err != nil {
			identityError(w, r, err)
			return
		}
		start, err := o.Service.Begin(r.Context(), r.URL.Query().Get("return_to"))
		if err != nil {
			identityError(w, r, err)
			return
		}
		if r.URL.Query().Get("screen_hint") == "signup" {
			address, err := url.Parse(start.URL)
			if err != nil {
				identityError(w, r, identity.ErrProviderUnavailable)
				return
			}
			query := address.Query()
			query.Set("screen_hint", "signup")
			address.RawQuery = query.Encode()
			start.URL = address.String()
		}
		http.SetCookie(w, o.Cookies.Transaction(start))
		http.Redirect(w, r, start.URL, http.StatusSeeOther)
	})
	router.Get("/auth/callback", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, o.Cookies.ClearTransaction())
		browser := ""
		count := 0
		for _, c := range r.Cookies() {
			if c.Name == "lb_login" {
				browser = c.Value
				count++
			}
		}
		if count != 1 {
			browser = ""
		}
		result, err := o.Service.Complete(r.Context(), r.URL.Query().Get("state"), browser, r.URL.Query().Get("code"), r.URL.Query().Get("error"))
		if err == nil {
			err = o.checkHistory(r.Context())
		}
		if err != nil {
			code := "reauthentication_required"
			if errors.Is(err, identity.ErrEmailConflict) {
				code = "account_conflict"
			}
			http.Redirect(w, r, o.FrontendOrigin+"/login?error="+code, http.StatusSeeOther)
			return
		}
		cookie, err := o.Cookies.Session(result.AccessToken, result.Session, time.Now())
		if err != nil {
			identityError(w, r, err)
			return
		}
		http.SetCookie(w, cookie)
		target := result.ReturnPath
		if !result.Session.Account.ProfileComplete {
			target = identity.ProfileContinuation(target)
		}
		http.Redirect(w, r, o.FrontendOrigin+target, http.StatusSeeOther)
	})
	router.Post("/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		raw, _, err := identity.Credentials(r)
		if err == nil {
			err = o.Service.Logout(r.Context(), raw, identity.Proof{Origin: r.Header.Get("Origin"), CSRF: r.Header.Get("X-CSRF-Token")})
		}
		if err != nil {
			identityError(w, r, err)
			return
		}
		http.SetCookie(w, o.Cookies.ClearSession())
		respond(w, r, 200, map[string]bool{"signed_out": true})
	})
	router.Post("/auth/refresh", func(w http.ResponseWriter, r *http.Request) {
		if err := o.checkHistory(r.Context()); err != nil {
			identityError(w, r, err)
			return
		}
		raw, _, err := identity.Credentials(r)
		if err != nil {
			identityError(w, r, err)
			return
		}
		result, err := o.Service.Refresh(r.Context(), raw, identity.Proof{Origin: r.Header.Get("Origin"), CSRF: r.Header.Get("X-CSRF-Token")})
		if err != nil {
			identityError(w, r, err)
			return
		}
		account, permissions, err := o.Accounts.AccountView(r.Context(), result.Session)
		if err != nil {
			if result.AccessToken != "" {
				err = errors.Join(identity.ErrReauthenticationRequired, err)
			}
			identityError(w, r, err)
			return
		}
		if result.AccessToken != "" {
			cookie, err := o.Cookies.Session(result.AccessToken, result.Session, time.Now())
			if err != nil {
				identityError(w, r, errors.Join(identity.ErrReauthenticationRequired, err))
				return
			}
			http.SetCookie(w, cookie)
		}
		respond(w, r, 200, meData(identityContext{result.Session, account, permissions}))
	})
	router.With(o.authenticate, o.mutation).Post("/auth/activity", func(w http.ResponseWriter, r *http.Request) {
		raw, _, err := identity.Credentials(r)
		if err != nil {
			identityError(w, r, err)
			return
		}
		auth, err := o.Service.Activity(r.Context(), raw, identity.Proof{Origin: r.Header.Get("Origin"), CSRF: r.Header.Get("X-CSRF-Token")})
		if err != nil {
			identityError(w, r, err)
			return
		}
		respond(w, r, 200, map[string]any{"idle_expires_at": auth.Session.IdleExpiresAt})
	})
	router.With(o.authenticate).Get("/v1/me", func(w http.ResponseWriter, r *http.Request) {
		respond(w, r, 200, meData(r.Context().Value(authContextKey{}).(identityContext)))
	})
	router.With(o.authenticate, o.mutation).Patch("/v1/me/profile", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name             string `json:"name"`
			Phone            string `json:"phone"`
			ExpectedRevision uint64 `json:"expected_revision"`
		}
		if !decodeIdentityBody(w, r, &body) {
			return
		}
		in, fields := leads.Validate(leads.Input{Name: body.Name, Phone: body.Phone})
		if len(fields) > 0 {
			failure(w, r, 422, "validation", "Check the highlighted fields.", fields)
			return
		}
		v := r.Context().Value(authContextKey{}).(identityContext)
		change := models.SecurityChange{OperationID: r.Header.Get("Idempotency-Key"), TargetID: v.Account.ID, Kind: "profile", Name: in.Name, Phone: in.Phone, ExpectedRevision: body.ExpectedRevision}
		if _, err := uuid.Parse(change.OperationID); err != nil {
			failure(w, r, 422, "validation", "Use a UUID Idempotency-Key.", nil)
			return
		}
		result, err := o.Accounts.Change(r.Context(), v.Session, change)
		if errors.Is(err, identity.ErrRecoveryUnavailable) && result.OperationID != "" {
			respond(w, r, 202, result)
			return
		}
		if err != nil {
			identityError(w, r, err)
			return
		}
		account, permissions, err := o.Accounts.AccountView(r.Context(), v.Session)
		if err != nil {
			identityError(w, r, err)
			return
		}
		respond(w, r, 200, meData(identityContext{v.Session, account, permissions}))
	})
	router.Get("/v1/operations/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		if _, err := uuid.Parse(id); err != nil {
			failure(w, r, 404, "not_found", "Operation not found.", nil)
			return
		}
		raw, _, err := identity.Credentials(r)
		if err != nil {
			identityError(w, r, err)
			return
		}
		auth, err := o.Service.Authenticate(r.Context(), raw)
		if err != nil {
			identityError(w, r, err)
			return
		}
		result, err := o.Accounts.Operation(r.Context(), auth.Session, id)
		if err != nil {
			identityError(w, r, err)
			return
		}
		if result.Error != "" {
			err := db.ErrOperation
			switch result.Error {
			case "revision_conflict":
				err = db.ErrRevision
			case "last_super_admin":
				err = db.ErrLastAdmin
			case "forbidden":
				err = identity.ErrForbidden
			case "session_stale":
				err = identity.ErrSessionStale
			case "security_unavailable":
				err = identity.ErrSecurityUnavailable
			case "authentication_required":
				err = identity.ErrUnauthenticated
			case "not_found":
				err = db.ErrNotFound
			case "publication_blocked":
				err = catalog.ErrPublicationBlocked
			}
			identityError(w, r, err)
			return
		}
		respond(w, r, 200, result)
	})
	router.Route("/v1/staff", func(staff chi.Router) {
		staff.Use(o.authenticate, staffOnly(false))
		o.mountCatalogueStaff(staff)
		staff.Get("/students", func(w http.ResponseWriter, r *http.Request) {
			q, ok := parseStaffQuery(w, r)
			if !ok {
				return
			}
			v := r.Context().Value(authContextKey{}).(identityContext)
			page, err := o.Accounts.ListAccounts(r.Context(), v.Session, q, false)
			if err != nil {
				identityError(w, r, err)
				return
			}
			respond(w, r, 200, map[string]any{"students": page.Accounts, "next_cursor": page.NextCursor})
		})
		staff.Get("/leads", func(w http.ResponseWriter, r *http.Request) {
			q, ok := parseStaffQuery(w, r)
			if !ok {
				return
			}
			v := r.Context().Value(authContextKey{}).(identityContext)
			page, err := o.Accounts.ListLeads(r.Context(), v.Session, q)
			if err != nil {
				identityError(w, r, err)
				return
			}
			respond(w, r, 200, page)
		})
		staff.Group(func(admin chi.Router) {
			admin.Use(staffOnly(true))
			admin.Get("/accounts", func(w http.ResponseWriter, r *http.Request) {
				q, ok := parseStaffQuery(w, r)
				if !ok {
					return
				}
				v := r.Context().Value(authContextKey{}).(identityContext)
				page, err := o.Accounts.ListAccounts(r.Context(), v.Session, q, true)
				if err != nil {
					identityError(w, r, err)
					return
				}
				respond(w, r, 200, page)
			})
			admin.Get("/accounts/{id}/permissions", func(w http.ResponseWriter, r *http.Request) {
				id := chi.URLParam(r, "id")
				if _, err := uuid.Parse(id); err != nil {
					failure(w, r, 422, "validation", "Invalid account.", nil)
					return
				}
				v := r.Context().Value(authContextKey{}).(identityContext)
				result, err := o.Accounts.Permissions(r.Context(), v.Session, id)
				if err != nil {
					identityError(w, r, err)
					return
				}
				respond(w, r, 200, result)
			})
			admin.With(o.mutation).Patch("/accounts/{id}/role", o.change("role"))
			admin.With(o.mutation).Patch("/accounts/{id}/status", o.change("status"))
			admin.With(o.mutation).Post("/accounts/{id}/permissions", o.change("grant"))
			admin.With(o.mutation).Delete("/accounts/{id}/permissions/{grant_id}", o.change("revoke"))
		})
	})
}
func (o *IdentityOptions) change(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var c models.SecurityChange
		if kind == "status" {
			var body struct {
				ExpectedRevision uint64 `json:"expected_revision"`
				Reason           string `json:"reason"`
				Blocked          *bool  `json:"blocked"`
			}
			if !decodeIdentityBody(w, r, &body) {
				return
			}
			if body.Blocked == nil {
				failure(w, r, 422, "validation", "Provide an explicit blocked value.", map[string]string{"blocked": "Choose true or false."})
				return
			}
			c.ExpectedRevision, c.Reason, c.Blocked = body.ExpectedRevision, body.Reason, *body.Blocked
		} else {
			if !decodeIdentityBody(w, r, &c) {
				return
			}
		}
		c.Kind = kind
		c.TargetID = chi.URLParam(r, "id")
		c.GrantID = chi.URLParam(r, "grant_id")
		c.OperationID = r.Header.Get("Idempotency-Key")
		if _, err := uuid.Parse(c.TargetID); err != nil {
			failure(w, r, 422, "validation", "Invalid account.", nil)
			return
		}
		if _, err := uuid.Parse(c.OperationID); err != nil {
			failure(w, r, 422, "validation", "Use a UUID Idempotency-Key.", nil)
			return
		}
		v := r.Context().Value(authContextKey{}).(identityContext)
		out, err := o.Accounts.Change(r.Context(), v.Session, c)
		if errors.Is(err, identity.ErrRecoveryUnavailable) && out.OperationID != "" {
			respond(w, r, 202, out)
			return
		}
		if err != nil {
			identityError(w, r, err)
			return
		}
		respond(w, r, 200, out)
	}
}
