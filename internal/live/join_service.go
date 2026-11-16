package live

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

type JoinService struct {
	repository CredentialRepository
	provider   CredentialProvider
	signer     CredentialSigner
	now        func() time.Time
}

func NewJoinService(repository CredentialRepository, provider CredentialProvider, signer CredentialSigner, now func() time.Time) *JoinService {
	return &JoinService{repository: repository, provider: provider, signer: signer, now: now}
}

func (s *JoinService) Redeem(ctx context.Context, session identity.Session, permitID string) (JoinCredentials, error) {
	if err := serviceContext(ctx); err != nil {
		return JoinCredentials{}, err
	}
	if s == nil || serviceMissing(s.repository) || serviceMissing(s.provider) || serviceMissing(s.signer) || s.now == nil {
		return JoinCredentials{}, ErrUnavailable
	}
	if !serviceID(permitID) || !serviceID(session.ID) || !serviceID(session.Account.ID) {
		return JoinCredentials{}, ErrValidation
	}
	clock := &serviceClock{now: s.now}
	if _, err := clock.read(ctx); err != nil {
		return JoinCredentials{}, err
	}
	w, err := s.repository.ConsumePermit(ctx, session, permitID)
	if canceled := ctx.Err(); canceled != nil {
		return JoinCredentials{}, canceled
	}
	if err != nil {
		return JoinCredentials{}, serviceError(err)
	}
	w.ExpectedMeeting.AlternativeHosts = slices.Clone(w.ExpectedMeeting.AlternativeHosts)
	w.AlternativeHostEmails = slices.Clone(w.AlternativeHostEmails)
	now, err := clock.read(ctx)
	if err != nil {
		return JoinCredentials{}, err
	}
	if !credentialWorkValid(w, session, permitID, now) {
		return JoinCredentials{}, ErrRecovery
	}
	owner, readErr := s.provider.ReadHost(ctx, w.ExpectedMeeting.OwnerID)
	if _, err = s.check(ctx, session, w, clock); err != nil {
		return JoinCredentials{}, err
	}
	if readErr != nil {
		return JoinCredentials{}, serviceError(readErr)
	}
	if !credentialHostMatches(owner, w.ExpectedMeeting.OwnerID, w.ProviderAccountID, clock.last) ||
		!serviceTrue(owner.CloudRecording) ||
		!serviceTrue(owner.AutomaticCloudRecording) ||
		!serviceTrue(owner.ParticipantNotice) ||
		!serviceTrue(owner.HostConfirmation) ||
		!serviceTrue(owner.VoiceNotice) {
		return JoinCredentials{}, ErrJoinUnavailable
	}
	meeting, readErr := s.provider.ReadMeeting(ctx, w.MeetingID)
	if _, err = s.check(ctx, session, w, clock); err != nil {
		return JoinCredentials{}, err
	}
	if readErr != nil {
		return JoinCredentials{}, serviceError(readErr)
	}
	if !serviceMeetingMatches(meeting, w.MeetingID, w.ExpectedMeeting, w.AlternativeHostEmails, clock.last) || !serviceWireText(meeting.Password, 128, true) {
		return JoinCredentials{}, ErrJoinUnavailable
	}
	observations := []time.Time{owner.ObservedAt, meeting.ObservedAt}
	result := JoinCredentials{ClassID: w.ClassID, ClassRevision: w.ClassRevision, MeetingNumber: w.MeetingID, Password: meeting.Password, UserName: w.DisplayName, UserEmail: w.Email}
	role := 0
	if w.Purpose == "join" {
		registrant, readErr := s.provider.ReadRegistrant(ctx, w.MeetingID, w.RegistrantID)
		if _, err = s.check(ctx, session, w, clock); err != nil {
			return JoinCredentials{}, err
		}
		if readErr != nil {
			return JoinCredentials{}, serviceError(readErr)
		}
		if registrant.MeetingID != w.MeetingID ||
			registrant.ID != w.RegistrantID ||
			registrant.Email != w.Email ||
			registrant.Status != "approved" ||
			!serviceFresh(registrant.ObservedAt, clock.last) ||
			!serviceWireText(registrant.Token, 8192, false) {
			return JoinCredentials{}, ErrJoinUnavailable
		}
		observations = append(observations, registrant.ObservedAt)
		result.Role = "student"
		result.RegistrationStatus = "approved"
		result.RegistrantToken = &registrant.Token
	} else {
		host, readErr := s.provider.ReadHost(ctx, w.ProviderUserID)
		if _, err = s.check(ctx, session, w, clock); err != nil {
			return JoinCredentials{}, err
		}
		if readErr != nil {
			return JoinCredentials{}, serviceError(readErr)
		}
		if !credentialHostMatches(host, w.ProviderUserID, w.ProviderAccountID, clock.last) || host.Email != w.Email {
			return JoinCredentials{}, ErrJoinUnavailable
		}
		zak, readErr := s.provider.ReadZAK(ctx, w.ProviderUserID)
		if _, err = s.check(ctx, session, w, clock); err != nil {
			return JoinCredentials{}, err
		}
		if readErr != nil {
			return JoinCredentials{}, serviceError(readErr)
		}
		if zak.UserID != w.ProviderUserID || !serviceFresh(zak.ObservedAt, clock.last) || !serviceWireText(zak.Value, 8192, false) {
			return JoinCredentials{}, ErrJoinUnavailable
		}
		observations = append(observations, host.ObservedAt, zak.ObservedAt)
		role = 1
		result.Role = "host"
		result.RegistrationStatus = "not_required"
		result.ZAK = &zak.Value
	}
	now, err = clock.read(ctx)
	if err != nil {
		return JoinCredentials{}, err
	}
	if !credentialWorkTime(w, now) {
		return JoinCredentials{}, ErrPermitExpired
	}
	for _, observed := range observations {
		if !serviceFresh(observed, now) {
			return JoinCredentials{}, ErrJoinUnavailable
		}
	}
	issued := now.Truncate(time.Second)
	token, err := s.signer.Sign(SDKClaims{MeetingNumber: w.MeetingID, Role: role, IssuedAt: issued})
	if canceled := ctx.Err(); canceled != nil {
		return JoinCredentials{}, canceled
	}
	if err != nil {
		return JoinCredentials{}, serviceError(err)
	}
	if !serviceWireText(token.Key, 4096, false) ||
		!serviceWireText(token.Value, 16384, false) ||
		!token.ExpiresAt.Equal(issued.Add(SDKTokenLifetime)) ||
		token.ExpiresAt.Location() != time.UTC {
		return JoinCredentials{}, ErrUnavailable
	}
	result.SDKKey = token.Key
	result.Signature = token.Value
	result.ExpiresAt = token.ExpiresAt
	if _, err = s.check(ctx, session, w, clock); err != nil {
		return JoinCredentials{}, err
	}
	for _, observed := range observations {
		if !serviceFresh(observed, clock.last) {
			return JoinCredentials{}, ErrJoinUnavailable
		}
	}
	return result, nil
}

