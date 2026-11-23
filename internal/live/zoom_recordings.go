package live

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	zoomRecordingFiles   = 256
	zoomRecordingChunk   = int64(8 << 20)
	zoomRecordingSize    = int64(16 << 30)
	zoomRecordingTimeout = 2 * time.Minute
)

type RecordingInventoryFact struct {
	Category  string
	File      RecordingFile
	Exclusion string
}

type OccurrenceInventory struct {
	Version                                         int
	Source                                          RecordingIdentity
	CountUnit                                       string
	RawCount, RecordingCount, ParticipantAudioCount int
	ReportedCount                                   *int
	Terminal                                        bool
	Facts                                           []RecordingInventoryFact
	ObservedAt                                      time.Time
}

func (z *Zoom) ListOwnerRecordings(ctx context.Context, owner string, window RecordingWindow, cursor string) (RecordingPage, error) {
	if !zoomID(owner) || !zoomRecordingWindow(window) || !zoomOpaque(cursor, 2048, true) {
		return RecordingPage{}, ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return RecordingPage{}, err
	}
	defer cancel()
	query := url.Values{"from": {window.From.Format(time.DateOnly)}, "to": {window.Until.Format(time.DateOnly)}, "page_size": {"100"}, "recording_source_type": {"cloud_recording_only"}, "trash": {"false"}}
	if cursor != "" {
		query.Set("next_page_token", cursor)
	}
	fields, err := z.request(ctx, http.MethodGet, "/users/"+owner+"/recordings", query, nil, http.StatusOK)
	if err != nil {
		return RecordingPage{}, err
	}
	for _, key := range []string{"from", "to"} {
		if value, present := fields[key]; present && value != query.Get(key) {
			return RecordingPage{}, zoomInvalidEvidence(false, 200)
		}
	}
	items, next, err := zoomPage(fields, "meetings", cursor)
	if err != nil || !zoomOpaque(next, 2048, true) {
		return RecordingPage{}, zoomInvalidEvidence(false, 200)
	}
	page := RecordingPage{Files: []RecordingFile{}, NextPageToken: next, Terminal: next == "", ObservedAt: time.Now().UTC()}
	seen := make(map[string]bool)
	for _, item := range items {
		files, _, err := zoomRecordingFilesFrom(item, z.config.AccountID, owner, "", page.ObservedAt)
		uuid, _ := item["uuid"].(string)
		if err != nil || seen[uuid] || len(page.Files)+len(files) > zoomRecordingFiles {
			return RecordingPage{}, zoomInvalidEvidence(false, 200)
		}
		seen[uuid] = true
		page.Files = append(page.Files, files...)
	}
	// Provider inventory totals count meetings, not the flattened recording files.
	return page, nil
}

func (z *Zoom) ReadOccurrence(ctx context.Context, occurrence string) (RecordingPage, error) {
	page, _, err := z.readRecordingOccurrence(ctx, occurrence, false)
	return page, err
}

func (z *Zoom) ReadInventory(ctx context.Context, occurrence string) (OccurrenceInventory, error) {
	page, fields, err := z.readRecordingOccurrence(ctx, occurrence, false)
	if err != nil {
		return OccurrenceInventory{}, err
	}
	return zoomRecordingInventoryFrom(fields, z.config.AccountID, "", occurrence, page.ObservedAt)
}

func (z *Zoom) readRecordingOccurrence(ctx context.Context, occurrence string, authorization bool) (RecordingPage, map[string]any, error) {
	if !zoomOccurrence(occurrence) {
		return RecordingPage{}, nil, ErrValidation
	}
	ctx, cancel, err := z.begin(ctx)
	if err != nil {
		return RecordingPage{}, nil, err
	}
	defer cancel()
	encoded := url.QueryEscape(occurrence)
	if strings.HasPrefix(occurrence, "/") || strings.Contains(occurrence, "//") {
		encoded = url.QueryEscape(encoded)
	}
	query := url.Values{}
	if authorization {
		query.Set("include_fields", "download_access_token")
	}
	fields, err := z.request(ctx, http.MethodGet, "/meetings/"+encoded+"/recordings", query, nil, http.StatusOK)
	if err != nil {
		return RecordingPage{}, nil, err
	}
	if token, present := fields["next_page_token"]; present && token != "" {
		return RecordingPage{}, nil, zoomInvalidEvidence(false, 200)
	}
	at := time.Now().UTC()
	files, total, err := zoomRecordingFilesFrom(fields, z.config.AccountID, "", occurrence, at)
	if err != nil {
		return RecordingPage{}, nil, zoomInvalidEvidence(false, 200)
	}
	return RecordingPage{Files: files, Total: total, Terminal: true, ObservedAt: at}, fields, nil
}

