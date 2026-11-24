package identity

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"
)

type pushLoginTestProvider struct {
	*serviceProvider
	authorization Authorization
	exchange      func(context.Context)
}

func (p *pushLoginTestProvider) AuthorizationURL(a Authorization) (string, error) {
	p.authorization = a
	provider := &Auth0{config: ProviderConfig{Issuer: p.tokens.Claims.Key.Issuer, ClientID: "client", Audience: "audience", RedirectURL: "https://api.example/auth/callback"}}
	return provider.AuthorizationURL(a)
}

func (p *pushLoginTestProvider) Exchange(ctx context.Context, code, verifier, nonce string) (Tokens, error) {
	if code != "code" || verifier != p.authorization.Verifier || nonce != p.authorization.Nonce {
		return Tokens{}, ErrTransaction
	}
	if p.exchange != nil {
		p.exchange(ctx)
	}
	return p.serviceProvider.Exchange(ctx, code, verifier, nonce)
}

type pushLoginTestRepository struct {
	*serviceRepository
	attempt  *pushLoginTestAttempt
	check    func(int) error
	prepare  func(VerifiedLogin) error
	checks   int
	prepares int
	ordinary int
	noHost   bool
	verified VerifiedLogin
}

func (r *pushLoginTestRepository) CheckPushLoginInitiation(context.Context) error {
	r.checks++
	if r.check != nil {
		return r.check(r.checks)
	}
	return nil
}

func (r *pushLoginTestRepository) PreparePushLogin(_ context.Context, v VerifiedLogin) (PushLoginAttempt, error) {
	r.prepares++
	r.verified = v
	if _, err := v.Data(); err != nil {
		return nil, err
	}
	if r.prepare != nil {
		if err := r.prepare(v); err != nil {
			return nil, err
		}
	}
	if r.noHost {
		return nil, nil
	}
	return r.attempt, nil
}

func (r *pushLoginTestRepository) CreateSession(ctx context.Context, in LoginSession) (Session, error) {
	r.ordinary++
	return r.serviceRepository.CreateSession(ctx, in)
}

type pushLoginTestAttempt struct {
	repository    *serviceRepository
	host          PushLoginHost
	securityID    string
	security      func() error
	create        func(*Session) error
	final         func(context.Context) error
	input         LoginSession
	securityCalls int
	creates       int
	finals        int
}

func (a *pushLoginTestAttempt) Host() PushLoginHost         { return a.host }
func (a *pushLoginTestAttempt) SecurityOperationID() string { return a.securityID }
func (a *pushLoginTestAttempt) EnsureSecurity(ctx context.Context, now time.Time, age time.Duration, fetch func(context.Context) (SecurityState, error)) (SecuritySnapshot, error) {
	a.securityCalls++
	if a.security != nil {
		if err := a.security(); err != nil {
			return SecuritySnapshot{}, err
		}
	}
	return a.repository.EnsureSecurity(ctx, a.host.Key, now, age, fetch)
}

func (a *pushLoginTestAttempt) CreateSession(ctx context.Context, in LoginSession) (Session, error) {
	a.creates++
	a.input = in
	s, err := a.repository.CreateSession(ctx, in)
	if err != nil {
		return Session{}, err
	}
	s.Account.ID = a.host.AccountID
	if a.create != nil {
		if err := a.create(&s); err != nil {
			return Session{}, err
		}
	}
	a.repository.session = s
	return s, nil
}

func (a *pushLoginTestAttempt) CheckIssuance(ctx context.Context, v LoginIssuance) error {
	a.finals++
	data, err := v.Data()
	if err != nil || data.Host != a.host || data.Session != loginSessionBinding(a.repository.session) || data.SessionOperationID != a.input.Session.ID {
		return ErrRecoveryUnavailable
	}
	if a.final != nil {
		return a.final(ctx)
	}
	return nil
}