func (s *JoinService) check(ctx context.Context, session identity.Session, w CredentialWork, clock *serviceClock) (time.Time, error) {
	if err := serviceContext(ctx); err != nil {
		return time.Time{}, err
	}
	current, err := s.repository.LoadConsumedPermit(ctx, session, w.PermitID)
	if canceled := ctx.Err(); canceled != nil {
		return time.Time{}, canceled
	}
	if err != nil {
		return time.Time{}, serviceError(err)
	}
	if !reflect.DeepEqual(w, current) {
		return time.Time{}, ErrRecovery
	}
	now, err := clock.read(ctx)
	if err != nil {
		return time.Time{}, err
	}
	if !credentialWorkTime(w, now) {
		return time.Time{}, ErrPermitExpired
	}
	return now, nil
}

func credentialWorkTime(w CredentialWork, now time.Time) bool {
	return !w.ConsumedAt.IsZero() &&
		!w.ConsumedAt.After(now) &&
		now.Before(w.PermitExpiresAt) &&
		w.PermitExpiresAt.Sub(w.ConsumedAt) > 0 &&
		w.PermitExpiresAt.Sub(w.ConsumedAt) <= PermitLifetime
}

func credentialWorkValid(w CredentialWork, session identity.Session, id string, now time.Time) bool {
	canonical, ok := zoomEmail(w.Email)
	if w.PermitID != id ||
		w.SessionID != session.ID ||
		w.AccountID != session.Account.ID ||
		!serviceID(w.ClassID) ||
		w.ClassRevision == 0 ||
		w.ClassRevision > 9007199254740991 ||
		!serviceAuthorityValid(w.Authority, w.AccountID) ||
		!zoomID(w.ProviderAccountID) ||
		!meetingNumber(w.MeetingID) ||
		!ok ||
		canonical != w.Email ||
		!serviceWireEmail(w.Email) ||
		!serviceName(w.DisplayName) ||
		!serviceSpecValid(w.ExpectedMeeting, w.AlternativeHostEmails) ||
		!credentialWorkTime(w, now) {
		return false
	}
	if w.Purpose == "join" {
		return w.ProviderUserID == "" && zoomID(w.RegistrantID)
	}
	if w.Purpose != "start" || w.RegistrantID != "" || !zoomID(w.ProviderUserID) {
		return false
	}
	if w.ProviderUserID == w.ExpectedMeeting.OwnerID {
		return true
	}
	for i, id := range w.ExpectedMeeting.AlternativeHosts {
		if id == w.ProviderUserID {
			return w.Email == w.AlternativeHostEmails[i]
		}
	}
	return false
}

