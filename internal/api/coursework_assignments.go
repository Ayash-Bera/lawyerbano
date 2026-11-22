package api

import (
	"net/http"

	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/go-chi/chi/v5"
)

func (o *CourseworkOptions) mountAssignments(r chi.Router, account *IdentityOptions) {
	r.Get("/v1/batches/{id}/assignments", o.assignments)
	r.Get("/v1/assignments/{id}", o.assignment)
	r.Get("/v1/coursework/assignment-operations/{id}", o.assignmentOperation)
	r.Group(func(w chi.Router) {
		w.Use(account.mutation, liveRoles("admin", "instructor", "super_admin"))
		w.Post("/v1/batches/{id}/assignments", func(w http.ResponseWriter, r *http.Request) { o.writeAssignment(w, r, true) })
		w.Patch("/v1/assignments/{id}", func(w http.ResponseWriter, r *http.Request) { o.writeAssignment(w, r, false) })
		w.Post("/v1/assignments/{id}/publish", o.publishAssignment)
		w.With(liveRoles("super_admin")).Post("/v1/assignments/{id}/reopen", o.reopenAssignment)
	})
}

func (o *CourseworkOptions) assignmentRepository(w http.ResponseWriter, r *http.Request) coursework.AssignmentRepository {
	repo, ok := o.Repository.(coursework.AssignmentRepository)
	if !ok || nilLiveDependency(repo) {
		courseworkError(w, r, coursework.ErrUnavailable)
		return nil
	}
	return repo
}

func (o *CourseworkOptions) assignments(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	cursor, limit, ok := courseworkPage(w, r)
	if !ok {
		return
	}
	repo := o.assignmentRepository(w, r)
	if repo == nil {
		return
	}
	out, err := repo.Assignments(r.Context(), liveSession(r), id, cursor, limit)
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, http.StatusOK, out)
}

func (o *CourseworkOptions) assignment(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	repo := o.assignmentRepository(w, r)
	if repo == nil {
		return
	}
	out, err := repo.Assignment(r.Context(), liveSession(r), id)
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, http.StatusOK, out)
}

func (o *CourseworkOptions) assignmentOperation(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	repo := o.assignmentRepository(w, r)
	if repo == nil {
		return
	}
	out, err := repo.AssignmentOperation(r.Context(), liveSession(r), id)
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, http.StatusOK, out)
}

func (o *CourseworkOptions) writeAssignment(w http.ResponseWriter, r *http.Request, create bool) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	key, ok := courseworkKey(w, r)
	if !ok {
		return
	}
	var input coursework.AssignmentInput
	if !decodeCourseworkBody(w, r, &input) {
		return
	}
	if !input.Valid() || input.ExpectedRevision >= 1<<63-1 || (create != (input.ExpectedRevision == 0)) {
		courseworkError(w, r, coursework.ErrValidation)
		return
	}
	repo := o.assignmentRepository(w, r)
	if repo == nil {
		return
	}
	var out coursework.AssignmentOperation
	var err error
	status := http.StatusOK
	if create {
		out, err = repo.CreateAssignment(r.Context(), liveSession(r), id, key, input)
		status = http.StatusCreated
	} else {
		out, err = repo.EditAssignment(r.Context(), liveSession(r), id, key, input)
	}
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, status, out)
}

func (o *CourseworkOptions) publishAssignment(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	key, ok := courseworkKey(w, r)
	if !ok {
		return
	}
	var input struct {
		ExpectedRevision uint64 `json:"expected_revision"`
	}
	if !decodeCourseworkBody(w, r, &input) {
		return
	}
	if input.ExpectedRevision == 0 || input.ExpectedRevision >= 1<<63-1 {
		courseworkError(w, r, coursework.ErrValidation)
		return
	}
	repo := o.assignmentRepository(w, r)
	if repo == nil {
		return
	}
	out, err := repo.PublishAssignment(r.Context(), liveSession(r), id, key, input.ExpectedRevision)
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, http.StatusOK, out)
}

func (o *CourseworkOptions) reopenAssignment(w http.ResponseWriter, r *http.Request) {
	id, ok := courseworkID(w, r)
	if !ok {
		return
	}
	key, ok := courseworkKey(w, r)
	if !ok {
		return
	}
	var input coursework.ReopenInput
	if !decodeCourseworkBody(w, r, &input) {
		return
	}
	if !input.Valid() || input.ExpectedRevision == 0 || input.ExpectedRevision >= 1<<63-1 {
		courseworkError(w, r, coursework.ErrValidation)
		return
	}
	repo := o.assignmentRepository(w, r)
	if repo == nil {
		return
	}
	out, err := repo.ReopenAssignment(r.Context(), liveSession(r), id, key, input)
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, http.StatusOK, out)
}
