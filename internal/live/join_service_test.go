package live

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

const servicePermit = "eb19dd50-397a-4b28-973e-af09d4e18788"
const serviceAccount = "9e5fb9b1-414b-4c13-bc72-0923c7444bfa"
const serviceSession = "ba34668d-39ad-411f-a5e0-4a7d9e959c66"
const serviceClass = "e29bc8ee-b50c-448a-8376-f2c54dd217ef"

var serviceTime = time.Date(2030, 2, 3, 10, 0, 0, 0, time.UTC)

func servicePtr[T any](value T) *T { return &value }

func serviceIdentity() identity.Session {
	return identity.Session{ID: serviceSession, Account: identity.Account{ID: serviceAccount}, Key: identity.Key{Issuer: "https://identity.example/", Subject: "subject-1"}, PasswordResetBaseline: "reset-1"}
}

func serviceWork() CredentialWork {
	return CredentialWork{PermitID: servicePermit, ClassID: serviceClass, SessionID: serviceSession, AccountID: serviceAccount, ClassRevision: 7, Purpose: "join", Authority: Authority{AccountID: serviceAccount, Issuer: "https://identity.example/", Subject: "subject-1", PasswordReset: "reset-1"}, ProviderAccountID: "provider-account", MeetingID: "98765432101", RegistrantID: "reg-1", Email: "learner@example.com", DisplayName: "Test Learner", ExpectedMeeting: MeetingSpec{OwnerID: "owner-1", Topic: "Contract law", Correlation: "class-marker", StartsAt: serviceTime, DurationMinutes: 120, AlternativeHosts: []string{"staff-2"}}, AlternativeHostEmails: []string{"staff@example.com"}, ConsumedAt: serviceTime, PermitExpiresAt: serviceTime.Add(time.Minute)}
}

func serviceMeeting() MeetingSnapshot {
	return MeetingSnapshot{ID: "98765432101", UUID: "occurrence=", OwnerID: "owner-1", Type: 2, Topic: "Contract law", Correlation: "class-marker", Status: "waiting", Timezone: "UTC", StartsAt: serviceTime, DurationMinutes: 120, Password: "private-password", ObservedAt: serviceTime, Settings: MeetingSettings{UsePMI: servicePtr(false), JoinBeforeHost: servicePtr(false), ApprovalType: servicePtr(1), AutoRecording: servicePtr("cloud"), AlternativeHosts: []string{"staff@example.com"}, RegistrantNotifications: servicePtr(false), RegistrantConfirmation: servicePtr(false), AlternativeHostNotifications: servicePtr(false)}}
}

func serviceHost(id string) HostFacts {
	email := "owner@example.com"
	if id == "staff-2" {
		email = "staff@example.com"
	}
	return HostFacts{UserID: id, AccountID: "provider-account", Email: email, Active: true, Licensed: true, CloudRecording: servicePtr(true), AutomaticCloudRecording: servicePtr(true), ParticipantNotice: servicePtr(true), HostConfirmation: servicePtr(true), VoiceNotice: servicePtr(true), ObservedAt: serviceTime}
}

type credentialRepoFixture struct {
	mu                  sync.Mutex
	work                CredentialWork
	consumeErr, loadErr error
	consumes, loads     int
	onLoad              func(int, *CredentialWork)
	once                bool
}

func (r *credentialRepoFixture) ConsumePermit(_ context.Context, session identity.Session, id string) (CredentialWork, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.consumes++
	if r.once && r.consumes > 1 {
		return CredentialWork{}, ErrPermitConsumed
	}
	if id != servicePermit || session.ID != serviceSession {
		return CredentialWork{}, ErrValidation
	}
	return r.work, r.consumeErr
}

func (r *credentialRepoFixture) LoadConsumedPermit(_ context.Context, session identity.Session, id string) (CredentialWork, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loads++
	if id != servicePermit || session.ID != serviceSession {
		return CredentialWork{}, ErrValidation
	}
	if r.onLoad != nil {
		r.onLoad(r.loads, &r.work)
	}
	return r.work, r.loadErr
}

type credentialProviderFixture struct {
	mu         sync.Mutex
	calls      []string
	meeting    MeetingSnapshot
	registrant Registrant
	host       func(string) HostFacts
	err        error
	after      func(string)
	zak        *StartCredential
}

