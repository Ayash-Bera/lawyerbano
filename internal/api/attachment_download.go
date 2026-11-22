package api

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
)

func (o *AttachmentOptions) downloadGrant(w http.ResponseWriter, r *http.Request) {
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
	grant, err := o.Service.IssueDownload(r.Context(), liveSession(r), id, key, input.ExpectedRevision)
	if err != nil {
		attachmentError(w, r, err)
		return
	}
	respond(w, r, http.StatusCreated, grant)
}

// Mount only on the isolated files server, outside request URL logging middleware.
func (o *AttachmentOptions) FilesHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "private, no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox; frame-ancestors 'none'")
		if !o.Available() || !o.Service.DownloadAvailable() {
			http.Error(w, "File service unavailable.", 503)
			return
		}
		origin, err := url.Parse(o.Service.FilesOrigin())
		if err != nil || !strings.EqualFold(r.Host, origin.Host) || !strings.HasPrefix(r.URL.Path, "/v1/downloads/") {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet {
			h.Set("Allow", "GET")
			http.Error(w, "Method not allowed.", 405)
			return
		}
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.URL.RawQuery != "" || r.ContentLength != 0 {
			http.Error(w, "Invalid file request.", 400)
			return
		}
		token := strings.TrimPrefix(r.URL.Path, "/v1/downloads/")
		transfer, err := o.Service.RedeemDownload(r.Context(), token)
		if err != nil {
			status := http.StatusNotFound
			if errors.Is(err, attachments.ErrUnavailable) {
				status = http.StatusServiceUnavailable
			}
			http.Error(w, "File unavailable.", status)
			return
		}
		defer transfer.Body.Close()
		if err = http.NewResponseController(w).SetWriteDeadline(transfer.Deadline); err != nil {
			http.Error(w, "Bounded transfer unavailable.", 503)
			return
		}
		start, length, partial, err := downloadRange(r.Header.Get("Range"), transfer.Size)
		if err != nil {
			h.Set("Content-Range", "bytes */"+strconv.FormatInt(transfer.Size, 10))
			http.Error(w, "Invalid file range.", 416)
			return
		}
		if start > 0 {
			if _, err = io.CopyN(io.Discard, transfer.Body, start); err != nil {
				http.Error(w, "File unavailable.", 503)
				return
			}
		}
		firstChunk := make([]byte, min(length, 32*1024))
		if _, err = io.ReadFull(transfer.Body, firstChunk); err != nil {
			http.Error(w, "File unavailable.", 503)
			return
		}
		if err = transfer.Revalidate(); err != nil {
			http.Error(w, "File unavailable.", 404)
			return
		}
		filename := path.Base(strings.ReplaceAll(transfer.Filename, `\`, "/"))
		filename = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, filename)
		if filename == "" || filename == "." || filename == "/" {
			filename = "download"
		}
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Length", strconv.FormatInt(length, 10))
		h.Set("Accept-Ranges", "bytes")
		status := http.StatusOK
		if partial {
			status = http.StatusPartialContent
			h.Set("Content-Range", "bytes "+strconv.FormatInt(start, 10)+"-"+strconv.FormatInt(start+length-1, 10)+"/"+strconv.FormatInt(transfer.Size, 10))
		}
		w.WriteHeader(status)
		if _, err = w.Write(firstChunk); err != nil {
			panic(http.ErrAbortHandler)
		}
		_, err = io.CopyN(w, transfer.Body, length-int64(len(firstChunk)))
		if err != nil {
			panic(http.ErrAbortHandler)
		}
	})
}
func downloadRange(value string, size int64) (int64, int64, bool, error) {
	if value == "" {
		return 0, size, false, nil
	}
	if !strings.HasPrefix(value, "bytes=") || strings.Contains(value, ",") {
		return 0, 0, false, attachments.ErrValidation
	}
	first, last, ok := strings.Cut(strings.TrimPrefix(value, "bytes="), "-")
	if !ok || first == "" && last == "" {
		return 0, 0, false, attachments.ErrValidation
	}
	number := func(s string) (int64, error) {
		if s == "" || strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return 0, attachments.ErrValidation
		}
		return strconv.ParseInt(s, 10, 64)
	}
	if first == "" {
		count, err := number(last)
		if err != nil || count <= 0 {
			return 0, 0, false, attachments.ErrValidation
		}
		if count > size {
			count = size
		}
		return size - count, count, true, nil
	}
	start, err := number(first)
	if err != nil || start >= size {
		return 0, 0, false, attachments.ErrValidation
	}
	end := size - 1
	if last != "" {
		end, err = number(last)
		if err != nil || end < start {
			return 0, 0, false, attachments.ErrValidation
		}
		if end >= size {
			end = size - 1
		}
	}
	return start, end - start + 1, true, nil
}
