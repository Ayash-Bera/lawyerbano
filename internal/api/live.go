package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/mail"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/go-chi/chi/v5"
)

func (o *LiveOptions) mount(router chi.Router, account *IdentityOptions, effects ...func(context.Context) error) {
	if o == nil || nilLiveDependency(o.Repository) || !liveIdentityReady(account) {
		return
	}
	router.Group(func(r chi.Router) {
		r.Use(livePrivate, purchaseBudget, account.authenticate)
		r.Get(liveOperationPath, o.operation)
		r.Get(livePermitPath, o.permit)
		r.Get(liveActivityPath, o.activity)
		r.Group(func(writes chi.Router) {
			writes.Use(account.mutation, liveWritable(o.Enabled, o.Repository.CheckHistory, effects...))
			writes.Post(liveIssuePermitPath, o.issuePermit)
			writes.With(liveRoles("student", "instructor", "super_admin")).Post(liveRedeemPermitPath, o.redeem)
		})
		r.Group(func(teaching chi.Router) {
			teaching.Use(account.mutation, liveRoles("instructor", "super_admin"), liveWritable(o.Enabled, o.Repository.CheckHistory, effects...))
			teaching.Post(liveTeachingPath, o.teaching)
			teaching.Post(liveRemovalsPath, o.removal)
			teaching.Post(liveRemovalAuthorizationPath, o.authorizeRemoval)
			teaching.Post(liveRemovalEvidencePath, o.removalEvidence)
		})
	})
}
func nilLiveDependency(v any) bool {
	if v == nil {
		return true
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return r.IsNil()
	}
	return false
}
func liveIdentityReady(a *IdentityOptions) bool {
	return a != nil && !nilLiveDependency(a.Service) && !nilLiveDependency(a.Accounts)
}
func livePrivate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if liveContext(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}
func liveContext(w http.ResponseWriter, r *http.Request) bool {
	if r.Context().Err() != nil {
		liveError(w, r, r.Context().Err())
		return false
	}
	if effects, ok := r.Context().Value(liveEffectKey{}).([]func(context.Context) error); ok {
		if err := liveEffects(r.Context(), effects); err != nil {
			liveError(w, r, err)
			return false
		}
	}
	return true
}

type liveEffectKey struct{}

func liveEffects(ctx context.Context, effects []func(context.Context) error) error {
	for _, check := range effects {
		if check != nil {
			if err := check(ctx); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}
func liveRoles(roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a := r.Context().Value(authContextKey{}).(identityContext).Account
			allowed := false
			for _, role := range roles {
				allowed = allowed || role == a.Role
			}
			if !allowed || !a.ProfileComplete || !a.EmailVerified {
				identityError(w, r, identity.ErrForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
func liveWritable(enabled bool, history func(context.Context) error, effects ...func(context.Context) error) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !enabled {
				liveError(w, r, live.ErrUnavailable)
				return
			}
			if !liveContext(w, r) {
				return
			}
			if err := history(r.Context()); err != nil {
				liveError(w, r, errors.Join(live.ErrRecovery, err))
				return
			}
			if len(effects) > 0 {
				r = r.WithContext(context.WithValue(r.Context(), liveEffectKey{}, effects))
			}
			if liveContext(w, r) {
				next.ServeHTTP(w, r)
			}
		})
	}
}
func liveError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case financeIdentityError(err), errors.Is(err, identity.ErrTransaction):
		identityError(w, r, err)
	case errors.Is(err, live.ErrValidation):
		failure(w, r, 422, "validation", "Use supported live-class fields and valid identifiers.", nil)
	case errors.Is(err, live.ErrConflict):
		failure(w, r, 409, "operation_conflict", "Check the original request and reload the current resource.", nil)
	case errors.Is(err, live.ErrNotFound):
		failure(w, r, 404, "not_found", "Live resource not found.", nil)
	case errors.Is(err, live.ErrPermitExpired):
		failure(w, r, 410, "permit_expired", "This live permit expired.", nil)
	case errors.Is(err, live.ErrPermitConsumed):
		failure(w, r, 409, "permit_consumed", "This live permit has already been consumed.", nil)
	case errors.Is(err, live.ErrRegistrationPending):
		failure(w, r, 503, "registration_pending", "Live registration is pending.", nil)
	case errors.Is(err, live.ErrRecovery), errors.Is(err, checkout.ErrPending):
		failure(w, r, 503, "recovery_unavailable", "Keep the original request identifier and check its status.", nil)
	default:
		failure(w, r, 503, "live_unavailable", "Live access is temporarily unavailable.", nil)
	}
}
func liveKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	if len(r.Header.Values("Idempotency-Key")) != 1 {
		liveError(w, r, live.ErrValidation)
		return "", false
	}
	key := r.Header.Get("Idempotency-Key")
	if !purchaseID(key) {
		liveError(w, r, live.ErrValidation)
		return "", false
	}
	return key, true
}
func livePathID(w http.ResponseWriter, r *http.Request, name string) (string, bool) {
	id := chi.URLParam(r, name)
	if !purchaseID(id) {
		liveError(w, r, live.ErrValidation)
		return "", false
	}
	return id, true
}
func liveProse(s string, min, max int) bool {
	n := utf8.RuneCountInString(s)
	return utf8.ValidString(s) && n >= min && n <= max && !strings.ContainsRune(s, 0) && strings.TrimSpace(s) != ""
}

