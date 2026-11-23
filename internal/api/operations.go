package api

import (
	"context"
	"net/http"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/observability"
	"github.com/go-chi/chi/v5"
)

type OperationalRepository interface {
	OperationalObservations(context.Context, identity.Session) ([]observability.Observation, error)
	AuthorizeOperationalRelease(context.Context, identity.Session) error
}

type OperationalOptions struct {
	Repository OperationalRepository
	Rules      []observability.Rule
}

func MountOperations(router chi.Router, account *IdentityOptions, options *OperationalOptions) {
	o := OperationalOptions{}
	if options != nil {
		o = *options
		o.Rules = append([]observability.Rule(nil), options.Rules...)
	}
	router.Group(func(r chi.Router) {
		r.Use(productAuth(account, o.Repository), purchaseBudget, staffOnly(true))
		r.Get("/v1/operations/signals", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "" {
				failure(w, r, 422, "validation", "Operational signals do not accept filters.", nil)
				return
			}
			observations, err := o.Repository.OperationalObservations(r.Context(), productSession(r))
			if err != nil {
				identityError(w, r, err)
				return
			}
			snapshot, err := observability.Evaluate(time.Now(), observations, o.Rules)
			if err != nil {
				failure(w, r, 503, "operations_unavailable", "Operational evidence is unavailable.", nil)
				return
			}
			if err := o.Repository.AuthorizeOperationalRelease(r.Context(), productSession(r)); err != nil {
				identityError(w, r, err)
				return
			}
			respond(w, r, 200, snapshot)
		})
	})
}