func credentialProvider() *credentialProviderFixture {
	return &credentialProviderFixture{meeting: serviceMeeting(), registrant: Registrant{MeetingID: "98765432101", ID: "reg-1", Email: "learner@example.com", Status: "approved", Token: "private-tk", ObservedAt: serviceTime}, host: serviceHost}
}

func (p *credentialProviderFixture) called(name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, name)
	if p.after != nil {
		p.after(name)
	}
	return p.err
}

func (p *credentialProviderFixture) ReadHost(_ context.Context, id string) (HostFacts, error) {
	return p.host(id), p.called("host:" + id)
}
func (p *credentialProviderFixture) ReadMeeting(_ context.Context, id string) (MeetingSnapshot, error) {
	return p.meeting, p.called("meeting:" + id)
}
func (p *credentialProviderFixture) ReadRegistrant(_ context.Context, meeting, id string) (Registrant, error) {
	return p.registrant, p.called("registrant:" + meeting + ":" + id)
}
func (p *credentialProviderFixture) ReadZAK(_ context.Context, id string) (StartCredential, error) {
	value := StartCredential{UserID: id, Value: "private-zak", ObservedAt: serviceTime}
	if p.zak != nil {
		value = *p.zak
	}
	return value, p.called("zak:" + id)
}

type credentialSignerFixture struct {
	mu    sync.Mutex
	calls []SDKClaims
	after func()
	token SDKToken
	err   error
}

func (s *credentialSignerFixture) Sign(in SDKClaims) (SDKToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, in)
	if s.after != nil {
		s.after()
	}
	return s.token, s.err
}

func TestJoinServiceRejectsMalformedTrustedWorkBeforeProvider(t *testing.T) {
	for name, change := range map[string]func(*CredentialWork){
		"permit":               func(w *CredentialWork) { w.PermitID = serviceClass },
		"session":              func(w *CredentialWork) { w.SessionID = serviceClass },
		"account":              func(w *CredentialWork) { w.AccountID = serviceClass },
		"authority":            func(w *CredentialWork) { w.Authority.AccountID = serviceClass },
		"class":                func(w *CredentialWork) { w.ClassID = "bad" },
		"revision":             func(w *CredentialWork) { w.ClassRevision = 0 },
		"unsafe_revision":      func(w *CredentialWork) { w.ClassRevision = 9007199254740992 },
		"purpose":              func(w *CredentialWork) { w.Purpose = "admin" },
		"mixed_roles":          func(w *CredentialWork) { w.ProviderUserID = "owner-1" },
		"registrant":           func(w *CredentialWork) { w.RegistrantID = "" },
		"meeting":              func(w *CredentialWork) { w.MeetingID = "123" },
		"provider_account":     func(w *CredentialWork) { w.ProviderAccountID = "me" },
		"consumed_zero":        func(w *CredentialWork) { w.ConsumedAt = time.Time{} },
		"consumed_future":      func(w *CredentialWork) { w.ConsumedAt = serviceTime.Add(time.Second) },
		"expired":              func(w *CredentialWork) { w.PermitExpiresAt = serviceTime },
		"too_long":             func(w *CredentialWork) { w.PermitExpiresAt = serviceTime.Add(61 * time.Second) },
		"email_case":           func(w *CredentialWork) { w.Email = "Learner@example.com" },
		"email_unicode":        func(w *CredentialWork) { w.Email = "ক@example.com" },
		"email_quoted":         func(w *CredentialWork) { w.Email = `"a b"@example.com` },
		"name_control":         func(w *CredentialWork) { w.DisplayName = "Test\u0085Name" },
		"name_astral_overflow": func(w *CredentialWork) { w.DisplayName = strings.Repeat("𐐀", 201) },
		"alternative_missing":  func(w *CredentialWork) { w.AlternativeHostEmails = nil },
		"alternative_owner":    func(w *CredentialWork) { w.ExpectedMeeting.AlternativeHosts = []string{"owner-1"} },
		"alternative_duplicate": func(w *CredentialWork) {
			w.ExpectedMeeting.AlternativeHosts = []string{"staff-2", "staff-2"}
			w.AlternativeHostEmails = []string{"staff@example.com", "other@example.com"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := &credentialRepoFixture{work: serviceWork()}
			change(&r.work)
			p := credentialProvider()
			signer := serviceSigner()
			got, err := NewJoinService(r, p, signer, func() time.Time { return serviceTime }).Redeem(context.Background(), serviceIdentity(), servicePermit)
			if err != ErrRecovery || got != (JoinCredentials{}) || len(p.calls) > 0 || len(signer.calls) > 0 {
				t.Fatalf("invalid work reached provider: %v", err)
			}
		})
	}
}

