package scheduling

import (
	"context"
	"errors"
	"net/mail"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

type Repository interface {
	LoadScheduleWork(context.Context, string) (Work, error)
	ClaimScheduleDispatch(context.Context, string) (Work, bool, error)
	RecordScheduleResult(context.Context, string, Result) error
}

type MeetingProvider interface {
	CreateMeeting(context.Context, live.MeetingSpec) (live.MeetingSnapshot, error)
	UpdateMeeting(context.Context, string, live.MeetingSpec) error
	DeleteMeeting(context.Context, string) error
	ReadMeeting(context.Context, string) (live.MeetingSnapshot, error)
	ListMeetings(context.Context, string, string) (live.MeetingPage, error)
}

type Service struct {
	repository Repository
	provider   MeetingProvider
	now        func() time.Time
}

func NewService(repo Repository, provider MeetingProvider, now func() time.Time) *Service {
	return &Service{repository: repo, provider: provider, now: now}
}

func (s *Service) Process(ctx context.Context, id string) error {
	if ctx == nil {
		return live.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || nilServiceDependency(s.repository) || nilServiceDependency(s.provider) || s.now == nil {
		return live.ErrUnavailable
	}
	if !canonicalID(id) {
		return live.ErrValidation
	}
	w, err := s.repository.LoadScheduleWork(ctx, id)
	if err := serviceContext(ctx, err); err != nil {
		return err
	}
	if err != nil {
		return serviceError(err)
	}
	w = freezeWork(w)
	if !validWork(w, id) || !validServiceClock(s.now()) {
		return live.ErrRecovery
	}
	dispatch := false
	if !w.Dispatched && !w.Reconciliation {
		claimed, won, err := s.repository.ClaimScheduleDispatch(ctx, id)
		if err := serviceContext(ctx, err); err != nil {
			return err
		}
		if err != nil {
			return serviceError(err)
		}
		expected := w
		expected.Dispatched = claimed.Dispatched
		if !validWork(claimed, id) || !reflect.DeepEqual(expected, claimed) || (won && !claimed.Dispatched) {
			return live.ErrConflict
		}
		w, dispatch = freezeWork(claimed), won
	}
	var result Result
	if w.Kind == "cancel" {
		result, err = s.cancel(ctx, w, dispatch)
	} else if dispatch {
		if err := s.current(ctx, w); err != nil {
			return err
		}
		if !validServiceClock(s.now()) {
			return live.ErrRecovery
		}
		spec := meetingSpec(w)
		id := w.ProviderMeetingID
		if w.Kind == "create" || w.Kind == "replace" {
			var created live.MeetingSnapshot
			created, err = s.provider.CreateMeeting(ctx, spec)
			id = created.ID
		} else {
			err = s.provider.UpdateMeeting(ctx, id, spec)
		}
		if stop := serviceContext(ctx, err); stop != nil {
			return stop
		}
		if check := s.current(ctx, w); check != nil {
			return check
		}
		if err != nil {
			result = providerResult(err)
			err = nil
		} else if !serviceMeetingID(id) {
			result = unknownResult("readback_mismatch")
		} else {
			result, err = s.readScheduled(ctx, w, id)
		}
	} else if w.ProviderMeetingID != "" {
		result, err = s.readScheduled(ctx, w, w.ProviderMeetingID)
	} else {
		result, err = s.search(ctx, w)
	}
	if err != nil {
		return err
	}
	if err := s.current(ctx, w); err != nil {
		return err
	}
	now := s.now().UTC()
	if !validServiceClock(now) {
		return live.ErrRecovery
	}
	if result.Outcome == "scheduled" {
		result = scheduledResult(w, result.Meeting, now)
	}
	if result.Outcome == "canceled" {
		if !now.Before(w.Proposal.StartsAt.Add(-PrepareWindow)) {
			result = heldResult("cancellation_requires_resolution")
		} else {
			result.Meeting = live.MeetingSnapshot{ID: w.ProviderMeetingID, OwnerID: w.ProviderOwnerID, Status: "absent", ObservedAt: now}
		}
	}
	result.ObservedAt = now
	if result.Outcome == "scheduled" {
		result.ObservedAt = result.Meeting.ObservedAt
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err = s.repository.RecordScheduleResult(ctx, id, result)
	if stop := serviceContext(ctx, err); stop != nil {
		return stop
	}
	if err != nil {
		return serviceError(err)
	}
	return nil
}

func (s *Service) current(ctx context.Context, original Work) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := s.repository.LoadScheduleWork(ctx, original.OperationID)
	if stop := serviceContext(ctx, err); stop != nil {
		return stop
	}
	if err != nil {
		return serviceError(err)
	}
	if !reflect.DeepEqual(current, original) {
		return live.ErrConflict
	}
	return nil
}

func (s *Service) read(ctx context.Context, w Work, id string) (live.MeetingSnapshot, error, error) {
	m, providerErr := s.provider.ReadMeeting(ctx, id)
	m = freezeMeeting(m)
	if err := serviceContext(ctx, providerErr); err != nil {
		return live.MeetingSnapshot{}, nil, err
	}
	if err := s.current(ctx, w); err != nil {
		return live.MeetingSnapshot{}, nil, err
	}
	return m, providerErr, nil
}

func (s *Service) readScheduled(ctx context.Context, w Work, id string) (Result, error) {
	m, providerErr, err := s.read(ctx, w, id)
	if err != nil {
		return Result{}, err
	}
	if providerErr != nil {
		return providerResult(providerErr), nil
	}
	if m.ID != id {
		return unknownResult("readback_mismatch"), nil
	}
	return scheduledResult(w, m, s.now().UTC()), nil
}

func (s *Service) cancel(ctx context.Context, w Work, dispatch bool) (Result, error) {
	m, providerErr, err := s.read(ctx, w, w.ProviderMeetingID)
	if err != nil {
		return Result{}, err
	}
	now := s.now().UTC()
	if !validServiceClock(now) {
		return Result{}, live.ErrRecovery
	}
	if !now.Before(w.Proposal.StartsAt.Add(-PrepareWindow)) {
		return heldResult("cancellation_requires_resolution"), nil
	}
	if providerErr != nil {
		if providerAbsent(providerErr) {
			return Result{Outcome: "canceled", ReasonCode: "provider_absent"}, nil
		}
		return providerResult(providerErr), nil
	}
	if !meetingMatches(w, m, now) || m.ID != w.ProviderMeetingID {
		return unknownResult("readback_mismatch"), nil
	}
	if m.Status != "waiting" {
		return heldResult("provider_active"), nil
	}
	if !dispatch {
		return unknownResult("provider_uncertain"), nil
	}
	if err := s.current(ctx, w); err != nil {
		return Result{}, err
	}
	now = s.now().UTC()
	if !validServiceClock(now) {
		return Result{}, live.ErrRecovery
	}
	if !now.Before(w.Proposal.StartsAt.Add(-PrepareWindow)) {
		return heldResult("cancellation_requires_resolution"), nil
	}
	providerErr = s.provider.DeleteMeeting(ctx, w.ProviderMeetingID)
	if err := serviceContext(ctx, providerErr); err != nil {
		return Result{}, err
	}
	if err := s.current(ctx, w); err != nil {
		return Result{}, err
	}
	if providerErr != nil {
		return providerResult(providerErr), nil
	}
	_, providerErr, err = s.read(ctx, w, w.ProviderMeetingID)
	if err != nil {
		return Result{}, err
	}
	now = s.now().UTC()
	if !validServiceClock(now) {
		return Result{}, live.ErrRecovery
	}
	if !now.Before(w.Proposal.StartsAt.Add(-PrepareWindow)) {
		return heldResult("cancellation_requires_resolution"), nil
	}
	if providerAbsent(providerErr) {
		return Result{Outcome: "canceled", ReasonCode: "provider_absent"}, nil
	}
	if providerErr != nil {
		return providerResult(providerErr), nil
	}
	return unknownResult("readback_mismatch"), nil
}

func (s *Service) search(ctx context.Context, w Work) (Result, error) {
	token := ""
	seenTokens, seenIDs := map[string]bool{}, map[string]bool{}
	candidates := []string{}
	complete, total := false, 0
	for pageNumber := 0; pageNumber < 100; pageNumber++ {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		page, providerErr := s.provider.ListMeetings(ctx, w.ProviderOwnerID, token)
		if err := serviceContext(ctx, providerErr); err != nil {
			return Result{}, err
		}
		if err := s.current(ctx, w); err != nil {
			return Result{}, err
		}
		if providerErr != nil {
			return providerResult(providerErr), nil
		}
		if len(page.Meetings) > live.MaximumPageSize || !serviceOpaque(page.NextPageToken, 4096, true) || page.Terminal != (page.NextPageToken == "") || seenTokens[page.NextPageToken] {
			return unknownResult("incomplete_search"), nil
		}
		total += len(page.Meetings)
		if total > 10000 {
			return unknownResult("incomplete_search"), nil
		}
		for _, m := range page.Meetings {
			if !serviceMeetingID(m.ID) || m.OwnerID != w.ProviderOwnerID || seenIDs[m.ID] || (m.Type != 1 && m.Type != 2 && m.Type != 3 && m.Type != 8) {
				return unknownResult("incomplete_search"), nil
			}
			seenIDs[m.ID] = true
			if m.Type == 2 && m.Correlation == w.CorrelationID {
				candidates = append(candidates, m.ID)
			}
		}
		if page.Terminal {
			complete = true
			break
		}
		seenTokens[page.NextPageToken] = true
		token = page.NextPageToken
	}
	if !complete {
		return unknownResult("incomplete_search"), nil
	}
	if len(candidates) == 0 {
		return unknownResult("provider_uncertain"), nil
	}
	var matched Result
	for _, id := range candidates {
		result, err := s.readScheduled(ctx, w, id)
		if err != nil {
			return Result{}, err
		}
		if result.Outcome != "scheduled" {
			return result, nil
		}
		matched = result
	}
	if len(candidates) != 1 {
		return unknownResult("multiple_matches"), nil
	}
	return matched, nil
}

func scheduledResult(w Work, m live.MeetingSnapshot, now time.Time) Result {
	if !meetingMatches(w, m, now) {
		return unknownResult("readback_mismatch")
	}
	if m.Status != "" && m.Status != "waiting" {
		return heldResult("provider_active")
	}
	s := m.Settings
	if s.AutoRecording == nil || *s.AutoRecording != "cloud" {
		return heldResult("recording_unavailable")
	}
	if s.UsePMI == nil || *s.UsePMI || s.JoinBeforeHost == nil || *s.JoinBeforeHost || s.ApprovalType == nil || *s.ApprovalType != 1 || s.RegistrantNotifications == nil || *s.RegistrantNotifications || s.RegistrantConfirmation == nil || *s.RegistrantConfirmation || s.AlternativeHostNotifications == nil || *s.AlternativeHostNotifications || !matchingAlternatives(w, s.AlternativeHosts) {
		return unknownResult("readback_mismatch")
	}
	return Result{Outcome: "scheduled", Meeting: m}
}

func meetingMatches(w Work, m live.MeetingSnapshot, now time.Time) bool {
	return serviceMeetingID(m.ID) && serviceOpaque(m.UUID, 128, false) && m.OwnerID == w.ProviderOwnerID && m.Type == 2 && m.Topic == w.Proposal.Title && m.Correlation == w.CorrelationID && m.Timezone == "UTC" && utcMinute(m.StartsAt) && m.StartsAt.Equal(w.Proposal.StartsAt) && m.DurationMinutes == int(w.Proposal.EndsAt.Sub(w.Proposal.StartsAt)/time.Minute) && freshEvidence(m.ObservedAt, now)
}

func meetingSpec(w Work) live.MeetingSpec {
	alternatives := []string{}
	for _, id := range []string{w.ProviderInstructorID, w.ProviderSubstituteID} {
		if id != "" && id != w.ProviderOwnerID {
			alternatives = append(alternatives, id)
		}
	}
	return live.MeetingSpec{OwnerID: w.ProviderOwnerID, Topic: w.Proposal.Title, Correlation: w.CorrelationID, StartsAt: w.Proposal.StartsAt.UTC(), DurationMinutes: int(w.Proposal.EndsAt.Sub(w.Proposal.StartsAt) / time.Minute), AlternativeHosts: alternatives}
}

func matchingAlternatives(w Work, actual []string) bool {
	if actual == nil {
		return false
	}
	expected := map[string]string{}
	if w.ProviderInstructorID != w.ProviderOwnerID {
		expected[w.ProviderInstructorID] = w.ProviderInstructorEmail
	}
	if w.ProviderSubstituteID != "" && w.ProviderSubstituteID != w.ProviderOwnerID {
		expected[w.ProviderSubstituteID] = w.ProviderSubstituteEmail
	}
	if len(actual) != len(expected) {
		return false
	}
	seen := map[string]bool{}
	for _, value := range actual {
		match := ""
		for id, email := range expected {
			if value == id || strings.EqualFold(value, email) {
				if match != "" {
					return false
				}
				match = id
			}
		}
		if match == "" || seen[match] {
			return false
		}
		seen[match] = true
	}
	return true
}

func validWork(w Work, id string) bool {
	if !encodedWithinLimit(w) || w.OperationID != id || !canonicalID(w.MutationOperationID) || !canonicalID(w.ClassID) || w.ClassRevision == 0 || !validAuthority(w.Authority) || !canonicalID(w.Proposal.HostAccountID) || !canonicalID(w.Proposal.InstructorID) || !validSubstitute(w.Proposal) || !boundedText(w.Proposal.Title, 1, 200) || !serviceProviderID(w.ProviderOwnerID) || !serviceProviderID(w.ProviderAccountID) || !serviceProviderID(w.ProviderInstructorID) || !serviceEmail(w.ProviderInstructorEmail) || !serviceOpaque(w.CorrelationID, 200, false) {
		return false
	}
	if _, _, err := Occupancy(w.Proposal); err != nil {
		return false
	}
	if w.DispatchRecovery {
		if w.Reconciliation || w.OperationID == w.MutationOperationID {
			return false
		}
	} else if !w.Reconciliation && w.OperationID != w.MutationOperationID {
		return false
	}
	if w.Proposal.SubstituteID == nil {
		if w.ProviderSubstituteID != "" || w.ProviderSubstituteEmail != "" {
			return false
		}
	} else if !serviceProviderID(w.ProviderSubstituteID) || w.ProviderSubstituteID == w.ProviderInstructorID || !serviceEmail(w.ProviderSubstituteEmail) || strings.EqualFold(w.ProviderSubstituteEmail, w.ProviderInstructorEmail) {
		return false
	}
	if !w.EffectiveFrom.IsZero() || !w.EffectiveUntil.IsZero() {
		if !utcMinute(w.EffectiveFrom) || !utcMinute(w.EffectiveUntil) || !w.EffectiveUntil.After(w.EffectiveFrom) || w.EffectiveFrom.Before(w.Proposal.StartsAt) || w.EffectiveUntil.After(w.Proposal.EndsAt) {
			return false
		}
	}
	switch w.Kind {
	case "create", "replace":
		return w.ProviderMeetingID == "" || serviceMeetingID(w.ProviderMeetingID)
	case "reschedule", "cancel", "substitute":
		return serviceMeetingID(w.ProviderMeetingID)
	default:
		return false
	}
}

func validAuthority(a live.Authority) bool {
	u, err := url.Parse(a.Issuer)
	return canonicalID(a.AccountID) && err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && serviceOpaque(a.Issuer, 2048, false) && serviceOpaque(a.Subject, 256, false) && serviceOpaque(a.PasswordReset, 256, true)
}

func serviceProviderID(value string) bool {
	if len(value) == 0 || len(value) > 128 || value == "me" {
		return false
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}
func serviceMeetingID(value string) bool {
	n, err := strconv.ParseInt(value, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == value
}
func serviceOpaque(value string, max int, empty bool) bool {
	return len(value) <= max && utf8.ValidString(value) && (empty || value != "") && !strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}
func serviceEmail(value string) bool {
	if !boundedText(value, 1, 254) || strings.TrimSpace(value) != value {
		return false
	}
	p, err := mail.ParseAddress(value)
	return err == nil && p.Name == "" && p.Address == value
}
func validServiceClock(now time.Time) bool {
	return !now.IsZero() && now.Year() >= 1 && now.Year() <= 9999
}
func freshEvidence(at, now time.Time) bool {
	return validServiceClock(now) && !at.IsZero() && !at.After(now) && now.Sub(at) <= HostEvidenceLifetime
}
func unknownResult(code string) Result { return Result{Outcome: "unknown", ReasonCode: code} }
func heldResult(code string) Result    { return Result{Outcome: "held", ReasonCode: code} }
func providerResult(err error) Result {
	var p *live.ProviderError
	if errors.As(err, &p) && p.OutcomeUnknown {
		return unknownResult("provider_uncertain")
	}
	return unknownResult("provider_unavailable")
}
func providerAbsent(err error) bool {
	var p *live.ProviderError
	return errors.As(err, &p) && p.HTTPStatus == 404 && !p.OutcomeUnknown
}
func serviceContext(ctx context.Context, err error) error {
	if stop := ctx.Err(); stop != nil {
		return stop
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return nil
}
func serviceError(err error) error {
	for _, safe := range []error{identity.ErrSessionStale, identity.ErrUnauthenticated, identity.ErrForbidden, identity.ErrInvalidToken, identity.ErrReauthenticationRequired, identity.ErrSecurityUnavailable, identity.ErrRecoveryUnavailable, live.ErrConflict, live.ErrRecovery, live.ErrNotFound, live.ErrValidation, live.ErrUnavailable} {
		if errors.Is(err, safe) {
			return safe
		}
	}
	return live.ErrUnavailable
}
func nilServiceDependency(value any) bool {
	return value == nil || (reflect.ValueOf(value).Kind() == reflect.Ptr && reflect.ValueOf(value).IsNil())
}
func copyServiceValue[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}
func freezeWork(w Work) Work {
	w.Proposal.SubstituteID = copyServiceValue(w.Proposal.SubstituteID)
	return w
}
func freezeMeeting(m live.MeetingSnapshot) live.MeetingSnapshot {
	s := &m.Settings
	s.UsePMI = copyServiceValue(s.UsePMI)
	s.JoinBeforeHost = copyServiceValue(s.JoinBeforeHost)
	s.ApprovalType = copyServiceValue(s.ApprovalType)
	s.AutoRecording = copyServiceValue(s.AutoRecording)
	s.RegistrantNotifications = copyServiceValue(s.RegistrantNotifications)
	s.RegistrantConfirmation = copyServiceValue(s.RegistrantConfirmation)
	s.AlternativeHostNotifications = copyServiceValue(s.AlternativeHostNotifications)
	if s.AlternativeHosts != nil {
		s.AlternativeHosts = append([]string{}, s.AlternativeHosts...)
	}
	return m
}
