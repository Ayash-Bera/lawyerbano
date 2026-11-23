package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/go-chi/chi/v5"
)

type AttendanceOptions struct{ Repository attendance.Repository }

func attendanceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, attendance.ErrValidation), errors.Is(err, live.ErrValidation):
		failure(w, r, 422, "validation", "Check the attendance request fields.", nil)
	case errors.Is(err, attendance.ErrConflict), errors.Is(err, live.ErrConflict):
		failure(w, r, 409, "revision_conflict", "Attendance changed. Reload before submitting.", nil)
	case errors.Is(err, attendance.ErrNotFound), errors.Is(err, live.ErrNotFound):
		failure(w, r, 404, "not_found", "Attendance not found.", nil)
	case errors.Is(err, identity.ErrForbidden), errors.Is(err, identity.ErrUnauthenticated), errors.Is(err, identity.ErrSessionStale), errors.Is(err, identity.ErrSecurityUnavailable), errors.Is(err, identity.ErrRecoveryUnavailable):
		identityError(w, r, err)
	default:
		failure(w, r, 503, "attendance_unavailable", "Attendance evidence is temporarily unavailable.", nil)
	}
}
func attendanceQuery(r *http.Request) (attendance.Query, error) {
	q := attendance.Query{Limit: 20}
	for key, values := range r.URL.Query() {
		if (key != "limit" && key != "cursor") || len(values) != 1 {
			return q, attendance.ErrValidation
		}
	}
	if value := r.URL.Query().Get("limit"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil {
			return q, attendance.ErrValidation
		}
		q.Limit = n
	}
	q.After = r.URL.Query().Get("cursor")
	return q, q.Validate()
}
func attendanceResult(w http.ResponseWriter, r *http.Request, value any, err error) {
	if err != nil {
		attendanceError(w, r, err)
		return
	}
	respond(w, r, 200, value)
}

func MountAttendance(router chi.Router, account *IdentityOptions, options *AttendanceOptions) {
	if options == nil {
		options = &AttendanceOptions{}
	}
	router.Group(func(r chi.Router) {
		r.Use(productAuth(account, options.Repository), purchaseBudget)
		r.Get("/v1/me/attendance/batches", func(w http.ResponseWriter, r *http.Request) {
			q, err := attendanceQuery(r)
			if err != nil {
				attendanceError(w, r, err)
				return
			}
			v, err := options.Repository.GetOwnBatches(r.Context(), productSession(r), q)
			attendanceResult(w, r, v, err)
		})
		r.Get("/v1/me/batches/{id}/attendance", func(w http.ResponseWriter, r *http.Request) {
			q, err := attendanceQuery(r)
			if err != nil {
				attendanceError(w, r, err)
				return
			}
			v, err := options.Repository.GetOwnBatch(r.Context(), productSession(r), chi.URLParam(r, "id"), q)
			attendanceResult(w, r, v, err)
		})
		r.Get("/v1/me/classes/{id}/attendance", func(w http.ResponseWriter, r *http.Request) {
			if len(r.URL.Query()) > 0 {
				attendanceError(w, r, attendance.ErrValidation)
				return
			}
			v, err := options.Repository.GetOwnClass(r.Context(), productSession(r), chi.URLParam(r, "id"))
			attendanceResult(w, r, v, err)
		})
		r.Get("/v1/staff/classes/{id}/attendance", func(w http.ResponseWriter, r *http.Request) {
			q, err := attendanceQuery(r)
			if err != nil {
				attendanceError(w, r, err)
				return
			}
			v, err := options.Repository.GetStaffClass(r.Context(), productSession(r), chi.URLParam(r, "id"), q)
			attendanceResult(w, r, v, err)
		})
		r.Get("/v1/staff/classes/{id}/attendance/{enrollment_id}/history", func(w http.ResponseWriter, r *http.Request) {
			q, err := attendanceQuery(r)
			if err != nil {
				attendanceError(w, r, err)
				return
			}
			v, err := options.Repository.GetHistory(r.Context(), productSession(r), chi.URLParam(r, "id"), chi.URLParam(r, "enrollment_id"), q)
			attendanceResult(w, r, v, err)
		})
		r.Group(func(writes chi.Router) {
			writes.Use(productMutation(account))
			writes.Post("/v1/staff/classes/{id}/attendance-reconciliations", func(w http.ResponseWriter, r *http.Request) {
				key, ok := liveKey(w, r)
				if !ok {
					return
				}
				var in attendance.ReconcileRequest
				if !decodeAttendanceBody(w, r, &in) {
					return
				}
				if err := in.Validate(); err != nil {
					attendanceError(w, r, err)
					return
				}
				v, err := options.Repository.Reconcile(r.Context(), productSession(r), key, chi.URLParam(r, "id"), in)
				attendanceMutationResult(w, r, key, v, err)
			})
			writes.Post("/v1/me/classes/{id}/attendance-review-requests", func(w http.ResponseWriter, r *http.Request) {
				key, ok := liveKey(w, r)
				if !ok {
					return
				}
				var in attendance.ReviewRequest
				if !decodeAttendanceBody(w, r, &in) {
					return
				}
				if err := in.Validate(); err != nil {
					attendanceError(w, r, err)
					return
				}
				v, err := options.Repository.RequestReview(r.Context(), productSession(r), key, chi.URLParam(r, "id"), in)
				attendanceMutationResult(w, r, key, v, err)
			})
			writes.Post("/v1/staff/classes/{id}/attendance-corrections", func(w http.ResponseWriter, r *http.Request) {
				key, ok := liveKey(w, r)
				if !ok {
					return
				}
				var in attendance.Correction
				if !decodeAttendanceBody(w, r, &in) {
					return
				}
				if err := in.Validate(); err != nil {
					attendanceError(w, r, err)
					return
				}
				v, err := options.Repository.Correct(r.Context(), productSession(r), key, chi.URLParam(r, "id"), in)
				attendanceMutationResult(w, r, key, v, err)
			})
		})
	})
}

func attendanceMutationResult(w http.ResponseWriter, r *http.Request, key string, v attendance.Receipt, err error) {
	if errors.Is(err, checkout.ErrPending) {
		if v.OperationID == "" {
			v.OperationID = key
		}
		v.State = "pending"
		respond(w, r, 202, v)
		return
	}
	if err != nil {
		attendanceError(w, r, err)
		return
	}
	status := 200
	if v.State == "pending" {
		status = 202
	}
	respond(w, r, status, v)
}
