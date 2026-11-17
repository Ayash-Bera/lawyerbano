package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/go-chi/chi/v5"
)

type LiveWebhookRepository interface {
	IngestLiveWebhook(context.Context, []byte, live.VerifiedWebhook) error
}

type LiveWebhookOptions struct {
	Enabled    bool
	Verifier   *live.WebhookVerifier
	Repository LiveWebhookRepository
}

func (o *LiveWebhookOptions) mount(router chi.Router) {
	router.Post("/webhooks/zoom", o.intake)
}

func (o *LiveWebhookOptions) intake(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	unavailable := func() { failure(w, r, 503, "live_unavailable", "Live event intake is unavailable.", nil) }
	ctx, cancel := context.WithTimeout(r.Context(), 2500*time.Millisecond)
	defer cancel()
	r = r.WithContext(ctx)
	deadline, _ := ctx.Deadline()
	controller := http.NewResponseController(w)
	if err := controller.SetReadDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		unavailable()
		return
	}
	if err := controller.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		unavailable()
		return
	}
	// Keep deadlines through net/http's post-handler body drain and response flush.
	if o == nil || !o.Enabled || o.Verifier == nil || o.Repository == nil || r.Context().Err() != nil {
		unavailable()
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
		failure(w, r, 415, "unsupported_media_type", "Use application/json.", nil)
		return
	}
	if len(r.Header.Values("X-Zm-Request-Timestamp")) != 1 || len(r.Header.Values("X-Zm-Signature")) != 1 {
		failure(w, r, 401, "invalid_signature", "Webhook authentication failed.", nil)
		return
	}
	if r.ContentLength > 1<<20 {
		failure(w, r, 413, "body_too_large", "Webhook exceeds the supported body limit.", nil)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			failure(w, r, 413, "body_too_large", "Webhook exceeds the supported body limit.", nil)
		} else {
			unavailable()
		}
		return
	}
	event, err := o.Verifier.Verify(raw, r.Header.Get("X-Zm-Request-Timestamp"), r.Header.Get("X-Zm-Signature"), time.Now())
	if err != nil {
		switch {
		case errors.Is(err, live.ErrWebhookUnauthorized):
			failure(w, r, 401, "invalid_signature", "Webhook authentication failed.", nil)
		case errors.Is(err, identity.ErrForbidden):
			failure(w, r, 403, "forbidden", "Webhook account is not authorized.", nil)
		case errors.Is(err, live.ErrValidation):
			failure(w, r, 400, "validation", "Use a supported event envelope.", nil)
		default:
			unavailable()
		}
		return
	}
	if ctx.Err() != nil {
		unavailable()
		return
	}
	if err = o.Repository.IngestLiveWebhook(ctx, raw, event); err != nil || ctx.Err() != nil {
		unavailable()
		return
	}
	if event.Challenge == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err = json.NewEncoder(w).Encode(event.Challenge); err != nil {
		slog.ErrorContext(ctx, "webhook challenge response write failed")
	}
}
