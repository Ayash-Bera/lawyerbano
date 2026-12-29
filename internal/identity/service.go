package identity

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"
)

type Service struct {
	config     Config
	provider   Provider
	repository Repository
	cipher     TokenCipher
	now        func() time.Time
}

func NewService(config Config, provider Provider, repository Repository, cipher TokenCipher) (*Service, error) {
	issuer, err := url.Parse(config.Issuer)
	origin, originErr := url.Parse(config.AllowedOrigin)
	if err != nil || issuer.Scheme != "https" || issuer.Host == "" || issuer.User != nil ||
		issuer.Path != "/" || issuer.RawQuery != "" || issuer.Fragment != "" || originErr != nil ||
		origin.Host == "" || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" ||
		(origin.Scheme != "https" && !(origin.Scheme == "http" &&
			(origin.Hostname() == "localhost" || origin.Hostname() == "127.0.0.1" || origin.Hostname() == "::1"))) ||
		provider == nil || repository == nil || cipher == nil {
		return nil, ErrConfiguration
	}
	return &Service{config: config, provider: provider, repository: repository, cipher: cipher, now: time.Now}, nil
}

func (s *Service) Begin(ctx context.Context, returnPath string) (LoginStart, error) {
	return s.begin(ctx, returnPath, nil)
}

func (s *Service) begin(ctx context.Context, returnPath string, binding *ReauthenticationBinding) (LoginStart, error) {
	if binding != nil {
		id, err := uuid.Parse(binding.SessionID)
		if err != nil || id == uuid.Nil || id.String() != binding.SessionID || binding.Generation == 0 || binding.Key.Issuer != s.config.Issuer || binding.Key.Subject == "" || len(binding.Key.Subject) > 255 {
			return LoginStart{}, ErrTransaction
		}
		original := *binding
		binding = &original
	}
	if returnPath == "" {
		returnPath = "/account"
	}
	if !allowedReturnPath(returnPath) {
		return LoginStart{}, ErrTransaction
	}
	authorization := Authorization{State: oauth2.GenerateVerifier(), Nonce: oauth2.GenerateVerifier(), Verifier: oauth2.GenerateVerifier()}
	browser := oauth2.GenerateVerifier()
	address, err := s.provider.AuthorizationURL(authorization)
	if err != nil {
		return LoginStart{}, fmt.Errorf("create authorization URL: %w", err)
	}
	expires := s.now().Add(TransactionTTL)
	tx := Transaction{StateHash: sha256.Sum256([]byte(authorization.State)), BrowserHash: sha256.Sum256([]byte(browser)), Nonce: authorization.Nonce, Verifier: authorization.Verifier, ReturnPath: returnPath, ExpiresAt: expires, Reauthentication: binding}
	if err = s.repository.PutTransaction(ctx, tx); err != nil {
		return LoginStart{}, fmt.Errorf("persist login transaction: %w", err)
	}
	return LoginStart{URL: address, BrowserToken: browser, ExpiresAt: expires}, nil
}

func (s *Service) Complete(ctx context.Context, state, browserToken, code, providerError string) (LoginResult, error) {
	result, _, err := s.complete(ctx, state, browserToken, code, providerError, false)
	return result, err
}