func credentialHostMatches(host HostFacts, id, account string, now time.Time) bool {
	return host.UserID == id && host.AccountID == account && host.Active && host.Licensed && serviceFresh(host.ObservedAt, now)
}
func serviceTrue(value *bool) bool { return value != nil && *value }

func serviceWireText(value string, limit int, empty bool) bool {
	if !utf8.ValidString(value) || len(value) > limit || (!empty && value == "") {
		return false
	}
	for _, r := range value {
		if r <= 31 || (r >= 127 && r <= 159) {
			return false
		}
	}
	return true
}

func serviceName(value string) bool {
	if !serviceWireText(value, 800, false) {
		return false
	}
	units := 0
	for _, r := range value {
		units++
		if r > 65535 {
			units++
		}
	}
	return units <= 200
}

var serviceEmailPattern = regexp.MustCompile(`^[A-Za-z0-9_'+\-](?:[A-Za-z0-9_'+.\-]*[A-Za-z0-9_'+\-])?@(?:[A-Za-z0-9](?:[A-Za-z0-9\-]*[A-Za-z0-9])?\.)+[A-Za-z]{2,}$`)

func serviceWireEmail(value string) bool {
	return len(value) <= 320 && serviceEmailPattern.MatchString(value)
}

func serviceID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func serviceMissing(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return v.IsNil()
	}
	return false
}

func serviceContext(ctx context.Context) error {
	if ctx == nil {
		return ErrValidation
	}
	return ctx.Err()
}

func serviceError(err error) error {
	for _, safe := range []error{context.Canceled, context.DeadlineExceeded, identity.ErrUnauthenticated, identity.ErrForbidden, identity.ErrSessionStale, identity.ErrReauthenticationRequired, identity.ErrInvalidToken, identity.ErrSecurityUnavailable, identity.ErrRecoveryUnavailable, identity.ErrProviderUnavailable, ErrValidation, ErrConflict, ErrNotFound, ErrRecovery, ErrPermitExpired, ErrPermitConsumed, ErrRegistrationPending, ErrJoinUnavailable, ErrProviderUncertain, ErrUnavailable} {
		if errors.Is(err, safe) {
			return safe
		}
	}
	return ErrUnavailable
}