// Check decoded keys before struct decoding can accept aliases or overwrite values.
func decodeLiveBody(w http.ResponseWriter, r *http.Request, out any) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		failure(w, r, 415, "unsupported_media_type", "Use application/json.", nil)
		return false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			failure(w, r, 413, "body_too_large", "Request exceeds 16 KiB.", nil)
		} else {
			liveError(w, r, live.ErrValidation)
		}
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	token, err := d.Token()
	if err != nil || token != json.Delim('{') || !utf8.Valid(raw) {
		liveError(w, r, live.ErrValidation)
		return false
	}
	fields := map[string]reflect.Type{}
	liveJSONFields(reflect.TypeOf(out).Elem(), fields)
	seen := map[string]bool{}
	for d.More() {
		keyToken, keyErr := d.Token()
		key, ok := keyToken.(string)
		field, known := fields[key]
		if keyErr != nil || !ok || seen[key] || !known {
			liveError(w, r, live.ErrValidation)
			return false
		}
		seen[key] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || (bytes.Equal(bytes.TrimSpace(value), []byte("null")) && field.Kind() != reflect.Ptr) {
			liveError(w, r, live.ErrValidation)
			return false
		}
	}
	if _, err = d.Token(); err != nil {
		liveError(w, r, live.ErrValidation)
		return false
	}
	if _, err = d.Token(); err != io.EOF {
		liveError(w, r, live.ErrValidation)
		return false
	}
	for key, field := range fields {
		if field.Kind() == reflect.Bool && !seen[key] {
			liveError(w, r, live.ErrValidation)
			return false
		}
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		liveError(w, r, live.ErrValidation)
		return false
	}
	return true
}
func liveJSONFields(t reflect.Type, out map[string]reflect.Type) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous {
			liveJSONFields(f.Type, out)
			continue
		}
		name := strings.Split(f.Tag.Get("json"), ",")[0]
		if name != "" && name != "-" {
			out[name] = f.Type
		}
	}
}

