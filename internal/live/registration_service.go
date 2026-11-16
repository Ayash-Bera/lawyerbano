package live

import (
	"context"
	"errors"
	"reflect"
	"time"
)

type RegistrationService struct {
	repository RegistrationRepository
	provider   RegistrationProvider
	now        func() time.Time
}

func NewRegistrationService(repository RegistrationRepository, provider RegistrationProvider, now func() time.Time) *RegistrationService {
	return &RegistrationService{repository: repository, provider: provider, now: now}
}

func (s *RegistrationService) Process(ctx context.Context, requestID string) error {
	if err := serviceContext(ctx); err != nil {
		return err
	}
	if s == nil || serviceMissing(s.repository) || serviceMissing(s.provider) || s.now == nil {
		return ErrUnavailable
	}
	if !serviceID(requestID) {
		return ErrValidation
	}
	clock := &serviceClock{now: s.now}
	if _, err := clock.read(ctx); err != nil {
		return err
	}
	w, err := s.repository.LoadRegistrationWork(ctx, requestID)
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	if err != nil {
		return serviceError(err)
	}
	w = serviceRegistrationCopy(w)
	if !registrationWorkValid(w, requestID) {
		return ErrRecovery
	}
	m, readErr := s.provider.ReadMeeting(ctx, w.MeetingID)
	if _, err = s.check(ctx, w, clock); err != nil {
		return err
	}
	if readErr != nil {
		return s.providerFailure(ctx, w, clock, readErr)
	}
	if !serviceMeetingMatches(m, w.MeetingID, w.ExpectedMeeting, w.AlternativeHostEmails, clock.last) {
		return s.finish(ctx, w, clock, RegistrationResult{Outcome: "held", ReasonCode: "binding_conflict"})
	}
	winner := false
	if !w.Dispatched && !w.Reconciliation {
		claimed, won, claimErr := s.repository.ClaimRegistrationDispatch(ctx, requestID)
		if canceled := ctx.Err(); canceled != nil {
			return canceled
		}
		if claimErr != nil {
			return serviceError(claimErr)
		}
		expected := w
		expected.Dispatched = claimed.Dispatched
		if !reflect.DeepEqual(expected, claimed) || (won && !claimed.Dispatched) {
			return ErrRecovery
		}
		w = serviceRegistrationCopy(claimed)
		winner = won
		if _, err = s.check(ctx, w, clock); err != nil {
			return err
		}
	}
	if !serviceMeetingMatches(m, w.MeetingID, w.ExpectedMeeting, w.AlternativeHostEmails, clock.last) {
		return s.finish(ctx, w, clock, RegistrationResult{Outcome: "held", ReasonCode: "binding_conflict"})
	}
	if !winner {
		if w.Action == "create" {
			return s.reconcileCreate(ctx, w, clock)
		}
		return s.readResult(ctx, w, clock, w.RegistrantID)
	}
	id := w.RegistrantID
	if w.Action == "create" {
		created, writeErr := s.provider.CreateRegistrant(ctx, RegistrationSpec{MeetingID: w.MeetingID, Email: w.Email, FirstName: w.FirstName, LastName: w.LastName})
		if _, err = s.check(ctx, w, clock); err != nil {
			return err
		}
		if writeErr != nil {
			return s.providerFailure(ctx, w, clock, writeErr)
		}
		if !zoomID(created.ID) ||
			created.MeetingID != w.MeetingID ||
			created.Email != w.Email ||
			created.FirstName != w.FirstName ||
			created.LastName != w.LastName ||
			created.Status != "pending" ||
			!serviceFresh(created.ObservedAt, clock.last) {
			return s.finish(ctx, w, clock, RegistrationResult{Outcome: "held", ReasonCode: "binding_conflict"})
		}
		id = created.ID
	} else {
		writeErr := s.provider.SetRegistrantStatus(ctx, w.MeetingID, id, w.Email, w.Action)
		if _, err = s.check(ctx, w, clock); err != nil {
			return err
		}
		if writeErr != nil {
			return s.providerFailure(ctx, w, clock, writeErr)
		}
	}
	return s.readResult(ctx, w, clock, id)
}