func zoomRecordingWindow(w RecordingWindow) bool {
	for _, at := range []time.Time{w.From, w.Until} {
		_, offset := at.Zone()
		if at.IsZero() || offset != 0 || at.Hour() != 0 || at.Minute() != 0 || at.Second() != 0 || at.Nanosecond() != 0 {
			return false
		}
	}
	return w.Until.After(w.From) && !w.Until.After(w.From.AddDate(0, 1, 0))
}

func zoomRecordingFilesFrom(fields map[string]any, account, owner, occurrence string, at time.Time) ([]RecordingFile, *int, error) {
	inventory, err := zoomRecordingInventoryFrom(fields, account, owner, occurrence, at)
	if err != nil {
		return nil, nil, err
	}
	files := make([]RecordingFile, 0, len(inventory.Facts))
	for _, fact := range inventory.Facts {
		if fact.Exclusion == "" {
			files = append(files, fact.File)
		}
	}
	return files, inventory.ReportedCount, nil
}

func zoomRecordingInventoryFrom(fields map[string]any, account, owner, occurrence string, at time.Time) (OccurrenceInventory, error) {
	f := zoomFields{values: fields}
	identity := RecordingIdentity{AccountID: f.text("account_id", 128, true), OwnerID: f.text("host_id", 128, true), MeetingID: f.decimalID("id"), OccurrenceID: f.text("uuid", 128, true)}
	count := f.integer("recording_count", false, 0, zoomRecordingFiles)
	if f.err != nil || identity.AccountID != account || !zoomID(identity.OwnerID) || !zoomOccurrence(identity.OccurrenceID) || (owner != "" && identity.OwnerID != owner) || (occurrence != "" && identity.OccurrenceID != occurrence) {
		return OccurrenceInventory{}, ErrValidation
	}
	items, ok := fields["recording_files"].([]any)
	if !ok {
		return OccurrenceInventory{}, ErrValidation
	}
	participant := []any{}
	if value, exists := fields["participant_audio_files"]; exists {
		participant, ok = value.([]any)
		if !ok {
			return OccurrenceInventory{}, ErrValidation
		}
	}
	if len(items)+len(participant) > zoomRecordingFiles || (count != nil && *count != len(items)+len(participant)) {
		return OccurrenceInventory{}, ErrValidation
	}
	result := OccurrenceInventory{Version: 1, Source: identity, CountUnit: "recording_files_and_participant_audio_files", RawCount: len(items) + len(participant), RecordingCount: len(items), ParticipantAudioCount: len(participant), ReportedCount: count, Terminal: true, ObservedAt: at, Facts: make([]RecordingInventoryFact, 0, len(items)+len(participant))}
	seen := make(map[string]bool)
	all := append(append([]any{}, items...), participant...)
	for index, value := range all {
		item, ok := value.(map[string]any)
		if !ok {
			return OccurrenceInventory{}, ErrValidation
		}
		child := zoomFields{values: item}
		file := RecordingFile{Source: identity, Type: child.text("file_type", 32, true), Layout: child.text("recording_type", 100, false), Status: child.text("status", 32, false), ObservedAt: at}
		file.Source.FileID = child.text("id", 256, false)
		if bound, exists := item["meeting_id"]; exists && bound != identity.OccurrenceID && bound != identity.MeetingID {
			return OccurrenceInventory{}, ErrValidation
		}
		if file.Source.FileID != "" {
			if !zoomOpaque(file.Source.FileID, 256, false) || seen[file.Source.FileID] {
				return OccurrenceInventory{}, ErrValidation
			}
			seen[file.Source.FileID] = true
		}
		if child.err != nil || !zoomOpaque(file.Type, 32, false) {
			return OccurrenceInventory{}, ErrValidation
		}
		fact := RecordingInventoryFact{Category: "recording_files"}
		if index >= len(items) {
			fact.Category = "participant_audio_files"
		}
		switch {
		case file.Type == "CC":
			fact.Exclusion = "captions"
		case file.Type == "TIMELINE":
			fact.Exclusion = "timeline"
		case file.Type == "M4A" && file.Layout == "":
			fact.Exclusion = "participant_audio"
		}
		if fact.Exclusion == "" && (file.Source.FileID == "" || !zoomOpaque(file.Layout, 100, false) || !zoomOpaque(file.Status, 32, false)) {
			return OccurrenceInventory{}, ErrValidation
		}
		required := fact.Exclusion == "" && file.Status == "completed"
		size := child.integer("file_size", required, 0, 1<<63-1)
		if size != nil {
			file.Size = int64(*size)
		}
		file.StartsAt = zoomRecordingTime(&child, "recording_start", required)
		file.EndsAt = zoomRecordingTime(&child, "recording_end", required)
		if child.err != nil || (required && (file.Size <= 0 || !file.EndsAt.After(file.StartsAt))) || (!file.StartsAt.IsZero() && !file.EndsAt.IsZero() && file.EndsAt.Before(file.StartsAt)) {
			return OccurrenceInventory{}, ErrValidation
		}
		fact.File = file
		result.Facts = append(result.Facts, fact)
	}
	return result, nil
}

