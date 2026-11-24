package api

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/go-chi/chi/v5"
)

type MediaPlayback interface {
	Grant(context.Context, identity.Session, string, media.PlaybackRequest) (media.PlaybackGrant, error)
}

type MediaOptions struct {
	Repository        media.Repository
	Playback          MediaPlayback
	PlaybackAvailable bool
	ChangesAvailable  bool
	CustomerOrigin    string
}

func MountMedia(router chi.Router, account *IdentityOptions, options *MediaOptions) {
	o := MediaOptions{}
	if options != nil {
		o = *options
	}
	router.Group(func(r chi.Router) {
		r.Use(livePrivate, productAuth(account, o.Repository), purchaseBudget)
		r.Get("/v1/batches/{batch_id}/recordings", o.list)
		r.Get("/v1/recordings/{id}", o.get)
		r.With(mediaMutation(account)).Post("/v1/recordings/{id}/playback-tokens", o.playback)
		r.Group(func(staff chi.Router) {
			staff.Use(liveRoles("admin", "super_admin", "instructor"))
			staff.Get("/v1/staff/recordings", o.staffList)
			staff.Get("/v1/staff/recordings/{id}", o.staffGet)
			staff.Get("/v1/media/operations/{key}", o.operation)
			staff.With(mediaMutation(account), liveRoles("super_admin")).Post("/v1/staff/recordings/{id}/{action}", o.change)
		})
	})
}

func mediaMutation(account *IdentityOptions) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, key := range []string{"Origin", "X-CSRF-Token", "Content-Type"} {
				if len(r.Header.Values(key)) > 1 {
					mediaError(w, r, media.ErrValidation)
					return
				}
			}
			productMutation(account)(next).ServeHTTP(w, r)
		})
	}
}

func mediaError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case financeIdentityError(err), errors.Is(err, identity.ErrTransaction):
		identityError(w, r, err)
	case errors.Is(err, media.ErrValidation):
		failure(w, r, 422, "validation", "Check the recording request fields.", nil)
	case errors.Is(err, media.ErrConflict):
		failure(w, r, 409, "operation_conflict", "This recording changed. Reload before continuing.", nil)
	case errors.Is(err, media.ErrNotFound):
		failure(w, r, 404, "not_found", "Recording not found.", nil)
	case errors.Is(err, media.ErrRemoved):
		failure(w, r, 410, "recording_removed", "This recording is no longer available.", nil)
	case errors.Is(err, media.ErrNotReady):
		failure(w, r, 409, "recording_not_ready", "This recording is not ready for playback.", nil)
	case errors.Is(err, media.ErrCapacity):
		failure(w, r, 503, "media_capacity", "Recording processing is waiting for capacity.", nil)
	case errors.Is(err, media.ErrRecovery), errors.Is(err, media.ErrPending), errors.Is(err, media.ErrProviderUncertain):
		failure(w, r, 503, "recovery_unavailable", "Keep the original request identifier and check its status.", nil)
	default:
		failure(w, r, 503, "media_unavailable", "Recordings are temporarily unavailable.", nil)
	}
}

func mediaText(value string, max int) bool {
	if !utf8.ValidString(value) || strings.TrimSpace(value) == "" || len(value) > max {
		return false
	}
	for _, c := range value {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

func mediaFilter(r *http.Request, staff bool) (media.Filter, error) {
	f := media.Filter{Limit: 20}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return f, media.ErrValidation
	}
	for key, values := range q {
		if len(values) != 1 || values[0] == "" {
			return f, media.ErrValidation
		}
		switch key {
		case "limit":
			f.Limit, err = strconv.Atoi(values[0])
			if err != nil || f.Limit < 1 || f.Limit > media.MaximumPageSize || strconv.Itoa(f.Limit) != values[0] {
				return f, media.ErrValidation
			}
		case "cursor":
			if !mediaText(values[0], 4096) {
				return f, media.ErrValidation
			}
			f.Cursor = values[0]
		case "batch_id", "class_id":
			if !staff || !purchaseID(values[0]) {
				return f, media.ErrValidation
			}
			if key == "batch_id" {
				f.BatchID = values[0]
			} else {
				f.ClassID = values[0]
			}
		default:
			return f, media.ErrValidation
		}
	}
	return f, nil
}

func mediaNoQuery(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		mediaError(w, r, media.ErrValidation)
		return false
	}
	return true
}