func TestJoinServiceRejectsProviderDriftAndWireSecrets(t *testing.T) {
	for name, change := range map[string]func(*credentialProviderFixture){
		"meeting_id":           func(p *credentialProviderFixture) { p.meeting.ID = "98765432102" },
		"owner":                func(p *credentialProviderFixture) { p.meeting.OwnerID = "foreign" },
		"type":                 func(p *credentialProviderFixture) { p.meeting.Type = 8 },
		"topic":                func(p *credentialProviderFixture) { p.meeting.Topic = "foreign" },
		"correlation":          func(p *credentialProviderFixture) { p.meeting.Correlation = "foreign" },
		"clock":                func(p *credentialProviderFixture) { p.meeting.StartsAt = p.meeting.StartsAt.Add(time.Minute) },
		"duration":             func(p *credentialProviderFixture) { p.meeting.DurationMinutes++ },
		"status":               func(p *credentialProviderFixture) { p.meeting.Status = "finished" },
		"timezone":             func(p *credentialProviderFixture) { p.meeting.Timezone = "Asia/Kolkata" },
		"pmi_unknown":          func(p *credentialProviderFixture) { p.meeting.Settings.UsePMI = nil },
		"pmi":                  func(p *credentialProviderFixture) { p.meeting.Settings.UsePMI = servicePtr(true) },
		"approval":             func(p *credentialProviderFixture) { p.meeting.Settings.ApprovalType = servicePtr(0) },
		"recording":            func(p *credentialProviderFixture) { p.meeting.Settings.AutoRecording = servicePtr("local") },
		"notification":         func(p *credentialProviderFixture) { p.meeting.Settings.RegistrantNotifications = servicePtr(true) },
		"alternatives_unknown": func(p *credentialProviderFixture) { p.meeting.Settings.AlternativeHosts = nil },
		"alternatives_extra": func(p *credentialProviderFixture) {
			p.meeting.Settings.AlternativeHosts = []string{"staff-2", "staff@example.com"}
		},
		"password_control": func(p *credentialProviderFixture) { p.meeting.Password = "private-\nsecret" },
		"password_bytes":   func(p *credentialProviderFixture) { p.meeting.Password = strings.Repeat("ক", 43) },
		"old": func(p *credentialProviderFixture) {
			p.meeting.ObservedAt = serviceTime.Add(-15*time.Minute - time.Nanosecond)
		},
		"future":             func(p *credentialProviderFixture) { p.meeting.ObservedAt = serviceTime.Add(time.Nanosecond) },
		"zero":               func(p *credentialProviderFixture) { p.meeting.ObservedAt = time.Time{} },
		"registrant_id":      func(p *credentialProviderFixture) { p.registrant.ID = "foreign" },
		"registrant_meeting": func(p *credentialProviderFixture) { p.registrant.MeetingID = "98765432102" },
		"registrant_email":   func(p *credentialProviderFixture) { p.registrant.Email = "foreign@example.com" },
		"pending":            func(p *credentialProviderFixture) { p.registrant.Status = "pending" },
		"tk_empty":           func(p *credentialProviderFixture) { p.registrant.Token = "" },
		"tk_control":         func(p *credentialProviderFixture) { p.registrant.Token = "private-\u0080token" },
		"tk_size":            func(p *credentialProviderFixture) { p.registrant.Token = strings.Repeat("t", 8193) },
	} {
		t.Run(name, func(t *testing.T) {
			r := &credentialRepoFixture{work: serviceWork()}
			p := credentialProvider()
			change(p)
			signer := serviceSigner()
			got, err := NewJoinService(r, p, signer, func() time.Time { return serviceTime }).Redeem(context.Background(), serviceIdentity(), servicePermit)
			if err != ErrJoinUnavailable || got != (JoinCredentials{}) || len(signer.calls) != 0 {
				t.Fatalf("untrusted evidence accepted: %v", err)
			}
		})
	}
	for _, field := range []string{"active", "licensed", "account", "cloud", "automatic", "notice", "confirmation", "voice"} {
		t.Run(field, func(t *testing.T) {
			r := &credentialRepoFixture{work: serviceWork()}
			p := credentialProvider()
			p.host = func(id string) HostFacts {
				v := serviceHost(id)
				switch field {
				case "active":
					v.Active = false
				case "licensed":
					v.Licensed = false
				case "account":
					v.AccountID = "foreign"
				case "cloud":
					v.CloudRecording = nil
				case "automatic":
					v.AutomaticCloudRecording = servicePtr(false)
				case "notice":
					v.ParticipantNotice = servicePtr(false)
				case "confirmation":
					v.HostConfirmation = nil
				case "voice":
					v.VoiceNotice = servicePtr(false)
				}
				return v
			}
			got, err := NewJoinService(r, p, serviceSigner(), func() time.Time { return serviceTime }).Redeem(context.Background(), serviceIdentity(), servicePermit)
			if err != ErrJoinUnavailable || got != (JoinCredentials{}) || len(p.calls) != 1 {
				t.Fatal("ineligible owner accepted")
			}
		})
	}
}

