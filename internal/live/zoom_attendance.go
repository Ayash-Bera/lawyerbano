package live

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var _ AttendanceReportReader = (*Zoom)(nil)

func (z *Zoom) ReadAttendanceReportPage(parent context.Context, source AttendanceOccurrence, cursor string) (AttendanceReportPage, error) {
	if !zoomID(source.AccountID) || !zoomID(source.OwnerID) || !zoomMeetingID(source.MeetingID) || !zoomOccurrence(source.OccurrenceID) || !zoomOpaque(cursor, 4096, true) {
		return AttendanceReportPage{}, ErrValidation
	}
	ctx, cancel, err := z.begin(parent)
	if err != nil {
		return AttendanceReportPage{}, err
	}
	defer cancel()
	if source.AccountID != z.config.AccountID {
		return AttendanceReportPage{}, ErrValidation
	}
	token, err := z.accessToken(ctx)
	if err != nil {
		return AttendanceReportPage{}, err
	}
	encoded := url.QueryEscape(source.OccurrenceID)
	if strings.HasPrefix(source.OccurrenceID, "/") || strings.Contains(source.OccurrenceID, "//") {
		encoded = url.QueryEscape(encoded)
	}
	query := url.Values{"page_size": {"100"}, "include_fields": {"registrant_id"}}
	if cursor != "" {
		query.Set("next_page_token", cursor)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.zoom.us/v2/report/meetings/"+encoded+"/participants?"+query.Encode(), nil)
	if err != nil {
		return AttendanceReportPage{}, ErrValidation
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Accept-Encoding", "identity")
	requested := time.Now().UTC()
	response, err := z.client.Do(request)
	if err != nil {
		var failure *ProviderError
		if !errors.As(err, &failure) {
			failure = &ProviderError{RetryableRead: true}
		}
		return AttendanceReportPage{}, zoomContextError(ctx, failure)
	}
	raw, readErr := io.ReadAll(io.LimitReader(response.Body, AttendancePageBytes+1))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil || len(raw) > AttendancePageBytes || ctx.Err() != nil {
		return AttendanceReportPage{}, zoomContextError(ctx, zoomFailure(response.StatusCode, response.Header, nil, false, true))
	}
	if response.StatusCode != http.StatusOK {
		failure := zoomFailure(response.StatusCode, response.Header, raw, false, false)
		if response.StatusCode == http.StatusUnauthorized || failure.ProviderCode == 124 {
			z.mu.Lock()
			if z.token != nil && z.token.AccessToken == token {
				z.token = nil
			}
			z.mu.Unlock()
		}
		return AttendanceReportPage{}, failure
	}
	if encoding := response.Header.Get("Content-Encoding"); encoding != "" && encoding != "identity" {
		return AttendanceReportPage{}, zoomInvalidEvidence(false, 200)
	}
	page, err := DecodeAttendanceReport(raw, source, cursor)
	if err != nil {
		return AttendanceReportPage{}, zoomInvalidEvidence(false, 200)
	}
	page.RequestedAt, page.ReceivedAt = requested, time.Now().UTC()
	return page, nil
}