func (s *Service) complete(ctx context.Context, state, browserToken, code, providerError string, specialized bool) (LoginResult, *LoginIssuance, error) {
	now := s.now()
	stateHash, browserHash := sha256.Sum256([]byte(state)), sha256.Sum256([]byte(browserToken))
	tx, err := s.repository.TakeTransaction(ctx, stateHash, browserHash, now)
	if err != nil {
		return LoginResult{}, nil, fmt.Errorf("consume login transaction: %w", err)
	}
	if state == "" || browserToken == "" || code == "" || providerError != "" || tx.StateHash != stateHash || tx.BrowserHash != browserHash || !now.Before(tx.ExpiresAt) || !allowedReturnPath(tx.ReturnPath) {
		return LoginResult{}, nil, ErrTransaction
	}
	if specialized {
		deadline := tx.ExpiresAt
		if current, ok := ctx.Deadline(); ok && current.Before(deadline) {
			deadline = current
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
		if err := ctx.Err(); err != nil {
			return LoginResult{}, nil, err
		}
	}
	tokens, err := s.provider.Exchange(ctx, code, tx.Verifier, tx.Nonce)
	if err != nil {
		return LoginResult{}, nil, fmt.Errorf("complete managed login: %w", err)
	}
	if err = s.checkClaims(tokens.Claims); err != nil {
		return LoginResult{}, nil, err
	}
	if tokens.AccessToken == "" || tokens.RefreshToken == "" || tokens.Profile.Key != tokens.Claims.Key {
		return LoginResult{}, nil, ErrInvalidToken
	}
	if tx.Reauthentication != nil && tokens.Claims.Key != tx.Reauthentication.Key {
		return LoginResult{}, nil, ErrTransaction
	}
	tokens.Profile.Email = strings.ToLower(strings.TrimSpace(tokens.Profile.Email))
	email, emailErr := mail.ParseAddress(tokens.Profile.Email)
	if emailErr != nil || email.Address != tokens.Profile.Email {
		return LoginResult{}, nil, ErrInvalidToken
	}
	var attempt PushLoginAttempt
	var host PushLoginHost
	var verified VerifiedLogin
	if specialized {
		if err := ctx.Err(); err != nil {
			return LoginResult{}, nil, err
		}
		if repository, ok := s.repository.(PushLoginRepository); ok {
			deadline, _ := ctx.Deadline()
			verified = VerifiedLogin{owner: s, data: VerifiedLoginData{
				Key: tokens.Claims.Key, Profile: tokens.Profile, Claims: tokens.Claims,
				StateHash: tx.StateHash, BrowserHash: tx.BrowserHash,
				TransactionExpiresAt: tx.ExpiresAt, Deadline: deadline,
				Reauthentication: copyReauthentication(tx.Reauthentication),
			}}
			attempt, err = repository.PreparePushLogin(ctx, verified)
			if err != nil {
				return LoginResult{}, nil, fmt.Errorf("prepare pending login: %w", err)
			}
			if attempt != nil {
				host = attempt.Host()
				if !validPushLoginHost(host, tokens.Claims.Key) {
					return LoginResult{}, nil, ErrRecoveryUnavailable
				}
			}
		}
		if err := ctx.Err(); err != nil {
			return LoginResult{}, nil, err
		}
		if deadline, ok := ctx.Deadline(); !ok || !time.Now().Before(deadline) {
			return LoginResult{}, nil, context.DeadlineExceeded
		}
		if !s.now().Before(tx.ExpiresAt) {
			return LoginResult{}, nil, ErrTransaction
		}
		if err := s.checkClaims(tokens.Claims); err != nil {
			return LoginResult{}, nil, err
		}
	}
	var security SecuritySnapshot
	if attempt == nil {
		security, err = s.security(ctx, tokens.Claims.Key)
	} else {
		security, err = attempt.EnsureSecurity(ctx, s.now(), SecurityFreshness, func(ctx context.Context) (SecurityState, error) {
			return s.provider.Security(ctx, tokens.Claims.Key)
		})
	}
	if err != nil {
		return LoginResult{}, nil, err
	}
	if !security.Exists || security.Blocked {
		return LoginResult{}, nil, ErrUnauthenticated
	}
	securityOperationID := ""
	if attempt != nil {
		securityOperationID = attempt.SecurityOperationID()
		if attempt.Host() != host || (securityOperationID != "" && !loginOperationID(securityOperationID)) {
			return LoginResult{}, nil, ErrRecoveryUnavailable
		}
		if err := s.checkClaims(tokens.Claims); err != nil {
			return LoginResult{}, nil, err
		}
		if err := s.checkSecurityAge(security); err != nil {
			return LoginResult{}, nil, err
		}
	}
	if specialized {
		if err := ctx.Err(); err != nil {
			return LoginResult{}, nil, err
		}
	}
	now = s.now()
	session := Session{ID: uuid.NewString(), Key: tokens.Claims.Key, Generation: 1, AccessHash: sha256.Sum256([]byte(tokens.AccessToken)), CSRFToken: oauth2.GenerateVerifier(), AccessExpiresAt: tokens.Claims.ExpiresAt, AbsoluteExpiresAt: now.Add(AbsoluteLifetime), IdleExpiresAt: now.Add(IdleLifetime), PasswordResetBaseline: security.PasswordReset}
	session.RefreshCiphertext, err = s.cipher.Seal(tokens.RefreshToken, credentialBinding(session))
	if err != nil {
		return LoginResult{}, nil, fmt.Errorf("protect login credential: %w", err)
	}
	input := LoginSession{Profile: tokens.Profile, Session: session, SecurityRevision: security.Revision, AccessIssuedAt: tokens.Claims.IssuedAt, Reauthentication: copyReauthentication(tx.Reauthentication)}
	var saved Session
	if attempt == nil {
		saved, err = s.repository.CreateSession(ctx, input)
	} else {
		saved, err = attempt.CreateSession(ctx, input)
	}
	if err != nil {
		return LoginResult{}, nil, fmt.Errorf("activate login session: %w", err)
	}
	if saved.ID != session.ID || saved.Generation != session.Generation {
		return LoginResult{}, nil, ErrSessionStale
	}
	if err = s.checkSession(saved, tokens.Claims, session.AccessHash); err != nil {
		return LoginResult{}, nil, err
	}
	if err = s.checkSecurityAge(security); err != nil {
		return LoginResult{}, nil, err
	}
	result := LoginResult{AccessToken: tokens.AccessToken, Session: saved, ReturnPath: tx.ReturnPath}
	if specialized {
		if err := ctx.Err(); err != nil {
			return LoginResult{}, nil, err
		}
	}
	if attempt == nil {
		return result, nil, nil
	}
	if saved.Account.ID != host.AccountID || saved.Key != host.Key || attempt.Host() != host ||
		attempt.SecurityOperationID() != securityOperationID {
		return LoginResult{}, nil, ErrSessionStale
	}
	issuance := &LoginIssuance{owner: s, attempt: attempt, data: LoginIssuanceData{
		Verified: verified.data, Host: host, Session: loginSessionBinding(saved), Security: security,
		SecurityOperationID: securityOperationID, SessionOperationID: session.ID, ReturnPath: tx.ReturnPath,
	}}
	if _, err := issuance.Data(); err != nil {
		return LoginResult{}, nil, err
	}
	return result, issuance, nil
}

func (s *Service) Authenticate(ctx context.Context, rawJWT string) (Authentication, error) {
	auth, _, err := s.authenticate(ctx, rawJWT)
	return auth, err
}

func (s *Service) authenticate(ctx context.Context, rawJWT string) (Authentication, SecuritySnapshot, error) {
	auth, err := s.local(ctx, rawJWT)
	if err != nil {
		return Authentication{}, SecuritySnapshot{}, err
	}
	security, err := s.security(ctx, auth.Session.Key)
	if err != nil {
		return Authentication{}, SecuritySnapshot{}, err
	}
	if !security.Exists || security.Blocked || security.PasswordReset != auth.Session.PasswordResetBaseline {
		if err = s.repository.RevokeSession(ctx, auth.Session.ID, auth.Session.Generation); err != nil {
			return Authentication{}, SecuritySnapshot{}, fmt.Errorf("revoke changed provider identity: %w", err)
		}
		return Authentication{}, SecuritySnapshot{}, ErrUnauthenticated
	}
	// A provider lookup can outlive a concurrent local block or rotation.
	session, err := s.repository.SessionByToken(ctx, sha256.Sum256([]byte(rawJWT)))
	if err != nil {
		return Authentication{}, SecuritySnapshot{}, fmt.Errorf("recheck current session: %w", err)
	}
	if session.ID != auth.Session.ID || session.Generation != auth.Session.Generation || session.PasswordResetBaseline != security.PasswordReset {
		return Authentication{}, SecuritySnapshot{}, ErrSessionStale
	}
	if err = s.checkSession(session, auth.Claims, sha256.Sum256([]byte(rawJWT))); err != nil {
		return Authentication{}, SecuritySnapshot{}, err
	}
	if err = s.checkSecurityAge(security); err != nil {
		return Authentication{}, SecuritySnapshot{}, err
	}
	return Authentication{Session: session, Claims: auth.Claims}, security, nil
}

func (s *Service) Refresh(ctx context.Context, rawJWT string, proof Proof) (result LoginResult, err error) {
	auth, security, err := s.authenticate(ctx, rawJWT)
	if err != nil {
		return LoginResult{}, err
	}
	if err = s.proof(auth.Session, proof); err != nil {
		return LoginResult{}, err
	}
	if auth.Claims.ExpiresAt.Sub(s.now()) > RefreshWindow {
		// A delayed no-op response must not overwrite a newer winning cookie.
		return LoginResult{Session: auth.Session}, nil
	}
	claim, err := s.repository.BeginRotation(ctx, auth.Session.ID, auth.Session.Generation, auth.Session.AccessHash, s.now())
	if err != nil {
		return LoginResult{}, fmt.Errorf("claim session rotation: %w", err)
	}
	defer func() {
		if err == nil {
			return
		}
		// Request cancellation must not leave an ambiguous credential reusable.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if abortErr := s.repository.AbortRotation(cleanup, claim); abortErr != nil {
			err = errors.Join(err, fmt.Errorf("invalidate ambiguous rotation: %w", abortErr))
		}
		if !errors.Is(err, ErrSessionStale) {
			err = errors.Join(ErrReauthenticationRequired, err)
		}
	}()
	if claim.ID == "" || claim.Session.ID != auth.Session.ID || claim.Session.Generation != auth.Session.Generation || claim.Session.AccessHash != auth.Session.AccessHash {
		return LoginResult{}, ErrSessionStale
	}
	if err = s.checkSecurityAge(security); err != nil {
		return LoginResult{}, err
	}
	credential, err := s.cipher.Open(claim.Session.RefreshCiphertext, credentialBinding(claim.Session))
	if err != nil {
		return LoginResult{}, fmt.Errorf("open rotation credential: %w", err)
	}
	if err = s.checkClaims(auth.Claims); err != nil {
		return LoginResult{}, err
	}
	now := s.now()
	if !now.Before(claim.Session.AccessExpiresAt) || !now.Before(claim.Session.IdleExpiresAt) || !now.Before(claim.Session.AbsoluteExpiresAt) {
		return LoginResult{}, ErrUnauthenticated
	}
	tokens, err := s.provider.Refresh(ctx, credential)
	if err != nil {
		return LoginResult{}, fmt.Errorf("exchange rotation credential: %w", err)
	}
	if err = s.checkClaims(tokens.Claims); err != nil {
		return LoginResult{}, err
	}
	hash := sha256.Sum256([]byte(tokens.AccessToken))
	if tokens.AccessToken == "" || hash == auth.Session.AccessHash || tokens.RefreshToken == "" || tokens.RefreshToken == credential || tokens.Claims.Key != auth.Claims.Key {
		return LoginResult{}, ErrInvalidToken
	}
	next := claim.Session
	next.Generation++
	ciphertext, err := s.cipher.Seal(tokens.RefreshToken, credentialBinding(next))
	if err != nil {
		return LoginResult{}, fmt.Errorf("protect rotated credential: %w", err)
	}
	saved, err := s.repository.FinishRotation(ctx, claim, SessionTokens{AccessHash: hash, AccessIssuedAt: tokens.Claims.IssuedAt, AccessExpiresAt: tokens.Claims.ExpiresAt, RefreshCiphertext: ciphertext, CSRFToken: oauth2.GenerateVerifier(), Now: s.now()})
	if err != nil {
		return LoginResult{}, fmt.Errorf("commit session rotation: %w", err)
	}
	if saved.ID != auth.Session.ID || saved.Generation != next.Generation {
		return LoginResult{}, ErrSessionStale
	}
	if err = s.checkSession(saved, tokens.Claims, hash); err != nil {
		return LoginResult{}, err
	}
	if err = s.checkSecurityAge(security); err != nil {
		return LoginResult{}, err
	}
	return LoginResult{AccessToken: tokens.AccessToken, Session: saved}, nil
}