func TestJoinServiceRejectsClockSignerAndLateContextFailures(t *testing.T) {
	for _, stage := range []string{"expire", "backwards", "invalid_clock", "signer_expiry", "signer_key", "signer_signature", "signer_cancel", "repository_error", "child_deadline", "parent_cancel", "aliased_slice"} {
		t.Run(stage, func(t *testing.T) {
			r := &credentialRepoFixture{work: serviceWork()}
			p := credentialProvider()
			signer := serviceSigner()
			now := serviceTime
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch stage {
			case "expire":
				p.after = func(string) { now = serviceTime.Add(time.Minute) }
			case "backwards":
				p.after = func(string) { now = serviceTime.Add(-time.Second) }
			case "invalid_clock":
				signer.after = func() { now = time.Time{} }
			case "signer_expiry":
				signer.token.ExpiresAt = serviceTime.Add(31 * time.Minute)
			case "signer_key":
				signer.token.Key = "private\nkey"
			case "signer_signature":
				signer.token.Value = strings.Repeat("s", 16385)
			case "signer_cancel":
				signer.err = fmt.Errorf("private-signature: %w", context.Canceled)
			case "repository_error":
				r.onLoad = func(n int, _ *CredentialWork) {
					if n == 4 {
						r.loadErr = fmt.Errorf("private-token: %w", identity.ErrForbidden)
					}
				}
			case "child_deadline":
				p.err = fmt.Errorf("private-provider: %w", context.DeadlineExceeded)
			case "parent_cancel":
				signer.after = cancel
			case "aliased_slice":
				r.onLoad = func(n int, w *CredentialWork) {
					if n == 1 {
						w.AlternativeHostEmails[0] = "changed@example.com"
					}
				}
			}
			got, err := NewJoinService(r, p, signer, func() time.Time { return now }).Redeem(ctx, serviceIdentity(), servicePermit)
			if err == nil || got != (JoinCredentials{}) || strings.Contains(err.Error(), "private") {
				t.Fatalf("late failure leaked output: %v", err)
			}
			if stage == "child_deadline" && (err != context.DeadlineExceeded || ctx.Err() != nil) {
				t.Fatal("child context classification lost")
			}
		})
	}
}

func TestJoinServiceConcurrentOneUseAndBoundaryValues(t *testing.T) {
	r := &credentialRepoFixture{work: serviceWork(), once: true}
	r.work.DisplayName = strings.Repeat("𐐀", 100)
	p := credentialProvider()
	p.meeting.Password = ""
	p.meeting.ObservedAt = serviceTime.Add(-15 * time.Minute)
	p.meeting.Settings.AlternativeHosts = []string{"staff-2"}
	signer := serviceSigner()
	s := NewJoinService(r, p, signer, func() time.Time { return serviceTime })
	results := make(chan error, 12)
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := s.Redeem(context.Background(), serviceIdentity(), servicePermit)
			if err != nil && got != (JoinCredentials{}) {
				results <- errors.New("nonzero denied result")
				return
			}
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	success := 0
	for err := range results {
		if err == nil {
			success++
		} else if err != ErrPermitConsumed {
			t.Fatal(err)
		}
	}
	if success != 1 || len(signer.calls) != 1 || r.consumes != 12 {
		t.Fatal("one-use boundary bypassed")
	}
}

