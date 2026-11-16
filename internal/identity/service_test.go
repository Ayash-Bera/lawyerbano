package identity

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type serviceProvider struct {
	claims    AccessClaims
	tokens    Tokens
	refresh   func(context.Context, string) (Tokens, error)
	exchanges int
}

func (p *serviceProvider) AuthorizationURL(a Authorization) (string, error) {
	return "https://issuer.example/authorize?state=" + a.State, nil
}
func (p *serviceProvider) Exchange(context.Context, string, string, string) (Tokens, error) {
	p.exchanges++
	return p.tokens, nil
}
func (p *serviceProvider) ValidateAccess(_ context.Context, token string) (AccessClaims, error) {
	if token == "invalid" {
		return AccessClaims{}, ErrInvalidToken
	}
	return p.claims, nil
}
func (p *serviceProvider) Refresh(ctx context.Context, token string) (Tokens, error) {
	return p.refresh(ctx, token)
}
func (p *serviceProvider) Security(context.Context, Key) (SecurityState, error) {
	return SecurityState{Exists: true}, nil
}

type serviceRepository struct {
	mu                                      sync.Mutex
	tx                                      *Transaction
	session                                 Session
	snapshot                                SecuritySnapshot
	securityError, createError, finishError error
	lookup                                  func()
}

func (r *serviceRepository) PutTransaction(_ context.Context, tx Transaction) error {
	r.tx = &tx
	return nil
}
func (r *serviceRepository) TakeTransaction(_ context.Context, state, browser Digest, now time.Time) (Transaction, error) {
	if r.tx == nil {
		return Transaction{}, ErrTransaction
	}
	tx := *r.tx
	r.tx = nil
	if tx.StateHash != state || tx.BrowserHash != browser || !now.Before(tx.ExpiresAt) {
		return Transaction{}, ErrTransaction
	}
	return tx, nil
}
func (r *serviceRepository) CreateSession(_ context.Context, input LoginSession) (Session, error) {
	if r.createError != nil {
		return Session{}, r.createError
	}
	if input.SecurityRevision != r.snapshot.Revision {
		return Session{}, ErrSessionStale
	}
	r.session = input.Session
	r.session.Account = Account{ID: "account"}
	return r.session, nil
}
func (r *serviceRepository) SessionByToken(_ context.Context, hash Digest) (Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session.AccessHash != hash {
		return Session{}, ErrSessionStale
	}
	return r.session, nil
}
func (r *serviceRepository) TouchSession(_ context.Context, id string, generation uint64, now time.Time) (Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session.ID != id || r.session.Generation != generation || r.session.Rotating || r.session.Revoked {
		return Session{}, ErrSessionStale
	}
	r.session.IdleExpiresAt = now.Add(IdleLifetime)
	if r.session.IdleExpiresAt.After(r.session.AbsoluteExpiresAt) {
		r.session.IdleExpiresAt = r.session.AbsoluteExpiresAt
	}
	return r.session, nil
}
func (r *serviceRepository) RevokeSession(_ context.Context, id string, generation uint64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session.ID == id && r.session.Generation == generation {
		r.session.Revoked = true
	}
	return nil
}
func (r *serviceRepository) BeginRotation(_ context.Context, id string, generation uint64, hash Digest, _ time.Time) (Rotation, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session.ID != id || r.session.Generation != generation || r.session.AccessHash != hash || r.session.Rotating || r.session.Revoked {
		return Rotation{}, ErrSessionStale
	}
	r.session.Rotating = true
	return Rotation{ID: "persisted-operation", Session: r.session}, nil
}
func (r *serviceRepository) FinishRotation(_ context.Context, claim Rotation, tokens SessionTokens) (Session, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finishError != nil {
		return Session{}, r.finishError
	}
	if !r.session.Rotating || r.session.Generation != claim.Session.Generation || r.session.Revoked {
		return Session{}, ErrSessionStale
	}
	r.session.Generation++
	r.session.Rotating = false
	r.session.AccessHash = tokens.AccessHash
	r.session.AccessExpiresAt = tokens.AccessExpiresAt
	r.session.RefreshCiphertext = tokens.RefreshCiphertext
	r.session.CSRFToken = tokens.CSRFToken
	return r.session, nil
}
func (r *serviceRepository) AbortRotation(_ context.Context, claim Rotation) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session.Generation == claim.Session.Generation {
		r.session.Revoked = true
	}
	return nil
}
func (r *serviceRepository) EnsureSecurity(_ context.Context, _ Key, _ time.Time, _ time.Duration, _ func(context.Context) (SecurityState, error)) (SecuritySnapshot, error) {
	if r.lookup != nil {
		r.lookup()
	}
	return r.snapshot, r.securityError
}