func pushLoginFixture(t *testing.T) (*Service, *pushLoginTestRepository, *pushLoginTestProvider, *time.Time) {
	t.Helper()
	s, base, p, _ := serviceFixture(t)
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	p.tokens.Claims.IssuedAt = now.Add(-time.Minute)
	p.tokens.Claims.ExpiresAt = now.Add(15 * time.Minute)
	p.claims = p.tokens.Claims
	base.snapshot.CheckedAt = now
	base.session = Session{}
	a := &pushLoginTestAttempt{repository: base, host: PushLoginHost{ID: uuid.NewString(), AccountID: uuid.NewString(), Key: p.claims.Key, IntentHash: sha256.Sum256([]byte("original host"))}}
	r := &pushLoginTestRepository{serviceRepository: base, attempt: a}
	provider := &pushLoginTestProvider{serviceProvider: p}
	s.repository, s.provider = r, provider
	return s, r, provider, &now
}

func beginPushLoginTest(t *testing.T, s *Service) (LoginStart, string) {
	t.Helper()
	start, err := s.BeginLogin(context.Background(), "/account/security")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(start.URL)
	if err != nil {
		t.Fatal(err)
	}
	return start, u.Query().Get("state")
}

func TestPendingPushLoginValidatedCarrier(t *testing.T) {
	s, r, p, now := pushLoginFixture(t)
	r.attempt.securityID = uuid.NewString()
	start, state := beginPushLoginTest(t, s)
	transaction := *r.tx
	u, _ := url.Parse(start.URL)
	q := u.Query()
	if r.checks != 2 || r.prepares != 0 || r.session.ID != "" || q.Get("nonce") != transaction.Nonce ||
		q.Get("code_challenge") != oauth2.S256ChallengeFromVerifier(transaction.Verifier) ||
		transaction.BrowserHash != sha256.Sum256([]byte(start.BrowserToken)) || transaction.StateHash != sha256.Sum256([]byte(state)) {
		t.Fatal("initiation acquired authority or changed browser transaction")
	}
	result, issuance, err := s.CompleteLogin(context.Background(), state, start.BrowserToken, "code", "")
	if err != nil || issuance == nil || r.tx != nil || p.exchanges != 1 || r.prepares != 1 || r.ordinary != 0 || r.attempt.creates != 1 {
		t.Fatal("bound callback did not reach the dedicated creation path", err)
	}
	data, err := issuance.Data()
	if err != nil || data.Host != r.attempt.host || data.SessionOperationID != result.Session.ID ||
		data.SecurityOperationID != r.attempt.securityID || data.Verified.StateHash != transaction.StateHash ||
		data.Verified.BrowserHash != transaction.BrowserHash || data.Verified.Profile.Email != "student@example.test" ||
		data.Verified.Claims != p.tokens.Claims || data.Verified.Key != p.tokens.Profile.Key ||
		!data.Verified.TransactionExpiresAt.Equal(transaction.ExpiresAt) || data.Verified.Deadline.After(transaction.ExpiresAt) ||
		data.Verified.Deadline.After(now.Add(31*time.Second)) || data.Security.Revision != r.snapshot.Revision ||
		r.attempt.input.AccessIssuedAt != p.tokens.Claims.IssuedAt {
		t.Fatal("verified callback or original operation binding changed", err)
	}
	if result.ReturnPath != "/account/security" || result.Session.Account.ID != data.Host.AccountID || result.Session.Generation != 1 {
		t.Fatal("replacement escaped original account or return path")
	}
	if raw, err := s.cipher.Open(result.Session.RefreshCiphertext, credentialBinding(result.Session)); err != nil || raw != p.tokens.RefreshToken {
		t.Fatal("new refresh credential did not use original new-session binding", err)
	}
	if err := s.CheckLoginIssuance(context.Background(), result, issuance); err != nil || r.attempt.finals != 1 {
		t.Fatal("exact final proof refused", err)
	}
	if _, _, err := s.CompleteLogin(context.Background(), state, start.BrowserToken, "code", ""); err == nil || p.exchanges != 1 {
		t.Fatal("consumed callback replayed")
	}
}

