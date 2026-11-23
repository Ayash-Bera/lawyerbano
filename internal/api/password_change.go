package api

import (
	"net/http"

	"github.com/Ayash-Bera/lawyerbano/internal/passwordchange"
	"github.com/go-chi/chi/v5"
)

func mountPasswordChange(r chi.Router, receiver http.Handler) {
	r.Handle(passwordchange.Path, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if nilLiveDependency(receiver) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		receiver.ServeHTTP(w, request)
	}))
}