func TestJoinServiceOwnStartCredentialCannotUseOwnerFallback(t *testing.T) {
	for _, field := range []string{"foreign_zak", "foreign_email", "unlicensed", "empty_zak"} {
		t.Run(field, func(t *testing.T) {
			r := &credentialRepoFixture{work: serviceWork()}
			r.work.Purpose = "start"
			r.work.ProviderUserID = "staff-2"
			r.work.RegistrantID = ""
			r.work.Email = "staff@example.com"
			p := credentialProvider()
			switch field {
			case "foreign_zak":
				p.zak = &StartCredential{UserID: "owner-1", Value: "private-zak", ObservedAt: serviceTime}
			case "foreign_email":
				p.host = func(id string) HostFacts {
					v := serviceHost(id)
					if id == "staff-2" {
						v.Email = "owner@example.com"
					}
					return v
				}
			case "unlicensed":
				p.host = func(id string) HostFacts {
					v := serviceHost(id)
					if id == "staff-2" {
						v.Licensed = false
					}
					return v
				}
			case "empty_zak":
				p.zak = &StartCredential{UserID: "staff-2", ObservedAt: serviceTime}
			}
			got, err := NewJoinService(r, p, serviceSigner(), func() time.Time { return serviceTime }).Redeem(context.Background(), serviceIdentity(), servicePermit)
			if err != ErrJoinUnavailable || got != (JoinCredentials{}) || strings.Contains(strings.Join(p.calls, "|"), "zak:owner-1") {
				t.Fatal("start authority fallback")
			}
		})
	}
}

func TestJoinServiceRechecksEvidenceAgeAfterLaterWaits(t *testing.T) {
	r := &credentialRepoFixture{work: serviceWork()}
	p := credentialProvider()
	signer := serviceSigner()
	now := serviceTime
	p.host = func(id string) HostFacts {
		v := serviceHost(id)
		v.ObservedAt = serviceTime.Add(-15 * time.Minute)
		return v
	}
	p.after = func(call string) {
		if strings.HasPrefix(call, "registrant:") {
			now = serviceTime.Add(time.Second)
		}
	}
	got, err := NewJoinService(r, p, signer, func() time.Time { return now }).Redeem(context.Background(), serviceIdentity(), servicePermit)
	if err != ErrJoinUnavailable || got != (JoinCredentials{}) || len(signer.calls) != 0 {
		t.Fatal("later wait reused stale owner evidence")
	}
}

func TestJoinServiceValidatesUserInputDependenciesAndSignerWireShape(t *testing.T) {
	for _, mode := range []string{"permit", "session", "account", "nil_context", "canceled", "nil_service", "nil_repo", "nil_provider", "nil_signer", "nil_clock"} {
		t.Run(mode, func(t *testing.T) {
			r := &credentialRepoFixture{work: serviceWork()}
			p := credentialProvider()
			signer := serviceSigner()
			s := NewJoinService(r, p, signer, func() time.Time { return serviceTime })
			ctx := context.Background()
			session, id := serviceIdentity(), servicePermit
			want := ErrValidation
			switch mode {
			case "permit":
				id = strings.ToUpper(id)
			case "session":
				session.ID = "00000000-0000-0000-0000-000000000000"
			case "account":
				session.Account.ID = "bad"
			case "nil_context":
				ctx = nil
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				want = context.Canceled
			case "nil_service":
				s = nil
				want = ErrUnavailable
			case "nil_repo":
				var missing *credentialRepoFixture
				s.repository = missing
				want = ErrUnavailable
			case "nil_provider":
				var missing *credentialProviderFixture
				s.provider = missing
				want = ErrUnavailable
			case "nil_signer":
				var missing *credentialSignerFixture
				s.signer = missing
				want = ErrUnavailable
			case "nil_clock":
				s.now = nil
				want = ErrUnavailable
			}
			got, err := s.Redeem(ctx, session, id)
			if err != want || got != (JoinCredentials{}) || r.consumes != 0 {
				t.Fatalf("unsafe input: %v", err)
			}
		})
	}
	t.Run("fresh_utc_seconds_and_real_signer", func(t *testing.T) {
		r := &credentialRepoFixture{work: serviceWork()}
		p := credentialProvider()
		signer, err := NewSDKSigner("local-public-key", "local-test-secret")
		if err != nil {
			t.Fatal(err)
		}
		now := serviceTime.Add(750 * time.Millisecond).In(time.FixedZone("test", 19800))
		got, err := NewJoinService(r, p, signer, func() time.Time { return now }).Redeem(context.Background(), serviceIdentity(), servicePermit)
		if err != nil || len(strings.Split(got.Signature, ".")) != 3 || got.SDKKey != "local-public-key" || got.RegistrationStatus != "approved" || !got.ExpiresAt.Equal(serviceTime.Add(30*time.Minute)) {
			t.Fatal("real signer did not receive canonical seconds")
		}
	})
}
func serviceSigner() *credentialSignerFixture {
	return &credentialSignerFixture{token: SDKToken{Value: "private-signature", Key: "public-key", ExpiresAt: serviceTime.Add(30 * time.Minute)}}
}