func serviceFixture(t *testing.T) (*Service, *serviceRepository, *serviceProvider, time.Time) {
	t.Helper()
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	key := Key{Issuer: "https://issuer.example/", Subject: "auth0|learner"}
	claims := AccessClaims{Key: key, IssuedAt: now.Add(-14 * time.Minute), ExpiresAt: now.Add(time.Minute)}
	p := &serviceProvider{claims: claims, tokens: Tokens{AccessToken: "old-access", RefreshToken: "old-refresh", Claims: claims, Profile: Profile{Key: key, Email: "Student@Example.Test", Name: "Student"}}}
	cipher, err := NewTokenCipher(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	credential, err := cipher.Seal("old-refresh", "session:1")
	if err != nil {
		t.Fatal(err)
	}
	r := &serviceRepository{snapshot: SecuritySnapshot{SecurityState: SecurityState{Exists: true}, CheckedAt: now, Revision: 1}, session: Session{ID: "session", Account: Account{ID: "account"}, Key: key, Generation: 1, AccessHash: sha256.Sum256([]byte("old-access")), RefreshCiphertext: credential, CSRFToken: "csrf", AccessExpiresAt: claims.ExpiresAt, AbsoluteExpiresAt: now.Add(8 * time.Hour), IdleExpiresAt: now.Add(30 * time.Minute)}}
	s, err := NewService(Config{Issuer: key.Issuer, AllowedOrigin: "https://app.example"}, p, r, cipher)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return now }
	p.refresh = func(context.Context, string) (Tokens, error) {
		result := p.tokens
		result.AccessToken = "new-access"
		result.RefreshToken = "new-refresh"
		result.Claims.ExpiresAt = now.Add(15 * time.Minute)
		return result, nil
	}
	return s, r, p, now
}

func TestLoginBrowserBindingAndConsumption(t *testing.T) {
	for _, failure := range []string{"", "browser", "state", "expired", "provider", "conflict", "recovery"} {
		t.Run(failure, func(t *testing.T) {
			s, r, p, now := serviceFixture(t)
			start, err := s.Begin(context.Background(), "/learn/batch")
			if err != nil {
				t.Fatal(err)
			}
			u, _ := url.Parse(start.URL)
			state := u.Query().Get("state")
			browser := start.BrowserToken
			if state == "" || browser == "" || state == browser || r.tx.Nonce == state || r.tx.Verifier == state {
				t.Fatal("missing independent browser binding")
			}
			providerError := ""
			switch failure {
			case "browser":
				browser = "other-browser"
			case "state":
				state = "other-state"
			case "expired":
				s.now = func() time.Time { return now.Add(10 * time.Minute) }
			case "provider":
				providerError = "access_denied"
			case "conflict":
				r.createError = ErrEmailConflict
			case "recovery":
				r.createError = ErrRecoveryUnavailable
			}
			result, err := s.Complete(context.Background(), state, browser, "code", providerError)
			if failure == "" {
				if err != nil || result.AccessToken != "old-access" || result.ReturnPath != "/learn/batch" || result.Session.ID == "" {
					t.Fatalf("login: %v", err)
				}
				if !result.Session.AbsoluteExpiresAt.Equal(now.Add(8*time.Hour)) || !result.Session.IdleExpiresAt.Equal(now.Add(30*time.Minute)) {
					t.Fatal("session deadlines incorrect")
				}
			} else if err == nil || result.AccessToken != "" {
				t.Fatal("failed login returned credentials")
			}
			if _, err = s.Complete(context.Background(), state, browser, "code", ""); err == nil {
				t.Fatal("consumed transaction replayed")
			}
			if failure != "" && failure != "conflict" && failure != "recovery" && p.exchanges != 0 {
				t.Fatal("invalid browser transaction reached exchange")
			}
		})
	}
}

