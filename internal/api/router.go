package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/leads"
	livepkg "github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type Options struct {
	Catalog                catalog.Repository
	Leads                  leads.Repository
	Ready                  func(context.Context) error
	Origins                []string
	CallbackTrustedProxies []netip.Prefix
	Logger                 *slog.Logger
	Identity               *IdentityOptions
	PasswordChange         http.Handler
	Payments               *PaymentOptions
	Assessments            *AssessmentOptions
	Finance                *FinanceOptions
	FinanceReports         *FinanceReportOptions
	FinanceAssets          *FinanceAssetOptions
	Scheduling             *SchedulingOptions
	Live                   *LiveOptions
	LiveWebhooks           *LiveWebhookOptions
	Discussions            *DiscussionOptions
	Announcements          *AnnouncementOptions
	Coursework             *CourseworkOptions
	Attachments            *AttachmentOptions
	Notifications          *NotificationOptions
	Followup               *FollowupOptions
	Teaching               *TeachingOptions
	Operations             *OperationalOptions
	Certificates           *CertificateOptions
	Media                  *MediaOptions
}
type requestKey struct{}
type envelope struct {
	RequestID string    `json:"request_id"`
	Data      any       `json:"data,omitempty"`
	Error     *apiError `json:"error,omitempty"`
}
type apiError struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