func serviceAlternativeReadbacks() map[string]struct {
	values  []string
	allowed bool
} {
	return map[string]struct {
		values  []string
		allowed bool
	}{
		"exact_ids":          {[]string{"staff-2", "staff-3"}, true},
		"mixed_case_emails":  {[]string{"STAFF@example.com", "Other@EXAMPLE.COM"}, true},
		"changed_id_case":    {[]string{"STAFF-2", "staff-3"}, false},
		"foreign_email":      {[]string{"foreign@example.com", "other@example.com"}, false},
		"duplicate_email":    {[]string{"STAFF@example.com", "staff@EXAMPLE.COM"}, false},
		"duplicate_identity": {[]string{"staff-2", "STAFF@example.com"}, false},
		"extra_identity":     {[]string{"staff-2", "staff-3", "extra@example.com"}, false},
	}
}

func TestJoinServiceAlternativeReadbackIdentity(t *testing.T) {
	for _, purpose := range []string{"join", "start"} {
		for name, test := range serviceAlternativeReadbacks() {
			t.Run(purpose+"/"+name, func(t *testing.T) {
				r := &credentialRepoFixture{work: serviceWork()}
				r.work.ExpectedMeeting.AlternativeHosts = []string{"staff-2", "staff-3"}
				r.work.AlternativeHostEmails = []string{"staff@example.com", "other@example.com"}
				if purpose == "start" {
					r.work.Purpose, r.work.ProviderUserID, r.work.RegistrantID, r.work.Email = "start", "staff-2", "", "staff@example.com"
				}
				p, signer := credentialProvider(), serviceSigner()
				p.meeting.Settings.AlternativeHosts = test.values
				got, err := NewJoinService(r, p, signer, func() time.Time { return serviceTime }).Redeem(context.Background(), serviceIdentity(), servicePermit)
				if !test.allowed {
					if err != ErrJoinUnavailable || got != (JoinCredentials{}) || len(signer.calls) != 0 {
						t.Fatalf("unbound alternatives released credentials: %v", err)
					}
					return
				}
				if err != nil || got.ClassID != serviceClass || len(signer.calls) != 1 || r.consumes != 1 {
					t.Fatalf("bound alternatives denied: %v", err)
				}
				if purpose == "join" && (got.Role != "student" || got.RegistrantToken == nil || got.ZAK != nil) || purpose == "start" && (got.Role != "host" || got.ZAK == nil || got.RegistrantToken != nil) {
					t.Fatal("role credential isolation changed")
				}
			})
		}
	}
}

func TestJoinServiceDisplayNameCodePointBoundary(t *testing.T) {
	for _, test := range []struct {
		name, value string
		allowed     bool
	}{
		{"supplementary_101", strings.Repeat("𐐀", 101), true},
		{"supplementary_200", strings.Repeat("𐐀", 200), true},
		{"supplementary_201", strings.Repeat("𐐀", 201), false},
		{"mixed_201", strings.Repeat("𐐀", 100) + strings.Repeat("A", 101), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := &credentialRepoFixture{work: serviceWork()}
			r.work.DisplayName = test.value
			p, signer := credentialProvider(), serviceSigner()
			got, err := NewJoinService(r, p, signer, func() time.Time { return serviceTime }).Redeem(context.Background(), serviceIdentity(), servicePermit)
			if !test.allowed {
				if err != ErrRecovery || got != (JoinCredentials{}) || len(p.calls) != 0 || len(signer.calls) != 0 {
					t.Fatalf("oversized name released credentials: %v", err)
				}
				return
			}
			if err != nil || got.UserName != test.value || len(signer.calls) != 1 {
				t.Fatalf("valid name rejected or altered: %v", err)
			}
		})
	}
}