// Activity requires a foreground or verified media signal at the HTTP boundary.
func (s *Service) Activity(ctx context.Context, rawJWT string, proof Proof) (Authentication, error) {
	auth, security, err := s.authenticate(ctx, rawJWT)
	if err != nil {
		return Authentication{}, err
	}
	if err = s.proof(auth.Session, proof); err != nil {
		return Authentication{}, err
	}
	session, err := s.repository.TouchSession(ctx, auth.Session.ID, auth.Session.Generation, s.now())
	if err != nil {
		return Authentication{}, fmt.Errorf("record session activity: %w", err)
	}
	if err = s.checkSession(session, auth.Claims, sha256.Sum256([]byte(rawJWT))); err != nil {
		return Authentication{}, err
	}
	if err = s.checkSecurityAge(security); err != nil {
		return Authentication{}, err
	}
	return Authentication{Session: session, Claims: auth.Claims}, nil
}

func (s *Service) Logout(ctx context.Context, rawJWT string, proof Proof) error {
	auth, err := s.local(ctx, rawJWT)
	if err != nil {
		return err
	}
	if err = s.proof(auth.Session, proof); err != nil {
		return err
	}
	if err = s.repository.RevokeSession(ctx, auth.Session.ID, auth.Session.Generation); err != nil {
		return fmt.Errorf("revoke local session: %w", err)
	}
	return nil
}