func TestPendingPushLoginValidationPrecedesAssociation(t *testing.T) {
	for _, mode := range []string{"browser", "provider_error", "issuer", "profile", "empty_access", "empty_refresh", "email", "issued_future", "expired", "bound_subject"} {
		t.Run(mode, func(t *testing.T) {
			s, r, p, now := pushLoginFixture(t)
			start, state := beginPushLoginTest(t, s)
			browser, providerError := start.BrowserToken, ""
			switch mode {
			case "browser":
				browser = "other"
			case "provider_error":
				providerError = "access_denied"
			case "issuer":
				p.tokens.Claims.Key.Issuer = "https://foreign.example/"
			case "profile":
				p.tokens.Profile.Key.Subject = "auth0|different"
			case "empty_access":
				p.tokens.AccessToken = ""
			case "empty_refresh":
				p.tokens.RefreshToken = ""
			case "email":
				p.tokens.Profile.Email = "invalid"
			case "issued_future":
				p.tokens.Claims.IssuedAt = now.Add(time.Second)
			case "expired":
				p.tokens.Claims.ExpiresAt = *now
			case "bound_subject":
				r.tx.Reauthentication = &ReauthenticationBinding{SessionID: uuid.NewString(), Generation: 2, Key: Key{Issuer: p.claims.Key.Issuer, Subject: "auth0|other"}}
			}
			result, proof, err := s.CompleteLogin(context.Background(), state, browser, "code", providerError)
			if err == nil || proof != nil || result.AccessToken != "" || r.tx != nil || r.prepares != 0 || r.attempt.securityCalls != 0 || r.attempt.creates != 0 || r.ordinary != 0 {
				t.Fatal("invalid callback reached pending-host authority")
			}
		})
	}
}

func TestPendingPushLoginPreparationFreshness(t *testing.T) {
	for _, path := range []string{"pending_host", "no_host"} {
		t.Run(path, func(t *testing.T) {
			for _, mode := range []string{"valid_before", "token_expired", "transaction_expired", "canceled", "valid_after"} {
				t.Run(mode, func(t *testing.T) {
					s, r, p, now := pushLoginFixture(t)
					r.noHost = path == "no_host"
					if mode == "token_expired" {
						p.tokens.Claims.ExpiresAt = now.Add(time.Second)
					}
					start, state := beginPushLoginTest(t, s)
					transaction := *r.tx
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					securityReads := 0
					r.lookup = func() { securityReads++ }
					r.prepare = func(v VerifiedLogin) error {
						data, err := v.Data()
						if err != nil || !now.Before(data.Claims.ExpiresAt) || !now.Before(data.TransactionExpiresAt) ||
							!time.Now().Before(data.Deadline) || !validPushLoginHost(r.attempt.host, data.Key) {
							t.Fatal("preparation did not receive a current valid callback and host")
						}
						switch mode {
						case "token_expired":
							*now = data.Claims.ExpiresAt
							if !now.Before(transaction.ExpiresAt) || !time.Now().Before(data.Deadline) {
								t.Fatal("token expiry control also expired the transaction or request")
							}
						case "transaction_expired":
							*now = transaction.ExpiresAt
							if !now.Before(data.Claims.ExpiresAt) || !time.Now().Before(data.Deadline) {
								t.Fatal("transaction expiry control also expired the token or request")
							}
						case "canceled":
							cancel()
						}
						r.snapshot.CheckedAt = *now
						return nil
					}
					result, proof, err := s.CompleteLogin(ctx, state, start.BrowserToken, "code", "")
					if r.tx != nil || p.exchanges != 1 || r.prepares != 1 {
						t.Fatal("callback did not consume the original transaction and reach association")
					}
					if mode != "valid_before" && mode != "valid_after" {
						if err == nil || proof != nil || !reflect.DeepEqual(result, LoginResult{}) || securityReads != 0 ||
							r.attempt.securityCalls != 0 || r.attempt.creates != 0 || r.ordinary != 0 {
							t.Fatalf("expired preparation reached security or session work: error=%t proof=%t security=%d bound_security=%d creates=%d ordinary=%d", err != nil, proof != nil, securityReads, r.attempt.securityCalls, r.attempt.creates, r.ordinary)
						}
						return
					}
					if err != nil || result.AccessToken == "" || securityReads != 1 {
						t.Fatal("current preparation did not reach security and session creation", err)
					}
					if r.noHost {
						if proof != nil || r.ordinary != 1 || r.attempt.securityCalls != 0 || r.attempt.creates != 0 {
							t.Fatal("complete ordinary history changed its creation path")
						}
					} else if proof == nil || r.ordinary != 0 || r.attempt.securityCalls != 1 || r.attempt.creates != 1 {
						t.Fatal("current host did not retain its dedicated creation path")
					} else if err := s.CheckLoginIssuance(context.Background(), result, proof); err != nil {
						t.Fatal("restored current callback failed final issuance", err)
					}
				})
			}
		})
	}
}

