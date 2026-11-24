package identity

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/google/uuid"
)

type VerifiedLoginData struct {
	Key                  Key
	Profile              Profile
	Claims               AccessClaims
	StateHash            Digest
	BrowserHash          Digest
	TransactionExpiresAt time.Time
	Deadline             time.Time
	Reauthentication     *ReauthenticationBinding
}

type VerifiedLogin struct {
	owner *Service
	data  VerifiedLoginData
}

func (v VerifiedLogin) Data() (VerifiedLoginData, error) {
	if v.owner == nil || v.data.Key != v.data.Profile.Key || v.data.Key != v.data.Claims.Key ||
		v.data.StateHash == (Digest{}) || v.data.BrowserHash == (Digest{}) || v.data.Deadline.IsZero() ||
		v.data.TransactionExpiresAt.IsZero() || v.data.Deadline.After(v.data.TransactionExpiresAt) {
		return VerifiedLoginData{}, ErrTransaction
	}
	data := v.data
	data.Reauthentication = copyReauthentication(data.Reauthentication)
	return data, nil
}

type PushLoginHost struct {
	ID         string
	IntentHash Digest
	AccountID  string
	Key        Key
}

type PushLoginAttempt interface {
	Host() PushLoginHost
	EnsureSecurity(context.Context, time.Time, time.Duration, func(context.Context) (SecurityState, error)) (SecuritySnapshot, error)
	CreateSession(context.Context, LoginSession) (Session, error)
	SecurityOperationID() string
	CheckIssuance(context.Context, LoginIssuance) error
}

type PushLoginRepository interface {
	CheckPushLoginInitiation(context.Context) error
	PreparePushLogin(context.Context, VerifiedLogin) (PushLoginAttempt, error)
}

type LoginSessionBinding struct {
	ID                    string
	AccountID             string
	Key                   Key
	Generation            uint64
	AccessHash            Digest
	RefreshHash           Digest
	CSRFHash              Digest
	AccessExpiresAt       time.Time
	AbsoluteExpiresAt     time.Time
	IdleExpiresAt         time.Time
	PasswordResetBaseline string
}

type LoginIssuanceData struct {
	Verified            VerifiedLoginData
	Host                PushLoginHost
	Session             LoginSessionBinding
	Security            SecuritySnapshot
	SecurityOperationID string
	SessionOperationID  string
	ReturnPath          string
}

type LoginIssuance struct {
	owner   *Service
	attempt PushLoginAttempt
	data    LoginIssuanceData
}

func (v LoginIssuance) Data() (LoginIssuanceData, error) {
	if v.owner == nil || v.attempt == nil || !validPushLoginHost(v.data.Host, v.data.Verified.Key) ||
		v.data.Session.ID != v.data.SessionOperationID || !loginOperationID(v.data.SessionOperationID) ||
		v.data.Session.AccountID != v.data.Host.AccountID || v.data.Session.Key != v.data.Host.Key ||
		v.data.Session.Generation != 1 || v.data.Security.Revision == 0 ||
		(v.data.SecurityOperationID != "" && !loginOperationID(v.data.SecurityOperationID)) {
		return LoginIssuanceData{}, ErrRecoveryUnavailable
	}
	data := v.data
	data.Verified.Reauthentication = copyReauthentication(data.Verified.Reauthentication)
	return data, nil
}

func (s *Service) BeginLogin(ctx context.Context, returnPath string) (LoginStart, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if repository, ok := s.repository.(PushLoginRepository); ok {
			return repository.CheckPushLoginInitiation(ctx)
		}
		if repository, ok := s.repository.(interface{ CheckHistory(context.Context) error }); ok {
			return repository.CheckHistory(ctx)
		}
		return ErrRecoveryUnavailable
	}
	if err := check(); err != nil {
		return LoginStart{}, err
	}
	start, err := s.begin(ctx, returnPath, nil)
	if err != nil {
		return LoginStart{}, err
	}
	if err := check(); err != nil {
		return LoginStart{}, err
	}
	return start, ctx.Err()
}

func (s *Service) CompleteLogin(ctx context.Context, state, browserToken, code, providerError string) (LoginResult, *LoginIssuance, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return s.complete(ctx, state, browserToken, code, providerError, true)
}

func (s *Service) CheckLoginIssuance(ctx context.Context, result LoginResult, issuance *LoginIssuance) error {
	if issuance == nil || issuance.owner != s {
		return ErrRecoveryUnavailable
	}
	data, err := issuance.Data()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithDeadline(ctx, data.Verified.Deadline)
	defer cancel()
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !s.now().Before(data.Verified.TransactionExpiresAt) || !time.Now().Before(data.Verified.Deadline) ||
			result.ReturnPath != data.ReturnPath || sha256.Sum256([]byte(result.AccessToken)) != data.Session.AccessHash ||
			loginSessionBinding(result.Session) != data.Session || issuance.attempt.Host() != data.Host ||
			issuance.attempt.SecurityOperationID() != data.SecurityOperationID {
			return ErrSessionStale
		}
		if err := s.checkClaims(data.Verified.Claims); err != nil {
			return err
		}
		if err := s.checkSession(result.Session, data.Verified.Claims, data.Session.AccessHash); err != nil {
			return err
		}
		return s.checkSecurityAge(data.Security)
	}
	if err := check(); err != nil {
		return err
	}
	if err := issuance.attempt.CheckIssuance(ctx, *issuance); err != nil {
		return fmt.Errorf("verify login issuance: %w", err)
	}
	return check()
}

func loginSessionBinding(s Session) LoginSessionBinding {
	return LoginSessionBinding{
		ID: s.ID, AccountID: s.Account.ID, Key: s.Key, Generation: s.Generation,
		AccessHash: s.AccessHash, RefreshHash: sha256.Sum256(s.RefreshCiphertext), CSRFHash: sha256.Sum256([]byte(s.CSRFToken)),
		AccessExpiresAt: s.AccessExpiresAt, AbsoluteExpiresAt: s.AbsoluteExpiresAt, IdleExpiresAt: s.IdleExpiresAt,
		PasswordResetBaseline: s.PasswordResetBaseline,
	}
}

func validPushLoginHost(host PushLoginHost, key Key) bool {
	return loginOperationID(host.ID) && loginOperationID(host.AccountID) && host.Key == key && host.IntentHash != (Digest{})
}

func loginOperationID(id string) bool {
	v, err := uuid.Parse(id)
	return err == nil && v != uuid.Nil && v.String() == id
}

func copyReauthentication(binding *ReauthenticationBinding) *ReauthenticationBinding {
	if binding == nil {
		return nil
	}
	copy := *binding
	return &copy
}