func (s *Service) local(ctx context.Context, raw string) (Authentication, error) {
	claims, err := s.provider.ValidateAccess(ctx, raw)
	if err != nil {
		return Authentication{}, fmt.Errorf("validate access credential: %w", err)
	}
	if err = s.checkClaims(claims); err != nil {
		return Authentication{}, err
	}
	hash := sha256.Sum256([]byte(raw))
	session, err := s.repository.SessionByToken(ctx, hash)
	if err != nil {
		return Authentication{}, fmt.Errorf("load access binding: %w", err)
	}
	if err = s.checkSession(session, claims, hash); err != nil {
		return Authentication{}, err
	}
	return Authentication{Session: session, Claims: claims}, nil
}

func (s *Service) checkClaims(claims AccessClaims) error {
	now := s.now()
	if claims.Key.Issuer != s.config.Issuer || claims.Key.Subject == "" || claims.IssuedAt.IsZero() || claims.IssuedAt.After(now) || !now.Before(claims.ExpiresAt) {
		return ErrInvalidToken
	}
	return nil
}

func (s *Service) checkSession(session Session, claims AccessClaims, hash Digest) error {
	if err := s.checkClaims(claims); err != nil {
		return err
	}
	if session.Rotating || session.AccessHash != hash {
		return ErrSessionStale
	}
	now := s.now()
	if session.ID == "" || session.Generation == 0 || session.Account.ID == "" || session.Key != claims.Key || session.Revoked || session.Account.Disabled || !now.Before(session.AbsoluteExpiresAt) || !now.Before(session.IdleExpiresAt) || !session.AccessExpiresAt.Equal(claims.ExpiresAt) {
		return ErrUnauthenticated
	}
	return nil
}

