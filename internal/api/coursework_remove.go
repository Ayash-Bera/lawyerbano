package api

import (
	"net/http"

	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
)

func (o *CourseworkOptions) removeMaterial(w http.ResponseWriter, r *http.Request) {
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
	repository, ok := o.Repository.(coursework.MaterialRemovalRepository)
	if !ok || nilLiveDependency(repository) {
		courseworkError(w, r, coursework.ErrUnavailable)
		return
	}
	operation, err := repository.RemoveMaterial(r.Context(), liveSession(r), id, key, input.ExpectedRevision)
	if err != nil {
		courseworkError(w, r, err)
		return
	}
	respond(w, r, http.StatusOK, operation)
}
