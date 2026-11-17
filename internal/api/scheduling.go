package api

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/go-chi/chi/v5"
)

func (o *SchedulingOptions) mount(router chi.Router, account *IdentityOptions, liveEnabled bool, effects ...func(context.Context) error) {
	if o == nil || nilLiveDependency(o.Repository) || !liveIdentityReady(account) {
		return
	}
	router.Group(func(r chi.Router) {
		r.Use(livePrivate, purchaseBudget, account.authenticate)
		r.Get(classesPath, func(w http.ResponseWriter, r *http.Request) { o.classList(w, r, false, liveEnabled, effects...) })
		r.Get(classPath, func(w http.ResponseWriter, r *http.Request) { o.classDetail(w, r, false, liveEnabled, effects...) })
		r.Group(func(staff chi.Router) {
			staff.Use(staffOnly(false))
			staff.Get(staffClassesPath, func(w http.ResponseWriter, r *http.Request) { o.classList(w, r, true, liveEnabled, effects...) })
			staff.Get(staffClassPath, func(w http.ResponseWriter, r *http.Request) { o.classDetail(w, r, true, liveEnabled, effects...) })
			staff.Get(staffHostsPath, o.hostList)
			staff.Get(staffHostPath, o.hostDetail)
			staff.Group(func(write chi.Router) {
				write.Use(account.mutation, staffOnly(true), liveWritable(o.Enabled, o.Repository.CheckHistory, effects...))
				write.Post(staffCreateClassPath, o.createClass)
				write.Post(staffClassActionPath, o.changeClass)
				write.Post(staffHostsPath, func(w http.ResponseWriter, r *http.Request) { o.changeHost(w, r, true) })
				write.Post(staffHostPath, func(w http.ResponseWriter, r *http.Request) { o.changeHost(w, r, false) })
				write.Post(staffHostReadinessPath, o.hostReadiness)
			})
		})
	})
}

func schedulePage(w http.ResponseWriter, r *http.Request) (int, string, bool) {
	q := r.URL.Query()
	limit := 20
	var err error
	if len(q["limit"]) > 1 || len(q["cursor"]) > 1 {
		liveError(w, r, live.ErrValidation)
		return 0, "", false
	}
	if raw, exists := q["limit"]; exists {
		limit, err = strconv.Atoi(raw[0])
	}
	cursor := q.Get("cursor")
	if err != nil || limit < 1 || limit > 100 || (cursor != "" && !purchaseID(cursor)) {
		liveError(w, r, live.ErrValidation)
		return 0, "", false
	}
	return limit, cursor, true
}

func scheduleFilter(w http.ResponseWriter, r *http.Request) (scheduling.ClassFilter, bool) {
	limit, cursor, ok := schedulePage(w, r)
	if !ok {
		return scheduling.ClassFilter{}, false
	}
	q := r.URL.Query()
	v := scheduling.ClassFilter{Limit: limit, Cursor: cursor, BatchID: q.Get("batch_id")}
	valid := len(q["batch_id"]) <= 1 && len(q["from"]) <= 1 && len(q["to"]) <= 1 && (v.BatchID == "" || purchaseID(v.BatchID))
	from, to := q.Get("from"), q.Get("to")
	if from != "" || to != "" {
		var a, b error
		v.From, a = time.Parse(time.RFC3339, from)
		v.To, b = time.Parse(time.RFC3339, to)
		valid = valid && a == nil && b == nil && !v.From.IsZero() && !v.To.IsZero() && v.To.After(v.From)
	}
	if !valid {
		liveError(w, r, live.ErrValidation)
		return scheduling.ClassFilter{}, false
	}
	return v, true
}