func (s *Service) security(ctx context.Context, key Key) (SecuritySnapshot, error) {
	snapshot, err := s.repository.EnsureSecurity(ctx, key, s.now(), SecurityFreshness, func(ctx context.Context) (SecurityState, error) { return s.provider.Security(ctx, key) })
	if err != nil {
		return SecuritySnapshot{}, fmt.Errorf("refresh provider security: %w", errors.Join(ErrSecurityUnavailable, err))
	}
	if err = s.checkSecurityAge(snapshot); err != nil {
		return SecuritySnapshot{}, err
	}
	return snapshot, nil
}

func (s *Service) checkSecurityAge(snapshot SecuritySnapshot) error {
	age := s.now().Sub(snapshot.CheckedAt)
	if snapshot.Revision == 0 || snapshot.CheckedAt.IsZero() || age < 0 || age > SecurityFreshness {
		return ErrSecurityUnavailable
	}
	return nil
}

func (s *Service) proof(session Session, proof Proof) error {
	if proof.Origin != s.config.AllowedOrigin || proof.CSRF == "" || session.CSRFToken == "" || subtle.ConstantTimeCompare([]byte(proof.CSRF), []byte(session.CSRFToken)) != 1 {
		return ErrForbidden
	}
	return nil
}

func credentialBinding(session Session) string {
	return session.ID + ":" + strconv.FormatUint(session.Generation, 10)
}

func allowedReturnPath(value string) bool {
	if purchaseReturnPath(value) {
		return true
	}
	if strings.HasPrefix(value, "/account/complete-profile?") {
		query, err := url.ParseQuery(strings.TrimPrefix(value, "/account/complete-profile?"))
		return err == nil && len(query) == 1 && len(query["return_to"]) == 1 && purchaseReturnPath(query.Get("return_to"))
	}
	if strings.ContainsAny(value, "%?#\\") || path.Clean(value) != value {
		return false
	}
	for _, c := range value {
		if c < 32 || c == 127 {
			return false
		}
	}
	if value == "/account" || value == "/account/complete-profile" || value == "/account/security" || value == "/notifications" || value == "/notifications/preferences" {
		return true
	}
	for _, prefix := range []string{"/learn", "/teach", "/staff"} {
		if value == prefix || strings.HasPrefix(value, prefix+"/") {
			return true
		}
	}
	return false
}

func purchaseReturnPath(value string) bool {
	if assessmentReturnPath(value) {
		return true
	}
	var id string
	switch {
	case strings.HasPrefix(value, "/checkout?batch="):
		id = strings.TrimPrefix(value, "/checkout?batch=")
	case strings.HasPrefix(value, "/orders/"):
		id = strings.TrimPrefix(value, "/orders/")
		if strings.HasSuffix(id, "/refunds") {
			id = strings.TrimSuffix(id, "/refunds")
		} else if strings.HasSuffix(id, "/documents") {
			id = strings.TrimSuffix(id, "/documents")
		}
	default:
		return false
	}
	parsed, err := uuid.Parse(id)
	return err == nil && parsed != uuid.Nil && parsed.String() == id
}