func TestReturnPaths(t *testing.T) {
	for _, path := range []string{"", "/account", "/account/complete-profile", "/account/security", "/learn", "/learn/batch/lesson", "/teach/classes", "/staff"} {
		s, _, _, _ := serviceFixture(t)
		if _, err := s.Begin(context.Background(), path); err != nil {
			t.Errorf("safe return %q rejected", path)
		}
	}
	for _, path := range []string{"https://elsewhere.test", "//elsewhere.test", "/learn?token=x", "/learn#x", "/learn\\x", "/learner", "/account/unknown", "/learn/../auth", "/learn/%2e%2e/auth", "/learn/%2f%2felsewhere", "/learn/\nheader"} {
		s, _, _, _ := serviceFixture(t)
		if _, err := s.Begin(context.Background(), path); err == nil {
			t.Errorf("unsafe return %q accepted", path)
		}
	}
}

func TestPurchaseReturnPaths(t *testing.T) {
	id := "a85d9161-56ac-48e4-9928-9092d31dcf9a"
	for _, value := range []string{"/checkout?batch=" + id, "/orders/" + id, "/account/complete-profile?return_to=%2Fcheckout%3Fbatch%3D" + id, "/account/complete-profile?return_to=%2Forders%2F" + id} {
		if !allowedReturnPath(value) {
			t.Errorf("safe purchase return rejected: %s", value)
		}
	}
	for _, value := range []string{"/checkout", "/checkout?batch=" + id + "&price=10", "/checkout?batch=" + id + "&batch=" + id, "/orders/" + strings.ToUpper(id), "/orders/00000000-0000-0000-0000-000000000000", "/orders/" + id + "?token=x", "/account/complete-profile?return_to=%2F%2Fevil.test", "/account/complete-profile?return_to=%252Forders%252F" + id, "/account/complete-profile?return_to=%2Faccount%2Fcomplete-profile"} {
		if allowedReturnPath(value) {
			t.Errorf("unsafe purchase return accepted: %s", value)
		}
	}
}

func TestRefundAndDocumentReturnPaths(t *testing.T) {
	id := "a85d9161-56ac-48e4-9928-9092d31dcf9a"
	for _, suffix := range []string{"refunds", "documents"} {
		value := "/orders/" + id + "/" + suffix
		if !allowedReturnPath(value) || !allowedReturnPath("/account/complete-profile?return_to="+url.QueryEscape(value)) {
			t.Errorf("safe financial history return rejected: %s", value)
		}
		for _, bad := range []string{value + "/", value + "/extra", value + "?token=x", "/orders/" + strings.ToUpper(id) + "/" + suffix, strings.ReplaceAll(value, "/", "%2F")} {
			if allowedReturnPath(bad) {
				t.Errorf("unsafe financial return accepted: %s", bad)
			}
		}
	}
}

func TestAuthenticationBoundaries(t *testing.T) {
	for _, scenario := range []string{"incomplete-valid", "invalid-jwt", "expired-jwt", "absolute", "idle", "revoked", "rotating", "disabled", "wrong-binding", "wrong-subject", "stale-security", "future-security", "security-error", "deleted", "provider-blocked", "changed-empty-reset", "late-local-block"} {
		t.Run(scenario, func(t *testing.T) {
			s, r, p, now := serviceFixture(t)
			raw := "old-access"
			switch scenario {
			case "invalid-jwt":
				raw = "invalid"
			case "expired-jwt":
				p.claims.ExpiresAt = now
			case "absolute":
				r.session.AbsoluteExpiresAt = now
			case "idle":
				r.session.IdleExpiresAt = now
			case "revoked":
				r.session.Revoked = true
			case "rotating":
				r.session.Rotating = true
			case "disabled":
				r.session.Account.Disabled = true
			case "wrong-binding":
				raw = "different-token"
			case "wrong-subject":
				p.claims.Key.Subject = "another"
			case "stale-security":
				r.snapshot.CheckedAt = now.Add(-5*time.Minute - time.Nanosecond)
			case "future-security":
				r.snapshot.CheckedAt = now.Add(time.Nanosecond)
			case "security-error":
				r.securityError = ErrProviderUnavailable
			case "deleted":
				r.snapshot.Exists = false
			case "provider-blocked":
				r.snapshot.Blocked = true
			case "changed-empty-reset":
				r.snapshot.PasswordReset = "new-reset"
			case "late-local-block":
				r.lookup = func() { r.session.Account.Disabled = true }
			}
			result, err := s.Authenticate(context.Background(), raw)
			if scenario == "incomplete-valid" {
				if err != nil || result.Session.Account.ID != "account" {
					t.Fatalf("profile completion unavailable: %v", err)
				}
			} else if err == nil {
				t.Fatal("unsafe authorization accepted")
			}
			if scenario == "changed-empty-reset" && !r.session.Revoked {
				t.Fatal("reset did not revoke local session")
			}
		})
	}
}