func New(o Options) http.Handler {
	if o.Operations != nil {
		operations := *o.Operations
		operations.Rules = append([]observability.Rule(nil), o.Operations.Rules...)
		o.Operations = &operations
	}
	scheduling, live, webhooks := SchedulingOptions{}, LiveOptions{}, LiveWebhookOptions{}
	if o.Scheduling != nil {
		scheduling = *o.Scheduling
	}
	if o.Live != nil {
		live = *o.Live
	}
	if o.LiveWebhooks != nil {
		webhooks = *o.LiveWebhooks
	}
	scheduleConfigured := liveIdentityReady(o.Identity) && !nilLiveDependency(scheduling.Repository)
	liveConfigured := liveIdentityReady(o.Identity) && !nilLiveDependency(live.Repository)
	webhooks.Enabled = webhooks.Enabled && webhooks.Verifier != nil && !nilLiveDependency(webhooks.Repository)
	effectsConfigured := webhooks.Enabled && o.Payments != nil && o.Payments.Enabled && !nilLiveDependency(o.Payments.Repository) && !nilLiveDependency(o.Payments.Service)
	scheduling.Enabled = scheduling.Enabled && scheduleConfigured && effectsConfigured
	live.Enabled = live.Enabled && liveConfigured && scheduling.Enabled && !nilLiveDependency(live.Credentials)
	live.releaseReady = func() bool { return effectsConfigured && o.Payments.ready.Load() }
	r := chi.NewRouter()
	r.Use(requestID, recoverJSON(o.Logger), requestLog(o.Logger), cors(o.Origins))
	r.Get("/health/live", func(w http.ResponseWriter, r *http.Request) { respond(w, r, 200, map[string]string{"status": "live"}) })
	r.Get("/health/ready", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if o.Ready == nil || o.Ready(ctx) != nil {
			failure(w, r, 503, "unavailable", "Database is not ready.", nil)
			return
		}
		respond(w, r, 200, map[string]string{"status": "ready", "scope": "public_api"})
	})
	r.Get("/v1/capabilities", func(w http.ResponseWriter, r *http.Request) {
		available := o.Identity != nil
		if available {
			available = o.Identity.ready.Load()
		}
		catalogueAvailable := available && o.Identity.Catalogue != nil
		purchases := available && o.Payments != nil
		checkoutReady := purchases && o.Payments.Enabled && o.Payments.ready.Load()
		assessmentCheckoutReady := available && o.Assessments != nil && o.Assessments.PaymentsEnabled && !o.Assessments.NewPurchasesDisabled && !nilLiveDependency(o.Assessments.Repository) && o.Assessments.Service != nil && o.Payments != nil && o.Payments.ready.Load()
		productReady := available && liveIdentityReady(o.Identity) && o.Payments != nil && !nilLiveDependency(o.Payments.Repository) && o.Payments.ready.Load()
		certificatesReady := productReady && o.Certificates != nil && !nilLiveDependency(o.Certificates.Repository)
		if certificatesReady && o.Certificates.Ready != nil {
			certificatesReady = o.Certificates.Ready() == nil
		}
		assignmentsAvailable := false
		if o.Coursework.Available() {
			repository, ok := o.Coursework.Repository.(coursework.AssignmentRepository)
			assignmentsAvailable = ok && !nilLiveDependency(repository)
		}
		respond(w, r, 200, map[string]bool{"authentication": available, "managed_security": o.Identity.managedSecurityAvailable(), "staff": available, "staff_catalogue": catalogueAvailable, "instructor_catalogue": catalogueAvailable, "purchases": purchases, "instructor_roster": productReady && o.Teaching != nil && !nilLiveDependency(o.Teaching.Repository), "checkout": checkoutReady, "callbacks": o.Leads != nil,
			"assessment_checkout": assessmentCheckoutReady,
			"operations":          available && liveIdentityReady(o.Identity) && o.Operations != nil && !nilLiveDependency(o.Operations.Repository) && observability.ValidateRules(o.Operations.Rules) == nil,
			"refunds":             available && o.Finance != nil && o.Finance.Repository != nil,
			"finance_reports":     available && o.FinanceReports != nil && o.FinanceReports.Repository != nil,
			"documents":           available && o.FinanceAssets != nil && o.FinanceAssets.Repository != nil,
			"payment_exports":     available && o.FinanceAssets != nil && o.FinanceAssets.Repository != nil,
			"scheduling":          available && scheduleConfigured,
			"schedule_changes":    checkoutReady && scheduling.Enabled,
			"live_classes":        checkoutReady && live.Enabled,
			"discussions":         productReady && o.Discussions != nil && !nilLiveDependency(o.Discussions.Repository),
			"announcements":       productReady && o.Announcements != nil && !nilLiveDependency(o.Announcements.Repository),
			"notifications":       productReady && o.Notifications != nil && !nilLiveDependency(o.Notifications.Repository),
			"followup":            productReady && o.Followup != nil && !nilLiveDependency(o.Followup.Repository),
			"coursework":          productReady && o.Coursework.Available(),
			"assignments":         productReady && assignmentsAvailable,
			"attachments":         productReady && o.Attachments.Available(),
			"certificates":        certificatesReady})
	})
	r.Get("/v1/courses", func(w http.ResponseWriter, r *http.Request) {
		q := catalog.Query{Limit: 20, Search: strings.TrimSpace(r.URL.Query().Get("q"))}
		var err error
		if s := r.URL.Query().Get("limit"); s != "" {
			q.Limit, err = strconv.Atoi(s)
		}
		if err != nil || q.Limit < 1 || q.Limit > 100 || len(q.Search) > 200 {
			failure(w, r, 422, "validation", "Invalid catalogue filters.", nil)
			return
		}
		q.After, err = catalog.DecodeCursor(r.URL.Query().Get("cursor"))
		if err != nil {
			failure(w, r, 422, "validation", "Invalid cursor.", nil)
			return
		}
		if o.Catalog == nil {
			failure(w, r, 503, "unavailable", "Catalogue is unavailable.", nil)
			return
		}
		page, err := o.Catalog.List(r.Context(), q)
		if err != nil {
			failure(w, r, 503, "unavailable", "Catalogue is unavailable.", nil)
			return
		}
		respond(w, r, 200, page)
	})
	r.Get("/v1/courses/{slug}", func(w http.ResponseWriter, r *http.Request) {
		slug := chi.URLParam(r, "slug")
		if len(slug) > 120 || !catalog.SlugPattern.MatchString(slug) {
			failure(w, r, 404, "not_found", "Course not found.", nil)
			return
		}
		if o.Catalog == nil {
			failure(w, r, 503, "unavailable", "Catalogue is unavailable.", nil)
			return
		}
		course, err := o.Catalog.Find(r.Context(), slug)
		if errors.Is(err, catalog.ErrNotFound) {
			failure(w, r, 404, "not_found", "Course not found.", nil)
			return
		}
		if err != nil {
			failure(w, r, 503, "unavailable", "Catalogue is unavailable.", nil)
			return
		}
		respond(w, r, 200, map[string]any{"course": course})
	})
	r.Get("/v1/batches/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		parsed, err := uuid.Parse(id)
		if err != nil || parsed == uuid.Nil || parsed.String() != id {
			failure(w, r, 404, "not_found", "Batch not found.", nil)
			return
		}
		repo, ok := o.Catalog.(catalog.BatchRepository)
		if !ok {
			failure(w, r, 503, "unavailable", "Catalogue is unavailable.", nil)
			return
		}
		offer, err := repo.FindBatch(r.Context(), id)
		if errors.Is(err, catalog.ErrNotFound) {
			failure(w, r, 404, "not_found", "Batch not found.", nil)
			return
		}
		if err != nil {
			failure(w, r, 503, "unavailable", "Catalogue is unavailable.", nil)
			return
		}
		respond(w, r, 200, offer)
	})
	r.Post("/v1/callback-requests", func(w http.ResponseWriter, r *http.Request) {
		if !contains(o.Origins, r.Header.Get("Origin")) {
			failure(w, r, 403, "origin_forbidden", "This origin is not allowed.", nil)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			failure(w, r, 415, "unsupported_media_type", "Use application/json.", nil)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		var in leads.Input
		err = decoder.Decode(&in)
		if err == nil {
			var extra any
			if next := decoder.Decode(&extra); next != io.EOF {
				if next == nil {
					err = errors.New("trailing JSON")
				} else {
					err = next
				}
			}
		}
		if err != nil {
			var limit *http.MaxBytesError
			if errors.As(err, &limit) {
				failure(w, r, 413, "body_too_large", "Request exceeds 16 KiB.", nil)
			} else {
				failure(w, r, 422, "validation", "Use one valid JSON object with supported fields.", nil)
			}
			return
		}
		in, fields := leads.Validate(in)
		if len(fields) > 0 {
			failure(w, r, 422, "validation", "Check the highlighted fields.", fields)
			return
		}
		if o.Leads == nil {
			failure(w, r, 503, "unavailable", "Callback requests are unavailable.", nil)
			return
		}
		ip, err := callbackClientIP(r, o.CallbackTrustedProxies)
		if err != nil {
			failure(w, r, 503, "unavailable", "Request origin cannot be established.", nil)
			return
		}
		receipt, err := o.Leads.Create(r.Context(), in, ip)
		switch {
		case errors.Is(err, leads.ErrRateLimited):
			w.Header().Set("Retry-After", "3600")
			failure(w, r, 429, "rate_limited", "Try again later.", nil)
		case errors.Is(err, leads.ErrCourseUnavailable):
			failure(w, r, 422, "validation", "Select a published course.", map[string]string{"course_slug": "Course is unavailable."})
		case err != nil:
			failure(w, r, 503, "unavailable", "Callback requests are unavailable.", nil)
		default:
			respond(w, r, 201, receipt)
		}
	})
	mountPasswordChange(r, o.PasswordChange)
	if o.Identity != nil {
		o.Identity.mount(r)
		o.Identity.mountInstructorCatalogue(r)
	}
	if o.Payments != nil {
		o.Payments.mount(r, o.Identity)
	}
	o.Finance.mount(r, o.Identity)
	o.FinanceReports.mount(r, o.Identity)
	o.FinanceAssets.mount(r, o.Identity)
	MountDiscussions(r, o.Identity, o.Discussions)
	MountAssessments(r, o.Identity, o.Assessments, o.Origins)
	MountAnnouncements(r, o.Identity, o.Announcements)
	MountNotifications(r, o.Identity, o.Notifications)
	MountFollowup(r, o.Identity, o.Followup)
	MountTeaching(r, o.Identity, o.Teaching)
	MountOperations(r, o.Identity, o.Operations)
	MountCertificates(r, o.Identity, o.Certificates)
	MountMedia(r, o.Identity, o.Media)
	currentProduct := func(ctx context.Context) error {
		if !liveIdentityReady(o.Identity) || !o.Identity.ready.Load() || o.Payments == nil || nilLiveDependency(o.Payments.Repository) || !o.Payments.ready.Load() {
			return livepkg.ErrRecovery
		}
		if err := o.Payments.Repository.CheckHistory(ctx); err != nil {
			return err
		}
		return ctx.Err()
	}
	o.Coursework.Mount(r, o.Identity, currentProduct)
	o.Attachments.Mount(r, o.Identity, currentProduct)
	currentEffects := func(ctx context.Context) error {
		if !effectsConfigured || !o.Payments.ready.Load() {
			return livepkg.ErrRecovery
		}
		if err := o.Payments.Repository.CheckHistory(ctx); err != nil {
			return errors.Join(livepkg.ErrRecovery, err)
		}
		if !o.Payments.ready.Load() {
			return livepkg.ErrRecovery
		}
		return ctx.Err()
	}
	scheduling.mount(r, o.Identity, live.Enabled, currentEffects)
	live.mount(r, o.Identity, currentEffects)
	webhooks.mount(r)
	if !scheduleConfigured {
		r.With(identityUnavailable).Post(staffCreateClassPath, http.NotFound)
	}
	for prefix, configured := range map[string]bool{"/v1/live": liveConfigured, "/v1/staff/classes": scheduleConfigured, "/v1/staff/live-hosts": scheduleConfigured} {
		if !configured {
			r.Group(func(private chi.Router) {
				private.Use(identityUnavailable)
				private.Handle(prefix, http.NotFoundHandler())
				private.Handle(prefix+"/*", http.NotFoundHandler())
			})
		}
	}
	for prefix, configured := range map[string]bool{"/v1/refunds": o.Finance != nil && o.Finance.Repository != nil, "/v1/finance": o.Finance != nil && o.Finance.Repository != nil, "/v1/documents": o.FinanceAssets != nil && o.FinanceAssets.Repository != nil, "/v1/downloads": o.FinanceAssets != nil && o.FinanceAssets.Repository != nil} {
		if o.Identity == nil || !configured {
			r.Group(func(private chi.Router) {
				private.Use(identityUnavailable)
				private.Handle(prefix, http.NotFoundHandler())
				private.Handle(prefix+"/*", http.NotFoundHandler())
			})
		}
	}
	for _, prefix := range []string{"/auth", "/v1/me", "/v1/staff", "/v1/operations", "/v1/checkout-quotes", "/v1/checkouts", "/v1/orders", "/v1/classes", "/v1/recordings", "/v1/uploads", "/v1/files", "/v1/batches", "/v1/coursework", "/v1/materials", "/v1/assignments", "/v1/submissions", "/v1/notifications"} {
		if prefix == "/v1/classes" && scheduleConfigured {
			continue
		}
		if o.Identity != nil && o.Payments != nil && o.Payments.Repository != nil && o.Payments.Service != nil && (prefix == "/v1/checkout-quotes" || prefix == "/v1/checkouts" || prefix == "/v1/orders") {
			continue
		}
		if o.Identity != nil && (prefix == "/auth" || prefix == "/v1/me" || prefix == "/v1/staff" || prefix == "/v1/operations") {
			continue
		}
		r.Group(func(private chi.Router) {
			private.Use(identityUnavailable)
			if prefix != "/v1/notifications" {
				private.Handle(prefix, http.NotFoundHandler())
			}
			private.Handle(prefix+"/*", http.NotFoundHandler())
		})
	}
	r.NotFound(func(w http.ResponseWriter, r *http.Request) { failure(w, r, 404, "not_found", "Route not found.", nil) })
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		failure(w, r, 405, "method_not_allowed", "Method not allowed.", nil)
	})
	return loginRequestBudget(r)
}