func registrationWorkValid(w RegistrationWork, id string) bool {
	email, ok := zoomEmail(w.Email)
	return w.OperationID == id &&
		serviceID(w.MutationOperationID) &&
		serviceID(w.ClassID) &&
		serviceID(w.AccountID) &&
		serviceID(w.SessionID) &&
		w.ClassRevision > 0 &&
		serviceAuthorityValid(w.Authority, w.AccountID) &&
		zoomID(w.ProviderAccountID) &&
		meetingNumber(w.MeetingID) &&
		ok &&
		email == w.Email &&
		zoomText(w.FirstName, 64, false) &&
		zoomText(w.LastName, 64, true) &&
		serviceSpecValid(w.ExpectedMeeting, w.AlternativeHostEmails) &&
		((w.Action == "create" &&
			(w.RegistrantID == "" ||
				(zoomID(w.RegistrantID) &&
					(w.Dispatched ||
						w.Reconciliation)))) ||
			((w.Action == "approve" ||
				w.Action == "cancel") &&
				zoomID(w.RegistrantID)))
}

func (s *RegistrationService) check(ctx context.Context, w RegistrationWork, clock *serviceClock) (time.Time, error) {
	if err := serviceContext(ctx); err != nil {
		return time.Time{}, err
	}
	current, err := s.repository.LoadRegistrationWork(ctx, w.OperationID)
	if canceled := ctx.Err(); canceled != nil {
		return time.Time{}, canceled
	}
	if err != nil {
		return time.Time{}, serviceError(err)
	}
	if !reflect.DeepEqual(w, current) {
		return time.Time{}, ErrRecovery
	}
	return clock.read(ctx)
}

func (s *RegistrationService) finish(ctx context.Context, w RegistrationWork, clock *serviceClock, result RegistrationResult) error {
	now, err := s.check(ctx, w, clock)
	if err != nil {
		return err
	}
	if result.ObservedAt.IsZero() {
		result.ObservedAt = now
	} else if !serviceFresh(result.ObservedAt, now) {
		result = RegistrationResult{Outcome: "unknown", ReasonCode: "readback_mismatch", ObservedAt: now}
	}
	err = s.repository.RecordRegistrationResult(ctx, w.OperationID, result)
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	if err != nil {
		return serviceError(err)
	}
	return nil
}

func (s *RegistrationService) providerFailure(ctx context.Context, w RegistrationWork, clock *serviceClock, err error) error {
	if serviceAuthorityError(err) {
		return serviceError(err)
	}
	reason := "provider_unavailable"
	if errors.Is(err, ErrProviderUncertain) {
		reason = "provider_uncertain"
	}
	return s.finish(ctx, w, clock, RegistrationResult{Outcome: "unknown", ReasonCode: reason})
}

func (s *RegistrationService) readResult(ctx context.Context, w RegistrationWork, clock *serviceClock, id string) error {
	value, readErr := s.provider.ReadRegistrant(ctx, w.MeetingID, id)
	if _, err := s.check(ctx, w, clock); err != nil {
		return err
	}
	if readErr != nil {
		if serviceAuthorityError(readErr) {
			return serviceError(readErr)
		}
		var pe *ProviderError
		if w.Action == "cancel" && errors.As(readErr, &pe) && pe.HTTPStatus == 404 && !pe.OutcomeUnknown {
			return s.finish(ctx, w, clock, RegistrationResult{Outcome: "canceled", RegistrantID: id, Email: w.Email, Status: "absent", ObservedAt: clock.last})
		}
		return s.providerFailure(ctx, w, clock, readErr)
	}
	if !registrationMatches(value, w, id, clock.last) {
		return s.finish(ctx, w, clock, RegistrationResult{Outcome: "unknown", ReasonCode: "readback_mismatch"})
	}
	result := RegistrationResult{RegistrantID: id, Email: w.Email, Status: value.Status, ObservedAt: value.ObservedAt}
	switch {
	case value.Status == "pending" && w.Action == "create":
		result.Outcome = "pending"
	case value.Status == "approved" && w.Action != "cancel":
		result.Outcome = "approved"
	case value.Status == "denied" && w.Action != "approve":
		result.Outcome = "canceled"
	default:
		return s.finish(ctx, w, clock, RegistrationResult{Outcome: "unknown", ReasonCode: "readback_mismatch"})
	}
	return s.finish(ctx, w, clock, result)
}