func serviceAuthorityError(err error) bool {
	if err == nil {
		return false
	}
	for _, safe := range []error{context.Canceled, context.DeadlineExceeded, identity.ErrUnauthenticated, identity.ErrForbidden, identity.ErrSessionStale, identity.ErrReauthenticationRequired, identity.ErrInvalidToken, identity.ErrSecurityUnavailable, identity.ErrRecoveryUnavailable, identity.ErrProviderUnavailable, ErrConflict, ErrRecovery, ErrNotFound} {
		if errors.Is(err, safe) {
			return true
		}
	}
	return false
}

type serviceClock struct {
	now  func() time.Time
	last time.Time
}

func (c *serviceClock) read(ctx context.Context) (time.Time, error) {
	if err := serviceContext(ctx); err != nil {
		return time.Time{}, err
	}
	if c.now == nil {
		return time.Time{}, ErrUnavailable
	}
	now := c.now().UTC()
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	if now.IsZero() || now.Unix() <= 0 || now.Year() > 9999 || now.Unix() > 253402300799-int64(SDKTokenLifetime/time.Second) || now.Before(c.last) {
		return time.Time{}, ErrUnavailable
	}
	c.last = now
	return now, nil
}

func serviceFresh(observed, now time.Time) bool {
	return !observed.IsZero() && !observed.After(now) && now.Sub(observed) <= 15*time.Minute
}

func serviceAuthorityValid(authority Authority, account string) bool {
	return authority.AccountID == account && zoomText(authority.Issuer, 4096, false) && zoomText(authority.Subject, 4096, false) && zoomText(authority.PasswordReset, 4096, true)
}

func serviceSpecValid(spec MeetingSpec, emails []string) bool {
	if _, err := zoomMeetingPayload(spec); err != nil || len(emails) != len(spec.AlternativeHosts) {
		return false
	}
	seen := map[string]bool{}
	for _, email := range emails {
		canonical, ok := zoomEmail(email)
		if !ok || canonical != email || seen[email] {
			return false
		}
		seen[email] = true
	}
	return true
}

func serviceAlternatives(actual, ids, emails []string) bool {
	if actual == nil || len(actual) != len(ids) {
		return false
	}
	seen := map[int]bool{}
	for _, value := range actual {
		found := -1
		for i, id := range ids {
			if value == id || value == emails[i] {
				found = i
				break
			}
		}
		if found < 0 || seen[found] {
			return false
		}
		seen[found] = true
	}
	return true
}

func serviceMeetingMatches(m MeetingSnapshot, id string, spec MeetingSpec, emails []string, now time.Time) bool {
	s := m.Settings
	return m.ID == id &&
		zoomOccurrence(m.UUID) &&
		m.OwnerID == spec.OwnerID &&
		m.Type == 2 &&
		m.Topic == spec.Topic &&
		m.Correlation == spec.Correlation &&
		m.Timezone == "UTC" &&
		m.StartsAt.Location() == time.UTC &&
		m.StartsAt.Equal(spec.StartsAt) &&
		m.DurationMinutes == spec.DurationMinutes &&
		(m.Status == "waiting" ||
			m.Status == "started") &&
		serviceFresh(m.ObservedAt, now) &&
		s.UsePMI != nil &&
		!*s.UsePMI &&
		s.JoinBeforeHost != nil &&
		!*s.JoinBeforeHost &&
		s.ApprovalType != nil &&
		*s.ApprovalType == 1 &&
		s.AutoRecording != nil &&
		*s.AutoRecording == "cloud" &&
		s.RegistrantNotifications != nil &&
		!*s.RegistrantNotifications &&
		s.RegistrantConfirmation != nil &&
		!*s.RegistrantConfirmation &&
		s.AlternativeHostNotifications != nil &&
		!*s.AlternativeHostNotifications &&
		serviceAlternatives(s.AlternativeHosts, spec.AlternativeHosts, emails)
}

func serviceRegistrationCopy(w RegistrationWork) RegistrationWork {
	w.ExpectedMeeting.AlternativeHosts = slices.Clone(w.ExpectedMeeting.AlternativeHosts)
	w.AlternativeHostEmails = slices.Clone(w.AlternativeHostEmails)
	return w
}