func (o *SchedulingOptions) classActions(v scheduling.Class, r *http.Request, ready, liveEnabled bool) scheduling.Class {
	a := r.Context().Value(authContextKey{}).(identityContext).Account
	eligible := ready && a.ProfileComplete && a.EmailVerified && v.OperationStatus == "confirmed"
	if !eligible || !o.Enabled || a.Role != "super_admin" {
		v.AllowedActions.Reschedule = false
		v.AllowedActions.Cancel = false
		v.AllowedActions.Replace = false
		v.AllowedActions.Substitute = false
		v.AllowedActions.Reconcile = false
	}
	if !eligible || !liveEnabled || a.Role != "student" {
		v.AllowedActions.Join = false
	}
	if !eligible || !liveEnabled || (a.Role != "instructor" && a.Role != "super_admin") {
		v.AllowedActions.Start = false
		v.AllowedActions.Teach = false
	}
	if v.Blockers == nil {
		v.Blockers = []string{}
	}
	return v
}
func (o *SchedulingOptions) classList(w http.ResponseWriter, r *http.Request, staff, liveEnabled bool, effects ...func(context.Context) error) {
	filter, ok := scheduleFilter(w, r)
	if !ok {
		return
	}
	session := liveSession(r)
	ready := o.Repository.CheckHistory(r.Context()) == nil
	if !liveContext(w, r) {
		return
	}
	var v scheduling.ClassPage
	var err error
	if staff {
		v, err = o.Repository.StaffClasses(r.Context(), session, filter)
	} else {
		v, err = o.Repository.Classes(r.Context(), session, filter)
	}
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if len(v.Classes) > 100 || (v.NextCursor != nil && !purchaseID(*v.NextCursor)) {
		liveError(w, r, live.ErrRecovery)
		return
	}
	if v.Classes == nil {
		v.Classes = []scheduling.Class{}
	}
	ready = ready && liveEffects(r.Context(), effects) == nil
	if !liveContext(w, r) {
		return
	}
	for i := range v.Classes {
		v.Classes[i] = o.classActions(v.Classes[i], r, ready, liveEnabled)
	}
	respond(w, r, 200, v)
}
func (o *SchedulingOptions) classDetail(w http.ResponseWriter, r *http.Request, staff, liveEnabled bool, effects ...func(context.Context) error) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	ready := o.Repository.CheckHistory(r.Context()) == nil
	if !liveContext(w, r) {
		return
	}
	var v scheduling.Class
	var err error
	if staff {
		v, err = o.Repository.StaffClass(r.Context(), liveSession(r), id)
	} else {
		v, err = o.Repository.Class(r.Context(), liveSession(r), id)
	}
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if v.ID != id {
		liveError(w, r, live.ErrRecovery)
		return
	}
	ready = ready && liveEffects(r.Context(), effects) == nil
	if !liveContext(w, r) {
		return
	}
	respond(w, r, 200, o.classActions(v, r, ready, liveEnabled))
}
func (o *SchedulingOptions) hostList(w http.ResponseWriter, r *http.Request) {
	limit, cursor, ok := schedulePage(w, r)
	if !ok {
		return
	}
	v, err := o.Repository.Hosts(r.Context(), liveSession(r), cursor, limit)
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if len(v.Hosts) > 100 || (v.NextCursor != nil && !purchaseID(*v.NextCursor)) {
		liveError(w, r, live.ErrRecovery)
		return
	}
	if v.Hosts == nil {
		v.Hosts = []scheduling.HostAccount{}
	}
	respond(w, r, 200, v)
}
func (o *SchedulingOptions) hostDetail(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	v, err := o.Repository.Host(r.Context(), liveSession(r), id)
	if err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	if v.ID != id {
		liveError(w, r, live.ErrRecovery)
		return
	}
	respond(w, r, 200, v)
}
func (o *SchedulingOptions) createClass(w http.ResponseWriter, r *http.Request) {
	batch, ok := livePathID(w, r, "batch_id")
	if !ok {
		return
	}
	key, ok := liveKey(w, r)
	if !ok {
		return
	}
	var in scheduling.CreateRequest
	if !decodeLiveBody(w, r, &in) {
		return
	}
	c := scheduling.Change{OperationID: key, Kind: "create", BatchID: batch, Proposal: in.Proposal, Reason: in.Reason}
	o.submitClass(w, r, c, key, 201)
}
func (o *SchedulingOptions) changeClass(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	key, ok := liveKey(w, r)
	if !ok {
		return
	}
	c := scheduling.Change{OperationID: key, ClassID: id, Kind: chi.URLParam(r, "action")}
	target := id
	switch c.Kind {
	case "reschedule":
		var in scheduling.RescheduleRequest
		if !decodeLiveBody(w, r, &in) {
			return
		}
		c.Proposal, c.ExpectedRevision, c.Reason = in.Proposal, in.ExpectedRevision, in.Reason
	case "replace":
		var in scheduling.ReplaceRequest
		if !decodeLiveBody(w, r, &in) {
			return
		}
		c.Proposal, c.ExpectedRevision, c.Reason = in.Proposal, in.ExpectedRevision, in.Reason
		target = key
	case "cancel", "reconcile":
		var in live.ReasonRequest
		if !decodeLiveBody(w, r, &in) {
			return
		}
		c.ExpectedRevision, c.Reason = in.ExpectedRevision, in.Reason
	case "substitute":
		var in scheduling.SubstituteRequest
		if !decodeLiveBody(w, r, &in) {
			return
		}
		c.ExpectedRevision, c.Reason = in.ExpectedRevision, in.Reason
		c.Proposal.SubstituteID = in.SubstituteID
		c.EffectiveFrom, c.EffectiveUntil = in.EffectiveFrom, in.EffectiveUntil
	default:
		liveError(w, r, live.ErrNotFound)
		return
	}
	o.submitClass(w, r, c, target, 200)
}
func (o *SchedulingOptions) submitClass(w http.ResponseWriter, r *http.Request, c scheduling.Change, target string, status int) {
	if err := scheduling.ValidateChange(c); err != nil {
		liveError(w, r, err)
		return
	}
	if !liveContext(w, r) {
		return
	}
	_, err := o.Repository.ScheduleChange(r.Context(), liveSession(r), c)
	liveOperationResponse(w, r, o.Repository.Operation, c.OperationID, "schedule_change", "class", target, status, err)
}
func (o *SchedulingOptions) changeHost(w http.ResponseWriter, r *http.Request, create bool) {
	key, ok := liveKey(w, r)
	if !ok {
		return
	}
	id := key
	if !create {
		id, ok = livePathID(w, r, "id")
		if !ok {
			return
		}
	}
	var in scheduling.HostChange
	if !decodeLiveBody(w, r, &in) {
		return
	}
	if scheduling.ValidateHostChange(in) != nil || (create && in.ExpectedRevision != 0) || (!create && in.ExpectedRevision == 0) {
		liveError(w, r, live.ErrValidation)
		return
	}
	if !liveContext(w, r) {
		return
	}
	_, err := o.Repository.ChangeHost(r.Context(), liveSession(r), key, id, in)
	status := 200
	if create {
		status = 201
	}
	liveOperationResponse(w, r, o.Repository.Operation, key, "host_change", "host", id, status, err)
}
func (o *SchedulingOptions) hostReadiness(w http.ResponseWriter, r *http.Request) {
	id, ok := livePathID(w, r, "id")
	if !ok {
		return
	}
	key, ok := liveKey(w, r)
	if !ok {
		return
	}
	var in scheduling.HostReadiness
	if !decodeLiveBody(w, r, &in) {
		return
	}
	now := time.Now()
	if in.ExpectedRevision == 0 || in.PurchasedCapacity < 1 || in.PurchasedCapacity > 100000 || !liveProse(in.ApprovalReference, 1, 256) || !liveProse(in.Reason, 3, 500) || in.ObservedAt.IsZero() || in.ObservedAt.After(now) || now.Sub(in.ObservedAt) > scheduling.HostEvidenceLifetime {
		liveError(w, r, live.ErrValidation)
		return
	}
	if !liveContext(w, r) {
		return
	}
	_, err := o.Repository.SetHostReadiness(r.Context(), liveSession(r), key, id, in)
	liveOperationResponse(w, r, o.Repository.Operation, key, "host_readiness", "host", id, 200, err)
}

func liveSession(r *http.Request) identity.Session {
	return r.Context().Value(authContextKey{}).(identityContext).Session
}