func (o MediaOptions) playbackReady() bool {
	if !o.PlaybackAvailable || nilLiveDependency(o.Playback) {
		return false
	}
	u, err := url.Parse(o.CustomerOrigin)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Host != u.Hostname() || u.String() != o.CustomerOrigin {
		return false
	}
	host := strings.TrimSuffix(strings.TrimPrefix(u.Host, "customer-"), ".cloudflarestream.com")
	if u.Host != "customer-"+host+".cloudflarestream.com" || host == "" || strings.HasPrefix(host, "-") || strings.HasSuffix(host, "-") {
		return false
	}
	for _, c := range host {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

func (o MediaOptions) recording(v media.Recording, filter media.Filter, staff bool) (media.Recording, bool) {
	if !purchaseID(v.ID) || !purchaseID(v.BatchID) || !purchaseID(v.ClassID) || v.Revision == 0 || v.Revision > media.MaximumSafeRevision ||
		v.ServerNow.IsZero() || !mediaText(v.Title, 4096) || !mediaState(v.State) || !mediaDuration(v.DurationSeconds) ||
		v.OperationID != nil && !purchaseID(*v.OperationID) || v.AvailableAt != nil && (v.AvailableAt.IsZero() || v.AvailableAt.After(v.ServerNow)) ||
		len(v.Parts) > media.MaximumParts || (filter.BatchID != "" && v.BatchID != filter.BatchID) || (filter.ClassID != "" && v.ClassID != filter.ClassID) {
		return media.Recording{}, false
	}
	if !staff && (!v.Visible || v.State == media.Removed || v.ExpiresAt == nil || !v.ExpiresAt.After(v.ServerNow)) {
		return media.Recording{}, false
	}
	if staff && v.ExpiresAt != nil {
		return media.Recording{}, false
	}
	if !staff || !o.ChangesAvailable {
		v.AllowedActions.Retry, v.AllowedActions.Recover, v.AllowedActions.SetVisibility, v.AllowedActions.Remove = false, false, false, false
	}
	play := !staff && o.playbackReady() && v.Visible && v.State != media.RemovalPending && v.State != media.Removed
	v.AllowedActions.Play = v.AllowedActions.Play && play
	parts := make([]media.Part, len(v.Parts))
	seen := make(map[string]bool, len(parts))
	for i, part := range v.Parts {
		if !purchaseID(part.ID) || seen[part.ID] || part.Generation == 0 || part.Generation > media.MaximumSafeRevision || !mediaState(part.State) || !mediaDuration(part.DurationSeconds) || part.Sequence < 0 || (i > 0 && part.Sequence <= parts[i-1].Sequence) {
			return media.Recording{}, false
		}
		seen[part.ID] = true
		part.AllowedActions.Play = part.AllowedActions.Play && play && part.State == media.Ready
		parts[i] = part
	}
	v.Parts = parts
	return v, true
}

func mediaState(state media.State) bool {
	switch state {
	case media.Discovered, media.Transferring, media.SourceVerified, media.CapacityBlocked, media.Encoding, media.Ready, media.Failed, media.RemovalPending, media.Removed:
		return true
	}
	return false
}

func mediaDuration(value *float64) bool {
	return value == nil || *value > 0 && !math.IsNaN(*value) && !math.IsInf(*value, 0)
}

func mediaLabel(value string) bool {
	return mediaText(value, 256) && !strings.ContainsAny(value, "\\/?&#=")
}

func mediaStaffStatus(v media.StaffRecording) bool {
	if !mediaLabel(v.SourceStatus) || !mediaLabel(v.RecoveryStatus) || v.BlockerCode != nil && !mediaLabel(*v.BlockerCode) ||
		v.ReplacementID != nil && (!purchaseID(*v.ReplacementID) || *v.ReplacementID == v.ID) {
		return false
	}
	if v.RemedyReference != nil {
		if len(*v.RemedyReference) < 1 || len(*v.RemedyReference) > 128 {
			return false
		}
		for _, c := range *v.RemedyReference {
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
				return false
			}
		}
	}
	return true
}

func mediaCursor(cursor *string, previous string) bool {
	return cursor == nil || mediaText(*cursor, 4096) && *cursor != previous
}

func (o MediaOptions) list(w http.ResponseWriter, r *http.Request) {
	f, err := mediaFilter(r, false)
	f.BatchID = chi.URLParam(r, "batch_id")
	if err != nil || !purchaseID(f.BatchID) {
		mediaError(w, r, media.ErrValidation)
		return
	}
	v, err := o.Repository.List(r.Context(), productSession(r), f)
	if err != nil {
		mediaError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if len(v.Recordings) > f.Limit || v.ServerNow.IsZero() || !mediaCursor(v.NextCursor, f.Cursor) {
		mediaError(w, r, media.ErrRecovery)
		return
	}
	rows := make([]media.Recording, len(v.Recordings))
	seen := map[string]bool{}
	for i, row := range v.Recordings {
		current, ok := o.recording(row, f, false)
		if !ok || seen[row.ID] {
			mediaError(w, r, media.ErrRecovery)
			return
		}
		seen[row.ID], rows[i] = true, current
	}
	v.Recordings = rows
	respond(w, r, 200, v)
}

func (o MediaOptions) get(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok || !mediaNoQuery(w, r) {
		return
	}
	v, err := o.Repository.Get(r.Context(), productSession(r), id)
	if err != nil {
		mediaError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	v, ok = o.recording(v, media.Filter{}, false)
	if !ok || v.ID != id {
		mediaError(w, r, media.ErrRecovery)
		return
	}
	respond(w, r, 200, v)
}

func (o MediaOptions) staffList(w http.ResponseWriter, r *http.Request) {
	o.ChangesAvailable = o.ChangesAvailable && r.Context().Value(authContextKey{}).(identityContext).Account.Role == "super_admin"
	f, err := mediaFilter(r, true)
	if err != nil {
		mediaError(w, r, err)
		return
	}
	v, err := o.Repository.StaffList(r.Context(), productSession(r), f)
	if err != nil {
		mediaError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if len(v.Recordings) > f.Limit || v.ServerNow.IsZero() || !mediaCursor(v.NextCursor, f.Cursor) {
		mediaError(w, r, media.ErrRecovery)
		return
	}
	rows := make([]media.StaffRecording, len(v.Recordings))
	seen := map[string]bool{}
	for i, row := range v.Recordings {
		current, ok := o.recording(row.Recording, f, true)
		if !ok || !mediaStaffStatus(row) || seen[row.ID] {
			mediaError(w, r, media.ErrRecovery)
			return
		}
		row.Recording = current
		seen[row.ID], rows[i] = true, row
	}
	v.Recordings = rows
	respond(w, r, 200, v)
}

func (o MediaOptions) staffGet(w http.ResponseWriter, r *http.Request) {
	o.ChangesAvailable = o.ChangesAvailable && r.Context().Value(authContextKey{}).(identityContext).Account.Role == "super_admin"
	id, ok := livePathID(w, r, "id")
	if !ok || !mediaNoQuery(w, r) {
		return
	}
	v, err := o.Repository.StaffGet(r.Context(), productSession(r), id)
	if err != nil {
		mediaError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	v.Recording, ok = o.recording(v.Recording, media.Filter{}, true)
	if !ok || !mediaStaffStatus(v) || v.ID != id {
		mediaError(w, r, media.ErrRecovery)
		return
	}
	respond(w, r, 200, v)
}

func validMediaOperation(v live.Operation, key string) bool {
	switch v.Kind {
	case media.OperationVisibility, media.OperationRetry, media.OperationRecover, media.OperationRemove:
	default:
		return false
	}
	if !purchaseID(key) || v.OperationID != key || (v.ResourceKind != nil && *v.ResourceKind != media.OperationResource) ||
		(v.ResourceID != nil && (!purchaseID(*v.ResourceID) || v.ResourceKind == nil)) {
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

func (o MediaOptions) operation(w http.ResponseWriter, r *http.Request) {
	key, ok := livePathID(w, r, "key")
	if !ok || !mediaNoQuery(w, r) {
		return
	}
	o.receipt(w, r, key, "", "", false)
}

func (o MediaOptions) receipt(w http.ResponseWriter, r *http.Request, key, kind, target string, mutation bool) {
	if !liveContext(w, r) {
		return
	}
	v, err := o.Repository.Operation(r.Context(), productSession(r), key)
	if err != nil {
		mediaError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if !validMediaOperation(v, key) || kind != "" && v.Kind != kind || target != "" && (v.ResourceID == nil || *v.ResourceID != target) {
		mediaError(w, r, media.ErrRecovery)
		return
	}
	status := 200
	if mutation && v.Status == "pending" {
		status = 202
	}
	respond(w, r, status, v)
}

type mediaChangeFields struct {
	Action           string `json:"action"`
	ExpectedRevision uint64 `json:"expected_revision"`
	Reason           string `json:"reason"`
}

func mediaChangeBody(w http.ResponseWriter, r *http.Request) (media.ChangeRequest, bool) {
	var out media.ChangeRequest
	var fields mediaChangeFields
	switch chi.URLParam(r, "action") {
	case "visibility":
		var in struct {
			mediaChangeFields
			Visible bool `json:"visible"`
		}
		if !decodeLiveBody(w, r, &in) {
			return out, false
		}
		fields, out.Visible = in.mediaChangeFields, &in.Visible
	case "retry", "recover":
		if !decodeLiveBody(w, r, &fields) {
			return out, false
		}
	case "remove":
		var in struct {
			mediaChangeFields
			RemedyReference string  `json:"remedy_reference"`
			ReplacementID   *string `json:"replacement_id"`
		}
		if !decodeLiveBody(w, r, &in) {
			return out, false
		}
		fields, out.RemedyReference, out.ReplacementID = in.mediaChangeFields, &in.RemedyReference, in.ReplacementID
	default:
		mediaError(w, r, media.ErrValidation)
		return out, false
	}
	out.Action, out.ExpectedRevision, out.Reason = fields.Action, fields.ExpectedRevision, fields.Reason
	return out, true
}

func (o MediaOptions) change(w http.ResponseWriter, r *http.Request) {
	if !o.ChangesAvailable {
		mediaError(w, r, media.ErrUnavailable)
		return
	}
	id, ok := livePathID(w, r, "id")
	if !ok || !mediaNoQuery(w, r) {
		return
	}
	key, ok := liveKey(w, r)
	if !ok {
		return
	}
	in, ok := mediaChangeBody(w, r)
	if !ok {
		return
	}
	if media.ValidateChange(id, in) != nil || in.Action != chi.URLParam(r, "action") {
		mediaError(w, r, media.ErrValidation)
		return
	}
	if !liveContext(w, r) {
		return
	}
	kind, _ := media.OperationKind(in.Action)
	// Change uses recording ID then the immutable idempotency key.
	_, err := o.Repository.Change(r.Context(), productSession(r), id, key, in)
	uncertain := errors.Is(err, media.ErrPending) || errors.Is(err, media.ErrRecovery) || errors.Is(err, media.ErrProviderUncertain)
	if err != nil && (!uncertain || financeIdentityError(err) || errors.Is(err, identity.ErrTransaction) || errors.Is(err, media.ErrValidation) || errors.Is(err, media.ErrConflict) || errors.Is(err, media.ErrNotFound) || errors.Is(err, media.ErrRemoved)) {
		mediaError(w, r, err)
		return
	}
	o.receipt(w, r, key, kind, id, true)
}

func (o MediaOptions) playback(w http.ResponseWriter, r *http.Request) {
	if !o.playbackReady() {
		mediaError(w, r, media.ErrUnavailable)
		return
	}
	id, ok := livePathID(w, r, "id")
	if !ok || !mediaNoQuery(w, r) {
		return
	}
	var in media.PlaybackRequest
	if !decodeLiveBody(w, r, &in) {
		return
	}
	if media.ValidatePlayback(in) != nil {
		mediaError(w, r, media.ErrValidation)
		return
	}
	if !liveContext(w, r) {
		return
	}
	v, err := o.Playback.Grant(r.Context(), productSession(r), id, in)
	if err != nil {
		mediaError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if v.RecordingID != id || v.PartID != in.PartID || v.RecordingRevision != in.ExpectedRevision || v.Generation != in.ExpectedGeneration ||
		v.IssuedAt.IsZero() || v.IssuedAt.After(v.ServerNow) || !v.ServerNow.Before(v.ExpiresAt) || !v.RenewAfter.After(v.IssuedAt) ||
		!v.RenewAfter.Before(v.ExpiresAt) || v.ExpiresAt.Sub(v.IssuedAt) > media.PlaybackLifetime || !o.playerURL(v.PlayerURL) {
		mediaError(w, r, media.ErrPlayback)
		return
	}
	respond(w, r, 200, v)
}

func (o MediaOptions) playerURL(value string) bool {
	if len(value) > 8192 || !strings.HasPrefix(value, o.CustomerOrigin+"/") || !strings.HasSuffix(value, "/iframe") {
		return false
	}
	token := strings.TrimSuffix(strings.TrimPrefix(value, o.CustomerOrigin+"/"), "/iframe")
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for _, c := range part {
			if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' {
				return false
			}
		}
	}
	return true
}