func TestPendingPushLoginDedicatedRefusals(t *testing.T) {
	for _, mode := range []string{"association", "host_key", "host_account", "security", "security_age", "host_changed", "security_id", "expired_after_security", "create", "session_account", "session_id", "changed_child"} {
		t.Run(mode, func(t *testing.T) {
			s, r, p, now := pushLoginFixture(t)
			start, state := beginPushLoginTest(t, s)
			switch mode {
			case "association":
				r.prepare = func(VerifiedLogin) error { return ErrRecoveryUnavailable }
			case "host_key":
				r.attempt.host.Key.Subject = "auth0|foreign"
			case "host_account":
				r.attempt.host.AccountID = ""
			case "security":
				r.attempt.security = func() error { return ErrSecurityUnavailable }
			case "security_age":
				r.snapshot.CheckedAt = now.Add(-SecurityFreshness - time.Second)
			case "host_changed":
				r.attempt.security = func() error { r.attempt.host.ID = uuid.NewString(); return nil }
			case "security_id":
				r.attempt.securityID = "replacement"
			case "expired_after_security":
				r.attempt.security = func() error { *now = p.tokens.Claims.ExpiresAt; return nil }
			case "create":
				r.attempt.create = func(*Session) error { return ErrRecoveryUnavailable }
			case "session_account":
				r.attempt.create = func(s *Session) error { s.Account.ID = uuid.NewString(); return nil }
			case "session_id":
				r.attempt.create = func(s *Session) error { s.ID = uuid.NewString(); return nil }
			case "changed_child":
				r.attempt.create = func(*Session) error { r.attempt.securityID = uuid.NewString(); return nil }
			}
			result, proof, err := s.CompleteLogin(context.Background(), state, start.BrowserToken, "code", "")
			if err == nil || proof != nil || result.AccessToken != "" || r.ordinary != 0 || r.tx != nil {
				t.Fatal("failed pending proof fell back or returned authority")
			}
			if (mode == "association" || mode == "host_key" || mode == "host_account") && (r.attempt.securityCalls != 0 || r.attempt.creates != 0) {
				t.Fatal("foreign association reached security or session mutation")
			}
		})
	}
}

func TestPendingPushLoginIssuanceRechecks(t *testing.T) {
	for _, mode := range []string{"token", "session", "ciphertext", "csrf", "return", "host", "child", "other_service", "canceled", "final_error", "expired_after_wait"} {
		t.Run(mode, func(t *testing.T) {
			s, r, _, now := pushLoginFixture(t)
			start, state := beginPushLoginTest(t, s)
			result, proof, err := s.CompleteLogin(context.Background(), state, start.BrowserToken, "code", "")
			if err != nil || proof == nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			checker := s
			switch mode {
			case "token":
				result.AccessToken = "substituted"
			case "session":
				result.Session.Generation++
			case "ciphertext":
				result.Session.RefreshCiphertext = []byte("substituted")
			case "csrf":
				result.Session.CSRFToken = "substituted"
			case "return":
				result.ReturnPath = "/account"
			case "host":
				r.attempt.host.ID = uuid.NewString()
			case "child":
				r.attempt.securityID = uuid.NewString()
			case "other_service":
				copy := *s
				checker = &copy
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "final_error":
				r.attempt.final = func(context.Context) error { return ErrRecoveryUnavailable }
			case "expired_after_wait":
				r.attempt.final = func(context.Context) error { *now = now.Add(TransactionTTL); return nil }
			}
			if err := checker.CheckLoginIssuance(ctx, result, proof); err == nil {
				t.Fatal("changed final authority accepted")
			}
			wantFinals := 0
			if mode == "final_error" || mode == "expired_after_wait" {
				wantFinals = 1
			}
			if r.attempt.finals != wantFinals {
				t.Fatal("refusal did not reach its intended proof boundary")
			}
		})
	}
}