func zoomRecordingTime(f *zoomFields, key string, required bool) time.Time {
	raw := f.text(key, 64, required)
	if raw == "" && !required {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || at.IsZero() {
		f.err = ErrValidation
		return time.Time{}
	}
	return at.UTC()
}

func zoomRecordingInput(file RecordingFile, offset int64) bool {
	s := file.Source
	return zoomID(s.AccountID) && zoomID(s.OwnerID) && zoomMeetingID(s.MeetingID) && zoomOccurrence(s.OccurrenceID) && zoomOpaque(s.FileID, 256, false) && zoomOpaque(file.Layout, 100, false) && file.Type == "MP4" && file.Status == "completed" && file.Size > 0 && file.Size <= zoomRecordingSize && offset >= 0 && offset < file.Size && !file.StartsAt.IsZero() && file.EndsAt.After(file.StartsAt) && file.EndsAt.Sub(file.StartsAt) <= 8*time.Hour && !file.ObservedAt.IsZero()
}

func (z *Zoom) OpenFile(parent context.Context, file RecordingFile, offset int64) (RecordingReader, error) {
	if parent == nil || !zoomRecordingInput(file, offset) {
		return RecordingReader{}, ErrValidation
	}
	if z == nil || z.client == nil {
		return RecordingReader{}, ErrUnavailable
	}
	if file.Source.AccountID != z.config.AccountID {
		return RecordingReader{}, ErrValidation
	}
	if err := parent.Err(); err != nil {
		return RecordingReader{}, err
	}
	bounded, ok := z.client.Transport.(zoomBoundedTransport)
	if !ok || bounded.base == nil {
		return RecordingReader{}, ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, zoomRecordingTimeout)
	keep := false
	defer func() {
		if !keep {
			cancel()
		}
	}()
	page, fields, err := z.readRecordingOccurrence(ctx, file.Source.OccurrenceID, true)
	if err != nil {
		return RecordingReader{}, err
	}
	var matched bool
	for _, current := range page.Files {
		want := file
		want.ObservedAt = current.ObservedAt
		if current == want {
			matched = true
		}
	}
	if !matched {
		return RecordingReader{}, zoomInvalidEvidence(false, 200)
	}
	f := zoomFields{values: fields}
	token := f.text("download_access_token", 8192, true)
	if f.err != nil || !zoomSecret(token, 8192) {
		return RecordingReader{}, zoomInvalidEvidence(false, 200)
	}
	var target *url.URL
	for _, value := range fields["recording_files"].([]any) {
		item := value.(map[string]any)
		if item["id"] != file.Source.FileID {
			continue
		}
		raw, _ := item["download_url"].(string)
		target, err = zoomRecordingURL(raw)
		if err != nil {
			return RecordingReader{}, zoomInvalidEvidence(false, 200)
		}
	}
	if target == nil {
		return RecordingReader{}, zoomInvalidEvidence(false, 200)
	}
	length := min(zoomRecordingChunk, file.Size-offset)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return RecordingReader{}, ErrValidation
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, offset+length-1))
	request.Header.Set("Accept-Encoding", "identity")
	client := &http.Client{Transport: bounded.base, Timeout: zoomRecordingTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		return RecordingReader{}, zoomContextError(ctx, &ProviderError{RetryableRead: true})
	}
	if response == nil || response.Body == nil {
		return RecordingReader{}, &ProviderError{}
	}
	reject := func() (RecordingReader, error) {
		_ = response.Body.Close()
		return RecordingReader{}, zoomContextError(ctx, zoomFailure(response.StatusCode, response.Header, nil, false, false))
	}
	validator := response.Header.Get("ETag")
	contentRange := response.Header.Get("Content-Range")
	full := response.StatusCode == http.StatusOK && offset == 0 && length == file.Size && contentRange == ""
	partial := response.StatusCode == http.StatusPartialContent && contentRange == fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, file.Size)
	if ctx.Err() != nil || (!full && !partial) || response.ContentLength != length || len(response.Header.Values("ETag")) != 1 || !zoomRecordingETag(validator) || (response.Header.Get("Content-Encoding") != "" && response.Header.Get("Content-Encoding") != "identity") || len(response.Header.Values("Content-Range")) > 1 {
		return reject()
	}
	keep = true
	body := &zoomRecordingBody{body: response.Body, ctx: ctx, cancel: cancel, remaining: length}
	return RecordingReader{Body: body, Source: file.Source, Offset: offset, Length: length, Total: file.Size, Validator: validator, ObservedAt: time.Now().UTC()}, nil
}

