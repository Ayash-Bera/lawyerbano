package api

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/go-chi/chi/v5"
)

type MediaSourceFetcher interface {
	Fetch(context.Context, string, string, bool) (media.SourceFetch, error)
}

type MediaSourceOptions struct {
	Available bool
	Gateway   MediaSourceFetcher
}

func MountMediaSource(router chi.Router, options *MediaSourceOptions) {
	o := MediaSourceOptions{}
	if options != nil {
		o = *options
	}
	router.HandleFunc(media.SourceGatewayPath+"{token}", o.fetch)
}

func (o MediaSourceOptions) fetch(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	refuse := func(status int) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		refuse(http.StatusMethodNotAllowed)
		return
	}
	token := chi.URLParam(r, "token")
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if len(token) != 43 || err != nil || len(raw) != 32 || base64.RawURLEncoding.EncodeToString(raw) != token ||
		r.URL.RawPath != "" || r.URL.Path != media.SourceGatewayPath+token || r.URL.RawQuery != "" || r.URL.ForceQuery ||
		r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		refuse(http.StatusBadRequest)
		return
	}
	for _, header := range []string{"Range", "If-Match"} {
		if len(r.Header.Values(header)) > 1 || len(r.Header.Values(header)) == 1 && r.Header.Get(header) == "" {
			refuse(http.StatusBadRequest)
			return
		}
	}
	for _, header := range []string{"If-Range", "If-Modified-Since", "If-Unmodified-Since", "If-None-Match"} {
		if len(r.Header.Values(header)) != 0 {
			refuse(http.StatusBadRequest)
			return
		}
	}
	if !o.Available || nilLiveDependency(o.Gateway) || r.Context().Err() != nil {
		refuse(http.StatusServiceUnavailable)
		return
	}
	controller := http.NewResponseController(w)
	headerDeadline := time.Now().Add(5 * time.Second)
	if deadline, ok := r.Context().Deadline(); ok && deadline.Before(headerDeadline) {
		headerDeadline = deadline
	}
	if controller.SetReadDeadline(headerDeadline) != nil || controller.SetWriteDeadline(headerDeadline) != nil {
		refuse(http.StatusServiceUnavailable)
		return
	}
	fetchCtx, fetchCancel := context.WithCancel(r.Context())
	defer fetchCancel()
	headerTimer := time.AfterFunc(time.Until(headerDeadline), fetchCancel)
	response, err := o.Gateway.Fetch(fetchCtx, token, r.Header.Get("Range"), r.Method == http.MethodHead)
	if !headerTimer.Stop() || fetchCtx.Err() != nil {
		fetchCancel()
		err = media.ErrUnavailable
	}
	var closeOnce sync.Once
	closeBody := func() {
		closeOnce.Do(func() {
			if !nilLiveDependency(response.Body) {
				_ = response.Body.Close()
			}
		})
	}
	if !nilLiveDependency(response.Body) {
		defer closeBody()
	}
	if err != nil {
		switch {
		case errors.Is(err, media.ErrNotFound), errors.Is(err, media.ErrConflict):
			refuse(http.StatusNotFound)
		case errors.Is(err, media.ErrSourceRange):
			refuse(http.StatusRequestedRangeNotSatisfiable)
		default:
			refuse(http.StatusServiceUnavailable)
		}
		return
	}
	selected, rangeErr := media.ParseSourceRange(r.Header.Get("Range"), response.Total)
	now := time.Now()
	if rangeErr != nil || selected != response.Range || !sourceETag(response.ETag) || !response.ExpiresAt.After(now) || response.ExpiresAt.After(now.Add(media.SourceURLLifetime)) ||
		r.Method == http.MethodHead && !nilLiveDependency(response.Body) || r.Method == http.MethodGet && nilLiveDependency(response.Body) {
		refuse(http.StatusServiceUnavailable)
		return
	}
	if match := r.Header.Get("If-Match"); match != "" && match != response.ETag {
		refuse(http.StatusPreconditionFailed)
		return
	}
	deadline := response.ExpiresAt
	if end, ok := r.Context().Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	if r.Context().Err() != nil || controller.SetReadDeadline(deadline) != nil || controller.SetWriteDeadline(deadline) != nil {
		refuse(http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	stop := context.AfterFunc(ctx, closeBody)
	defer stop()
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("ETag", response.ETag)
	w.Header().Set("Content-Length", strconv.FormatInt(selected.Length, 10))
	status := http.StatusOK
	if selected.Partial {
		status = http.StatusPartialContent
		w.Header().Set("Content-Range", "bytes "+strconv.FormatInt(selected.Offset, 10)+"-"+strconv.FormatInt(selected.Offset+selected.Length-1, 10)+"/"+strconv.FormatInt(response.Total, 10))
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(status)
		return
	}
	buffer := make([]byte, min(int64(media.SourceGatewayBufferBytes), selected.Length))
	remaining, wroteHeaders := selected.Length, false
	for remaining > 0 {
		n, readErr := response.Body.Read(buffer[:min(int64(len(buffer)), remaining)])
		if int64(n) == remaining && readErr == nil {
			var extra [1]byte
			extraN, extraErr := response.Body.Read(extra[:])
			if extraN != 0 || extraErr != io.EOF {
				readErr = media.ErrConflict
			}
		}
		if n <= 0 || int64(n) > remaining || n > len(buffer) || readErr != nil && readErr != io.EOF || readErr == io.EOF && int64(n) != remaining ||
			ctx.Err() != nil || !time.Now().Before(deadline) {
			if !wroteHeaders {
				w.Header().Del("Content-Length")
				w.Header().Del("Content-Range")
				refuse(http.StatusServiceUnavailable)
			}
			return
		}
		if !wroteHeaders {
			w.WriteHeader(status)
			wroteHeaders = true
		}
		written, writeErr := w.Write(buffer[:n])
		if writeErr != nil || written != n {
			return
		}
		remaining -= int64(n)
	}
}

func sourceETag(value string) bool {
	if len(value) != 73 || value[:8] != `"sha256-` || value[72:] != `"` {
		return false
	}
	for _, c := range value[8:72] {
		if c < '0' || c > '9' {
			if c < 'a' || c > 'f' {
				return false
			}
		}
	}
	return true
}