func identityUnavailable(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failure(w, r, 503, "authentication_unavailable", "Account access is not configured.", nil)
	})
}
func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := uuid.NewString()
		w.Header().Set("X-Request-ID", id)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestKey{}, id)))
	})
}
func recoverJSON(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if recover() != nil {
					if log != nil {
						log.ErrorContext(r.Context(), "request panic", "request_id", r.Context().Value(requestKey{}))
					}
					failure(w, r, 500, "internal_error", "Request could not be completed.", nil)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}
func requestLog(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			next.ServeHTTP(w, r)
			if log != nil {
				log.InfoContext(r.Context(), "request", "request_id", r.Context().Value(requestKey{}), "method", r.Method, "route", chi.RouteContext(r.Context()).RoutePattern(), "duration_ms", time.Since(start).Milliseconds())
			}
		})
	}
}
func cors(origins []string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := r.Header.Get("Origin")
			w.Header().Add("Vary", "Origin")
			if origin != "" && !contains(origins, origin) {
				failure(w, r, 403, "origin_forbidden", "This origin is not allowed.", nil)
				return
			}
			if origin != "" {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
			}
			if r.Method == http.MethodOptions {
				if origin == "" {
					failure(w, r, 403, "origin_forbidden", "Origin is required.", nil)
					return
				}
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-CSRF-Token, Idempotency-Key, X-Command-Generation, Authorization")
				w.WriteHeader(204)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
func contains(values []string, s string) bool {
	for _, v := range values {
		if s != "" && s == v {
			return true
		}
	}
	return false
}
func respond(w http.ResponseWriter, r *http.Request, status int, data any) {
	write(w, r, status, envelope{Data: data})
}
func failure(w http.ResponseWriter, r *http.Request, status int, code, message string, fields map[string]string) {
	write(w, r, status, envelope{Error: &apiError{Code: code, Message: message, Fields: fields}})
}
func write(w http.ResponseWriter, r *http.Request, status int, e envelope) {
	e.RequestID, _ = r.Context().Value(requestKey{}).(string)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(e); err != nil {
		slog.ErrorContext(r.Context(), "response write failed", "request_id", e.RequestID)
	}
}