func zoomRecordingURL(raw string) (*url.URL, error) {
	if !zoomOpaque(raw, 16384, false) {
		return nil, ErrValidation
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" || strings.Contains(raw, "#") || u.Port() != "" || u.Host != u.Hostname() {
		return nil, ErrValidation
	}
	host := u.Hostname()
	if host != "zoom.us" && !strings.HasSuffix(host, ".zoom.us") {
		return nil, ErrValidation
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return nil, ErrValidation
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return nil, ErrValidation
			}
		}
	}
	validPath := false
	for _, prefix := range []string{"/rec/download/", "/rec/web_download/", "/rec/archive/download/"} {
		if strings.HasPrefix(u.EscapedPath(), prefix) && len(u.EscapedPath()) > len(prefix) {
			validPath = true
		}
	}
	query, err := url.ParseQuery(u.RawQuery)
	if !validPath || err != nil {
		return nil, ErrValidation
	}
	if strings.ContainsRune(u.Path, '\\') {
		return nil, ErrValidation
	}
	for _, part := range strings.Split(u.Path, "/") {
		if part == "." || part == ".." {
			return nil, ErrValidation
		}
	}
	for key, values := range query {
		if len(values) != 1 || strings.EqualFold(key, "access_token") || strings.EqualFold(key, "download_access_token") {
			return nil, ErrValidation
		}
	}
	return u, nil
}

func zoomRecordingETag(value string) bool {
	if len(value) < 3 || len(value) > 1024 || value[0] != '"' || value[len(value)-1] != '"' {
		return false
	}
	for _, c := range value[1 : len(value)-1] {
		if c < 0x21 || c > 0x7e || c == '"' {
			return false
		}
	}
	return true
}

type zoomRecordingBody struct {
	body      io.ReadCloser
	ctx       context.Context
	cancel    context.CancelFunc
	remaining int64
	once      sync.Once
	closeErr  error
	finished  bool
}

func (r *zoomRecordingBody) Read(p []byte) (int, error) {
	if r.finished {
		return 0, io.EOF
	}
	if err := r.ctx.Err(); err != nil {
		_ = r.Close()
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.remaining == 0 {
		var probe [1]byte
		n, err := r.body.Read(probe[:])
		if r.ctx.Err() != nil {
			return 0, r.failure(r.ctx.Err())
		}
		if n == 0 && err == io.EOF {
			r.finished = true
			if err := r.Close(); err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		return 0, r.failure(err)
	}
	if int64(len(p)) > r.remaining {
		p = p[:int(r.remaining)]
	}
	n, err := r.body.Read(p)
	r.remaining -= int64(n)
	if r.ctx.Err() != nil {
		return 0, r.failure(r.ctx.Err())
	}
	if err == io.EOF && r.remaining == 0 {
		r.finished = true
		if err := r.Close(); err != nil {
			return n, err
		}
		return n, io.EOF
	}
	if err != nil {
		return n, r.failure(err)
	}
	return n, nil
}

func (r *zoomRecordingBody) failure(err error) error {
	contextErr := r.ctx.Err()
	if contextErr == nil {
		if errors.Is(err, context.Canceled) {
			contextErr = context.Canceled
		} else if errors.Is(err, context.DeadlineExceeded) {
			contextErr = context.DeadlineExceeded
		}
	}
	_ = r.Close()
	if contextErr != nil {
		return errors.Join(contextErr, &ProviderError{RetryableRead: true})
	}
	return &ProviderError{RetryableRead: true}
}

func (r *zoomRecordingBody) Close() error {
	r.once.Do(func() {
		if err := r.body.Close(); err != nil {
			r.closeErr = &ProviderError{RetryableRead: true}
		}
		r.cancel()
	})
	return r.closeErr
}