func TestPendingPushLoginOrdinaryAndInitiation(t *testing.T) {
	for _, mode := range []string{"ordinary_complete", "no_host", "initial_hold", "post_persist_hold", "missing_port"} {
		t.Run(mode, func(t *testing.T) {
			s, r, _, _ := pushLoginFixture(t)
			if mode == "initial_hold" || mode == "post_persist_hold" {
				r.check = func(count int) error {
					if mode == "initial_hold" || count == 2 {
						return ErrRecoveryUnavailable
					}
					return nil
				}
			}
			if mode == "missing_port" {
				s.repository = r.serviceRepository
			}
			start, err := s.BeginLogin(context.Background(), "/account/security")
			if mode == "initial_hold" || mode == "post_persist_hold" || mode == "missing_port" {
				if err == nil || start.URL != "" || start.BrowserToken != "" || r.prepares != 0 {
					t.Fatal("unproved initiation returned redirect authority")
				}
				if mode == "post_persist_hold" && r.tx == nil {
					t.Fatal("post-persistence check was not reached")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			u, _ := url.Parse(start.URL)
			var result LoginResult
			if mode == "ordinary_complete" {
				result, err = s.Complete(context.Background(), u.Query().Get("state"), start.BrowserToken, "code", "")
				if r.prepares != 0 {
					t.Fatal("ordinary Complete acquired pending exception")
				}
			} else {
				r.noHost = true
				var proof *LoginIssuance
				result, proof, err = s.CompleteLogin(context.Background(), u.Query().Get("state"), start.BrowserToken, "code", "")
				if proof != nil {
					t.Fatal("complete ordinary history minted pending proof")
				}
			}
			if err != nil || result.AccessToken == "" || r.ordinary != 1 || r.attempt.creates != 0 {
				t.Fatal("ordinary login path changed", err)
			}
		})
	}
}

func TestPendingPushLoginCopiedBindingAndDeadline(t *testing.T) {
	s, r, p, _ := pushLoginFixture(t)
	original := Session{ID: uuid.NewString(), Generation: 7, Key: p.tokens.Claims.Key}
	start, err := s.BeginSecurity(context.Background(), &original)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(start.URL)
	r.tx.ExpiresAt = time.Now().Add(20 * time.Second)
	var exchangeDeadline time.Time
	p.exchange = func(ctx context.Context) { exchangeDeadline, _ = ctx.Deadline() }
	result, proof, err := s.CompleteLogin(context.Background(), u.Query().Get("state"), start.BrowserToken, "code", "")
	if err != nil || proof == nil {
		t.Fatal(err)
	}
	data, err := proof.Data()
	want := ReauthenticationBinding{SessionID: original.ID, Generation: original.Generation, Key: original.Key}
	if err != nil || data.Verified.Reauthentication == nil || *data.Verified.Reauthentication != want ||
		!reflect.DeepEqual(r.attempt.input.Reauthentication, &want) || !exchangeDeadline.Equal(data.Verified.Deadline) ||
		!exchangeDeadline.Equal(data.Verified.TransactionExpiresAt) {
		t.Fatal("original binding or inherited transaction deadline lost", err)
	}
	data.Verified.Reauthentication.Generation++
	verified, err := r.verified.Data()
	if err != nil {
		t.Fatal(err)
	}
	verified.Reauthentication.SessionID = uuid.NewString()
	again, err := proof.Data()
	if err != nil || *again.Verified.Reauthentication != want {
		t.Fatal("read-only carrier accessor aliased its original", err)
	}
	if err := s.CheckLoginIssuance(context.Background(), result, proof); err != nil {
		t.Fatal(err)
	}
	if _, err := (VerifiedLogin{}).Data(); err == nil {
		t.Fatal("zero provider proof accepted")
	}
	if _, err := (LoginIssuance{}).Data(); err == nil {
		t.Fatal("zero issuance proof accepted")
	}
	if err := s.CheckLoginIssuance(context.Background(), result, nil); !errors.Is(err, ErrRecoveryUnavailable) {
		t.Fatal("missing final proof accepted")
	}
}