func TestRefreshPersistsBeforeExchangeAndRetiresOldBinding(t *testing.T) {
	s, r, p, _ := serviceFixture(t)
	original := p.refresh
	p.refresh = func(ctx context.Context, credential string) (Tokens, error) {
		if !r.session.Rotating || credential != "old-refresh" {
			t.Fatal("rotation dispatched without durable claim or correct credential")
		}
		return original(ctx, credential)
	}
	result, err := s.Refresh(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"})
	if err != nil || result.AccessToken != "new-access" || result.Session.Generation != 2 || result.Session.CSRFToken == "csrf" {
		t.Fatalf("refresh: %v", err)
	}
	if _, err = s.Authenticate(context.Background(), "old-access"); !errors.Is(err, ErrSessionStale) {
		t.Fatalf("old binding accepted: %v", err)
	}
	credential, err := s.cipher.Open(result.Session.RefreshCiphertext, "session:2")
	if err != nil || credential != "new-refresh" {
		t.Fatal("new credential binding not persisted")
	}
}

func TestRefreshFailuresNeverReturnCredentialsOrReuseOldRefresh(t *testing.T) {
	for _, scenario := range []string{"unknown-exchange", "missing-rotated-token", "same-refresh", "wrong-subject", "finish-recovery"} {
		t.Run(scenario, func(t *testing.T) {
			s, r, p, _ := serviceFixture(t)
			original := p.refresh
			calls := 0
			p.refresh = func(ctx context.Context, credential string) (Tokens, error) {
				calls++
				tokens, err := original(ctx, credential)
				switch scenario {
				case "unknown-exchange":
					return Tokens{}, context.DeadlineExceeded
				case "missing-rotated-token":
					tokens.RefreshToken = ""
				case "same-refresh":
					tokens.RefreshToken = credential
				case "wrong-subject":
					tokens.Claims.Key.Subject = "someone-else"
				}
				return tokens, err
			}
			if scenario == "finish-recovery" {
				r.finishError = ErrRecoveryUnavailable
			}
			for range 2 {
				result, err := s.Refresh(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"})
				if err == nil || result.AccessToken != "" {
					t.Fatal("failed rotation returned credentials")
				}
			}
			if calls != 1 || !r.session.Revoked {
				t.Fatal("ambiguous credential reused")
			}
		})
	}
}

func TestConcurrentRefreshLoserCannotReturnCookieMaterial(t *testing.T) {
	s, _, p, _ := serviceFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	original := p.refresh
	p.refresh = func(ctx context.Context, credential string) (Tokens, error) {
		close(entered)
		<-release
		return original(ctx, credential)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.Refresh(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"})
		done <- err
	}()
	<-entered
	loser, err := s.Refresh(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"})
	close(release)
	if !errors.Is(err, ErrSessionStale) || loser.AccessToken != "" {
		t.Fatalf("loser response: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestMutationProofAndActivity(t *testing.T) {
	for _, proof := range []Proof{{}, {Origin: "https://other.example", CSRF: "csrf"}, {Origin: "https://app.example/", CSRF: "csrf"}, {Origin: "https://app.example", CSRF: "wrong"}} {
		s, _, _, _ := serviceFixture(t)
		if _, err := s.Activity(context.Background(), "old-access", proof); !errors.Is(err, ErrForbidden) {
			t.Fatal("activity accepted invalid proof")
		}
		if _, err := s.Refresh(context.Background(), "old-access", proof); !errors.Is(err, ErrForbidden) {
			t.Fatal("refresh accepted invalid proof")
		}
		if err := s.Logout(context.Background(), "old-access", proof); !errors.Is(err, ErrForbidden) {
			t.Fatal("logout accepted invalid proof")
		}
	}
	s, r, _, now := serviceFixture(t)
	r.session.IdleExpiresAt = now.Add(time.Minute)
	if _, err := s.Authenticate(context.Background(), "old-access"); err != nil {
		t.Fatal(err)
	}
	if !r.session.IdleExpiresAt.Equal(now.Add(time.Minute)) {
		t.Fatal("passive authorization extended idle")
	}
	result, err := s.Activity(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"})
	if err != nil || !result.Session.IdleExpiresAt.Equal(now.Add(30*time.Minute)) {
		t.Fatal("activity did not advance idle")
	}
	r.securityError = ErrProviderUnavailable
	if err := s.Logout(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"}); err != nil || !r.session.Revoked {
		t.Fatal("local logout depends on provider availability")
	}
}

func TestRefreshRequiresLiveJWTAndDoesNotExtendIdle(t *testing.T) {
	for _, scenario := range []string{"expired", "early", "due"} {
		t.Run(scenario, func(t *testing.T) {
			s, r, p, now := serviceFixture(t)
			calls := 0
			original := p.refresh
			p.refresh = func(ctx context.Context, credential string) (Tokens, error) {
				calls++
				return original(ctx, credential)
			}
			if scenario == "expired" {
				p.claims.ExpiresAt = now
			}
			if scenario == "early" {
				p.claims.ExpiresAt = now.Add(3 * time.Minute)
				r.session.AccessExpiresAt = p.claims.ExpiresAt
			}
			r.session.IdleExpiresAt = now.Add(10 * time.Minute)
			result, err := s.Refresh(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"})
			if scenario == "expired" {
				if !errors.Is(err, ErrInvalidToken) || calls != 0 || result.AccessToken != "" {
					t.Fatal("expired JWT reached provider rotation")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "early" && (calls != 0 || result.AccessToken != "") {
				t.Fatal("early refresh returned cookie material or rotated provider token")
			}
			if scenario == "due" && calls != 1 {
				t.Fatal("due rotation skipped")
			}
			if !result.Session.IdleExpiresAt.Equal(now.Add(10 * time.Minute)) {
				t.Fatal("refresh extended idle without activity")
			}
		})
	}
}

func TestSecurityAgeAndAbsentResetBaseline(t *testing.T) {
	s, r, _, now := serviceFixture(t)
	r.snapshot.CheckedAt = now.Add(-5 * time.Minute)
	if _, err := s.Authenticate(context.Background(), "old-access"); err != nil {
		t.Fatalf("exact freshness bound denied: %v", err)
	}
	r.session.PasswordResetBaseline = "previous-reset"
	if _, err := s.Authenticate(context.Background(), "old-access"); !errors.Is(err, ErrUnauthenticated) || !r.session.Revoked {
		t.Fatal("absent reset epoch was treated as unknown")
	}
}

type delayedRepository struct {
	Repository
	read   func()
	touch  func()
	begin  func()
	finish func()
	create func()
}

func (r delayedRepository) CreateSession(ctx context.Context, input LoginSession) (Session, error) {
	session, err := r.Repository.CreateSession(ctx, input)
	if r.create != nil {
		r.create()
	}
	return session, err
}

func (r delayedRepository) SessionByToken(ctx context.Context, hash Digest) (Session, error) {
	session, err := r.Repository.SessionByToken(ctx, hash)
	if r.read != nil {
		r.read()
	}
	return session, err
}
func (r delayedRepository) TouchSession(ctx context.Context, id string, generation uint64, now time.Time) (Session, error) {
	session, err := r.Repository.TouchSession(ctx, id, generation, now)
	if r.touch != nil {
		r.touch()
	}
	return session, err
}
func (r delayedRepository) BeginRotation(ctx context.Context, id string, generation uint64, hash Digest, now time.Time) (Rotation, error) {
	claim, err := r.Repository.BeginRotation(ctx, id, generation, hash, now)
	if r.begin != nil {
		r.begin()
	}
	return claim, err
}
func (r delayedRepository) FinishRotation(ctx context.Context, claim Rotation, tokens SessionTokens) (Session, error) {
	session, err := r.Repository.FinishRotation(ctx, claim, tokens)
	if r.finish != nil {
		r.finish()
	}
	return session, err
}

func TestFinalAuthorizationRequiresFreshSnapshot(t *testing.T) {
	for _, boundary := range []string{"final-read", "activity-write", "rotation-claim", "rotation-finish", "login-create"} {
		t.Run(boundary, func(t *testing.T) {
			s, r, p, now := serviceFixture(t)
			r.snapshot.CheckedAt = now.Add(-5*time.Minute + time.Second)
			current := now
			s.now = func() time.Time { return current }
			delay := func() { current = now.Add(2 * time.Second) }
			wrapped := delayedRepository{Repository: r}
			switch boundary {
			case "final-read":
				reads := 0
				wrapped.read = func() {
					reads++
					if reads == 2 {
						delay()
					}
				}
			case "activity-write":
				wrapped.touch = delay
			case "rotation-claim":
				wrapped.begin = delay
			case "rotation-finish":
				wrapped.finish = delay
			case "login-create":
				wrapped.create = delay
			}
			s.repository = wrapped
			original := p.refresh
			exchanges := 0
			p.refresh = func(ctx context.Context, credential string) (Tokens, error) {
				exchanges++
				return original(ctx, credential)
			}
			var err error
			switch boundary {
			case "final-read":
				_, err = s.Authenticate(context.Background(), "old-access")
			case "activity-write":
				_, err = s.Activity(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"})
			case "login-create":
				start, startErr := s.Begin(context.Background(), "/account")
				if startErr != nil {
					t.Fatal(startErr)
				}
				address, _ := url.Parse(start.URL)
				var result LoginResult
				result, err = s.Complete(context.Background(), address.Query().Get("state"), start.BrowserToken, "code", "")
				if result.AccessToken != "" {
					t.Fatal("aged snapshot released login credential")
				}
			default:
				var result LoginResult
				result, err = s.Refresh(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"})
				if result.AccessToken != "" {
					t.Fatal("aged snapshot released credential")
				}
			}
			if !errors.Is(err, ErrSecurityUnavailable) {
				t.Fatalf("aged provider snapshot authorized at %s: %v", boundary, err)
			}
			if boundary == "rotation-claim" && exchanges != 0 {
				t.Fatal("aged snapshot reached provider exchange")
			}
		})
	}
}

func TestRefreshErrorRecoveryDependsOnDurableClaim(t *testing.T) {
	for _, stage := range []string{"pre-claim", "exchange", "finish", "stale-loser"} {
		t.Run(stage, func(t *testing.T) {
			s, r, p, _ := serviceFixture(t)
			switch stage {
			case "pre-claim":
				r.securityError = ErrProviderUnavailable
			case "exchange":
				p.refresh = func(context.Context, string) (Tokens, error) { return Tokens{}, ErrProviderUnavailable }
			case "finish":
				r.finishError = ErrRecoveryUnavailable
			case "stale-loser":
				r.finishError = ErrSessionStale
			}
			result, err := s.Refresh(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"})
			if err == nil || result.AccessToken != "" {
				t.Fatal("failed refresh released credential")
			}
			wantReauthentication := stage == "exchange" || stage == "finish"
			if errors.Is(err, ErrReauthenticationRequired) != wantReauthentication {
				t.Fatalf("wrong recovery at %s: %v", stage, err)
			}
			if stage == "stale-loser" && !errors.Is(err, ErrSessionStale) {
				t.Fatal("stale loser priority lost")
			}
		})
	}
}

func TestDelayedRotationClaimCannotDispatchAfterExpiry(t *testing.T) {
	for _, deadline := range []string{"access", "idle", "absolute", "still-live"} {
		t.Run(deadline, func(t *testing.T) {
			s, r, p, now := serviceFixture(t)
			current := now
			s.now = func() time.Time { return current }
			expires := now.Add(time.Second)
			switch deadline {
			case "access":
				p.claims.ExpiresAt = expires
				r.session.AccessExpiresAt = expires
			case "idle":
				r.session.IdleExpiresAt = expires
			case "absolute":
				r.session.AbsoluteExpiresAt = expires
			}
			s.repository = delayedRepository{Repository: r, begin: func() { current = expires }}
			exchanges := 0
			original := p.refresh
			p.refresh = func(ctx context.Context, credential string) (Tokens, error) {
				exchanges++
				return original(ctx, credential)
			}
			result, err := s.Refresh(context.Background(), "old-access", Proof{Origin: "https://app.example", CSRF: "csrf"})
			if deadline == "still-live" {
				if err != nil || exchanges != 1 || result.AccessToken != "new-access" {
					t.Fatalf("live claimed session rejected: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrReauthenticationRequired) || result.AccessToken != "" || exchanges != 0 {
				t.Fatalf("expired %s claim dispatched=%d, err=%v", deadline, exchanges, err)
			}
			if !r.session.Revoked {
				t.Fatal("expired claim remained reusable")
			}
		})
	}
}