func liveOperationResource(kind string) string {
	switch kind {
	case "host_change", "host_facts", "host_readiness":
		return "host"
	case "schedule_change", "schedule_dispatch", "schedule_result", "teaching_change", "recording_alert":
		return "class"
	case "permit_issue", "permit_consume":
		return "permit"
	case "registration_request", "registration_dispatch", "registration_result":
		return "registration"
	case "removal_request", "removal_evidence":
		return "participant"
	case "webhook_apply":
		return "webhook"
	}
	return ""
}
func validLiveOperation(v live.Operation, key string) bool {
	resource := liveOperationResource(v.Kind)
	if !purchaseID(key) || v.OperationID != key || resource == "" || (v.ResourceID != nil && !purchaseID(*v.ResourceID)) || (v.ResourceKind != nil && *v.ResourceKind != resource) {
		return false
	}
	switch v.Status {
	case "confirmed":
		return v.ResourceID != nil && v.ResourceKind != nil && v.ErrorCode == nil
	case "pending":
		return v.ErrorCode == nil
	case "rejected":
		if v.ErrorCode == nil || len(*v.ErrorCode) < 1 || len(*v.ErrorCode) > 64 {
			return false
		}
		for _, c := range *v.ErrorCode {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
				return false
			}
		}
		return true
	}
	return false
}
func liveOperationResponse(w http.ResponseWriter, r *http.Request, read func(context.Context, identity.Session, string) (live.Operation, error), key, kind, resource, target string, status int, mutationErr error) {
	uncertain := errors.Is(mutationErr, checkout.ErrPending) || errors.Is(mutationErr, live.ErrRecovery)
	if mutationErr != nil && (!uncertain || financeIdentityError(mutationErr) || errors.Is(mutationErr, identity.ErrTransaction) || errors.Is(mutationErr, live.ErrNotFound) || errors.Is(mutationErr, live.ErrConflict)) {
		liveError(w, r, mutationErr)
		return
	}
	if !liveContext(w, r) {
		return
	}
	v, err := read(r.Context(), liveSession(r), key)
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if !validLiveOperation(v, key) || v.Kind != kind || (v.ResourceKind != nil && *v.ResourceKind != resource) || (v.ResourceID != nil && *v.ResourceID != target) {
		liveError(w, r, live.ErrRecovery)
		return
	}
	if uncertain || v.Status == "pending" {
		status = 202
	}
	if v.Status == "rejected" {
		status = 200
	}
	respond(w, r, status, v)
}
func (o *LiveOptions) operation(w http.ResponseWriter, r *http.Request) {
	key, ok := livePathID(w, r, "key")
	if !ok {
		return
	}
	v, err := o.Repository.Operation(r.Context(), liveSession(r), key)
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if !validLiveOperation(v, key) {
		liveError(w, r, live.ErrRecovery)
		return
	}
	respond(w, r, 200, v)
}
func validLivePermit(v live.Permit, id string) bool {
	return v.ID == id && purchaseID(v.ClassID) && v.ClassRevision > 0 && (v.Purpose == "join" || v.Purpose == "start") && (v.Status == "issued" || v.Status == "consumed" || v.Status == "expired" || v.Status == "pending" || v.Status == "denied") && !v.ExpiresAt.IsZero()
}
func (o *LiveOptions) permit(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	v, err := o.Repository.Permit(r.Context(), liveSession(r), id)
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if !validLivePermit(v, id) {
		liveError(w, r, live.ErrRecovery)
		return
	}
	respond(w, r, 200, v)
}
func (o *LiveOptions) issuePermit(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	key, ok := liveKey(w, r)
	if !ok {
		return
	}
	var in live.PermitRequest
	if !decodeLiveBody(w, r, &in) {
		return
	}
	if in.ExpectedRevision == 0 || (in.Purpose != "join" && in.Purpose != "start") {
		liveError(w, r, live.ErrValidation)
		return
	}
	a := r.Context().Value(authContextKey{}).(identityContext).Account
	if !a.EmailVerified || !a.ProfileComplete || (in.Purpose == "join" && a.Role != "student") || (in.Purpose == "start" && a.Role != "instructor" && a.Role != "super_admin") {
		identityError(w, r, identity.ErrForbidden)
		return
	}
	if !liveContext(w, r) {
		return
	}
	_, err := o.Repository.IssuePermit(r.Context(), liveSession(r), key, id, in)
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	v, err := o.Repository.Permit(r.Context(), liveSession(r), key)
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if !validLivePermit(v, key) || v.ClassID != id || v.ClassRevision != in.ExpectedRevision || v.Purpose != in.Purpose {
		liveError(w, r, live.ErrRecovery)
		return
	}
	var stateError error
	switch v.Status {
	case "pending":
		stateError = live.ErrRecovery
	case "denied":
		stateError = identity.ErrForbidden
	case "consumed":
		stateError = live.ErrPermitConsumed
	case "expired":
		stateError = live.ErrPermitExpired
	}
	if stateError != nil {
		liveError(w, r, stateError)
		return
	}
	respond(w, r, 201, v)
}
func (o *LiveOptions) redeem(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	var in struct{}
	if !decodeLiveBody(w, r, &in) {
		return
	}
	if nilLiveDependency(o.Credentials) {
		liveError(w, r, live.ErrUnavailable)
		return
	}
	if !liveContext(w, r) {
		return
	}
	v, err := o.Credentials.Redeem(r.Context(), liveSession(r), id)
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	current, err := o.Repository.LoadConsumedPermit(r.Context(), liveSession(r), id)
	if err != nil {
		liveError(w, r, err)
		return
	}
	if r.Context().Err() != nil {
		liveError(w, r, r.Context().Err())
		return
	}
	role := r.Context().Value(authContextKey{}).(identityContext).Account.Role
	session := liveSession(r)
	if !validJoinCredentials(v, role) || current.PermitID != id || current.AccountID != session.Account.ID || current.SessionID != session.ID ||
		current.ClassID != v.ClassID || current.ClassRevision != v.ClassRevision || current.MeetingID != v.MeetingNumber || current.Email != v.UserEmail || current.DisplayName != v.UserName ||
		!((current.Purpose == "join" && v.Role == "student") || (current.Purpose == "start" && v.Role == "host")) {
		liveError(w, r, live.ErrRecovery)
		return
	}
	now := time.Now()
	if current.ConsumedAt.IsZero() || current.ConsumedAt.After(now) || current.PermitExpiresAt.Sub(current.ConsumedAt) <= 0 || current.PermitExpiresAt.Sub(current.ConsumedAt) > live.PermitLifetime {
		liveError(w, r, live.ErrRecovery)
		return
	}
	if !now.Before(current.PermitExpiresAt) {
		liveError(w, r, live.ErrPermitExpired)
		return
	}
	// The repository just checked authority after waits; release must not add another blocking proof.
	if (o.releaseReady != nil && !o.releaseReady()) || r.Context().Err() != nil {
		liveError(w, r, live.ErrRecovery)
		return
	}
	respond(w, r, 200, v)
}
func liveByteText(value string, min, max int) bool {
	if !utf8.ValidString(value) || len(value) < min || len(value) > max {
		return false
	}
	for _, c := range value {
		if c < 32 || (c >= 127 && c <= 159) {
			return false
		}
	}
	return true
}
func validJoinCredentials(v live.JoinCredentials, role string) bool {
	raw, err := json.Marshal(v)
	if err != nil || len(raw) > 64<<10 {
		return false
	}
	if !purchaseID(v.ClassID) || v.ClassRevision == 0 || v.ExpiresAt.IsZero() || !v.ExpiresAt.After(time.Now()) || len(v.MeetingNumber) < 9 || len(v.MeetingNumber) > 11 || v.MeetingNumber[0] == '0' {
		return false
	}
	for _, c := range v.MeetingNumber {
		if c < '0' || c > '9' {
			return false
		}
	}
	if !liveByteText(v.SDKKey, 1, 4096) || !liveByteText(v.Signature, 1, 16384) || !liveByteText(v.Password, 0, 128) || !liveProse(v.UserName, 1, 200) || !liveByteText(v.UserName, 1, 800) || !liveByteText(v.UserEmail, 1, 320) {
		return false
	}
	for _, c := range v.UserEmail {
		if c < 33 || c > 126 {
			return false
		}
	}
	address, err := mail.ParseAddress(v.UserEmail)
	if err != nil || address.Address != v.UserEmail || address.Name != "" {
		return false
	}
	switch v.Role {
	case "student":
		return role == "student" && v.ZAK == nil && v.RegistrantToken != nil && liveByteText(*v.RegistrantToken, 1, 8192) && v.RegistrationStatus == "approved"
	case "host":
		return (role == "instructor" || role == "super_admin") && v.RegistrantToken == nil && v.ZAK != nil && liveByteText(*v.ZAK, 1, 8192) && v.RegistrationStatus == "not_required"
	}
	return false
}
func (o *LiveOptions) activity(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	v, err := o.Repository.Activity(r.Context(), liveSession(r), id)
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if v.ClassID != id || v.ClassRevision == 0 {
		liveError(w, r, live.ErrRecovery)
		return
	}
	for _, b := range v.Boundaries {
		if b.ClassID != id {
			liveError(w, r, live.ErrRecovery)
			return
		}
	}
	for _, p := range v.Participants {
		if p.ClassID != id {
			liveError(w, r, live.ErrRecovery)
			return
		}
	}
	for _, i := range v.Incidents {
		if i.ClassID != id {
			liveError(w, r, live.ErrRecovery)
			return
		}
	}
	if v.Boundaries == nil {
		v.Boundaries = []live.TeachingBoundary{}
	}
	if v.Participants == nil {
		v.Participants = []live.Participant{}
	}
	if v.Incidents == nil {
		v.Incidents = []live.Incident{}
	}
	respond(w, r, 200, v)
}
func (o *LiveOptions) teaching(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	key, ok := liveKey(w, r)
	if !ok {
		return
	}
	var in live.TeachingRequest
	if !decodeLiveBody(w, r, &in) {
		return
	}
	if in.ExpectedRevision == 0 || !liveProse(in.Reason, 3, 500) || (in.Action != "start" && in.Action != "pause" && in.Action != "resume" && in.Action != "end") {
		liveError(w, r, live.ErrValidation)
		return
	}
	if !liveContext(w, r) {
		return
	}
	_, err := o.Repository.ChangeTeaching(r.Context(), liveSession(r), key, id, in)
	liveOperationResponse(w, r, o.Repository.Operation, key, "teaching_change", "class", id, 200, err)
}
func (o *LiveOptions) removal(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	key, ok := liveKey(w, r)
	if !ok {
		return
	}
	var in live.RemovalRequest
	if !decodeLiveBody(w, r, &in) {
		return
	}
	if in.ExpectedRevision == 0 || !purchaseID(in.ParticipantID) || !liveProse(in.Reason, 3, 500) {
		liveError(w, r, live.ErrValidation)
		return
	}
	if !liveContext(w, r) {
		return
	}
	_, err := o.Repository.RequestRemoval(r.Context(), liveSession(r), key, id, in)
	liveOperationResponse(w, r, o.Repository.Operation, key, "removal_request", "participant", in.ParticipantID, 200, err)
}
func (o *LiveOptions) authorizeRemoval(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	original, ok := livePathID(w, r, "key")
	if !ok {
		return
	}
	var in struct{}
	if !decodeLiveBody(w, r, &in) {
		return
	}
	if !liveContext(w, r) {
		return
	}
	v, err := o.Repository.AuthorizeRemoval(r.Context(), liveSession(r), id, original)
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if v.ClassID != id || v.OperationID != original || v.ClassRevision == 0 || !purchaseID(v.ParticipantID) || v.SDKUserID <= 0 || !liveByteText(v.OccurrenceID, 1, 2048) || !v.ExpiresAt.After(time.Now()) {
		liveError(w, r, live.ErrRecovery)
		return
	}
	respond(w, r, 200, v)
}
func (o *LiveOptions) removalEvidence(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	original, ok := livePathID(w, r, "key")
	if !ok {
		return
	}
	key, ok := liveKey(w, r)
	if !ok {
		return
	}
	var in live.RemovalEvidence
	if !decodeLiveBody(w, r, &in) {
		return
	}
	if in.ExpectedRevision == 0 || !purchaseID(in.ParticipantID) || (in.Outcome != "sdk_acknowledged" && in.Outcome != "sdk_failed") {
		liveError(w, r, live.ErrValidation)
		return
	}
	if !liveContext(w, r) {
		return
	}
	_, err := o.Repository.RecordRemovalEvidence(r.Context(), liveSession(r), id, original, key, in)
	liveOperationResponse(w, r, o.Repository.Operation, key, "removal_evidence", "participant", in.ParticipantID, 200, err)
}