func registrationMatches(value Registrant, w RegistrationWork, id string, now time.Time) bool {
	return value.ID == id &&
		zoomID(id) &&
		value.MeetingID == w.MeetingID &&
		value.Email == w.Email &&
		value.FirstName == w.FirstName &&
		value.LastName == w.LastName &&
		(value.Status == "pending" ||
			value.Status == "approved" ||
			value.Status == "denied") &&
		serviceFresh(value.ObservedAt, now)
}

func (s *RegistrationService) reconcileCreate(ctx context.Context, w RegistrationWork, clock *serviceClock) error {
	pages, rows, matches := 0, 0, 0
	candidate := ""
	ids := map[string]bool{}
	for _, status := range []string{"approved", "pending", "denied"} {
		token := ""
		tokens := map[string]bool{}
		for {
			if pages >= 100 {
				return s.finish(ctx, w, clock, RegistrationResult{Outcome: "held", ReasonCode: "registration_limit"})
			}
			page, readErr := s.provider.ListRegistrants(ctx, w.MeetingID, status, token)
			pages++
			if _, err := s.check(ctx, w, clock); err != nil {
				return err
			}
			if readErr != nil {
				return s.providerFailure(ctx, w, clock, readErr)
			}
			if len(page.Registrants) > MaximumPageSize ||
				page.Terminal != (page.NextPageToken == "") ||
				!zoomOpaque(page.NextPageToken, 4096, true) ||
				(page.NextPageToken != "" &&
					(tokens[page.NextPageToken] ||
						page.NextPageToken == token)) {
				return s.finish(ctx, w, clock, RegistrationResult{Outcome: "unknown", ReasonCode: "incomplete_search"})
			}
			rows += len(page.Registrants)
			if rows > 10000 {
				return s.finish(ctx, w, clock, RegistrationResult{Outcome: "held", ReasonCode: "registration_limit"})
			}
			for _, value := range page.Registrants {
				canonical, valid := zoomEmail(value.Email)
				if !zoomID(value.ID) ||
					ids[value.ID] ||
					value.MeetingID != w.MeetingID ||
					value.Status != status ||
					!valid ||
					canonical != value.Email ||
					!zoomText(value.FirstName, 64, true) ||
					!zoomText(value.LastName, 64, true) ||
					!serviceFresh(value.ObservedAt, clock.last) {
					return s.finish(ctx, w, clock, RegistrationResult{Outcome: "unknown", ReasonCode: "incomplete_search"})
				}
				ids[value.ID] = true
				if value.Email == w.Email && value.FirstName == w.FirstName && value.LastName == w.LastName {
					matches++
					candidate = value.ID
				}
			}
			if page.Terminal {
				break
			}
			token = page.NextPageToken
			tokens[token] = true
		}
	}
	if matches > 1 {
		return s.finish(ctx, w, clock, RegistrationResult{Outcome: "unknown", ReasonCode: "multiple_matches"})
	}
	if matches == 0 {
		return s.finish(ctx, w, clock, RegistrationResult{Outcome: "unknown", ReasonCode: "incomplete_search"})
	}
	if w.RegistrantID != "" && w.RegistrantID != candidate {
		return s.finish(ctx, w, clock, RegistrationResult{Outcome: "held", ReasonCode: "binding_conflict"})
	}
	return s.readResult(ctx, w, clock, candidate)
}