func TestJoinServiceReleasesOnlyRoleBoundCredentials(t *testing.T) {
	for _, host := range []bool{false, true} {
		t.Run(map[bool]string{false: "student", true: "host"}[host], func(t *testing.T) {
			r := &credentialRepoFixture{work: serviceWork()}
			p := credentialProvider()
			signer := serviceSigner()
			role, sdkRole := "student", 0
			if host {
				r.work.Purpose = "start"
				r.work.ProviderUserID = "staff-2"
				r.work.RegistrantID = ""
				r.work.Email = "staff@example.com"
				role = "host"
				sdkRole = 1
			}
			got, err := NewJoinService(r, p, signer, func() time.Time { return serviceTime }).Redeem(context.Background(), serviceIdentity(), servicePermit)
			if err != nil {
				t.Fatal(err)
			}
			if got.ClassID != serviceClass || got.ClassRevision != 7 || got.Role != role || got.MeetingNumber != "98765432101" || got.Password != "private-password" || got.Signature != "private-signature" || got.SDKKey != "public-key" || !got.ExpiresAt.Equal(serviceTime.Add(30*time.Minute)) {
				t.Fatal("credential binding changed")
			}
			if host {
				if got.ZAK == nil || *got.ZAK != "private-zak" || got.RegistrantToken != nil {
					t.Fatal("host credential isolation")
				}
			} else if got.RegistrantToken == nil || *got.RegistrantToken != "private-tk" || got.ZAK != nil {
				t.Fatal("student credential isolation")
			}
			if r.consumes != 1 || len(signer.calls) != 1 || signer.calls[0] != (SDKClaims{MeetingNumber: "98765432101", Role: sdkRole, IssuedAt: serviceTime}) {
				t.Fatal("permit or signer claims changed")
			}
			want := []string{"host:owner-1", "meeting:98765432101", "registrant:98765432101:reg-1"}
			if host {
				want = []string{"host:owner-1", "meeting:98765432101", "host:staff-2", "zak:staff-2"}
			}
			if !reflect.DeepEqual(p.calls, want) || r.loads < len(p.calls)+1 {
				t.Fatal("missing provider binding or authority reload")
			}
		})
	}
}

func TestJoinServiceDeniesChangedAuthorityAfterEveryReadAndSigning(t *testing.T) {
	for stage := 1; stage <= 5; stage++ {
		r := &credentialRepoFixture{work: serviceWork()}
		p := credentialProvider()
		signer := serviceSigner()
		r.work.Purpose = "start"
		r.work.ProviderUserID = "staff-2"
		r.work.RegistrantID = ""
		r.work.Email = "staff@example.com"
		r.onLoad = func(n int, w *CredentialWork) {
			if n == stage {
				w.Authority.PasswordReset = "changed"
			}
		}
		got, err := NewJoinService(r, p, signer, func() time.Time { return serviceTime }).Redeem(context.Background(), serviceIdentity(), servicePermit)
		if err == nil || got != (JoinCredentials{}) {
			t.Fatalf("stage%d released credentials", stage)
		}
	}
}

func TestJoinServiceNeverRetriesConsumedOrLeaksDiagnostics(t *testing.T) {
	for _, in := range []error{ErrPermitConsumed, ErrPermitExpired, identity.ErrForbidden, context.DeadlineExceeded, errors.New("private-secret diagnostic")} {
		r := &credentialRepoFixture{work: serviceWork(), consumeErr: in}
		p := credentialProvider()
		signer := serviceSigner()
		got, err := NewJoinService(r, p, signer, func() time.Time { return serviceTime }).Redeem(context.Background(), serviceIdentity(), servicePermit)
		want := in
		if in.Error() == "private-secret diagnostic" {
			want = ErrUnavailable
		}
		if err != want || got != (JoinCredentials{}) || r.consumes != 1 || len(p.calls) != 0 || len(signer.calls) != 0 {
			t.Fatalf("unsafe consume failure: %v", err)
		}
	}
}
