package identity

import (
	"context"
	"errors"
	"time"
)

var (
	ErrInvalidToken             = errors.New("invalid identity token")
	ErrTransaction              = errors.New("invalid or consumed login transaction")
	ErrSessionStale             = errors.New("session_stale")
	ErrUnauthenticated          = errors.New("sign-in required")
	ErrForbidden                = errors.New("request forbidden")
	ErrEmailConflict            = errors.New("identity email conflict")
	ErrPasswordAccountExists    = ErrEmailConflict
	ErrProviderUnavailable      = errors.New("identity provider unavailable")
	ErrSecurityUnavailable      = errors.New("provider security snapshot unavailable")
	ErrRecoveryUnavailable      = errors.New("identity recovery barrier unavailable")
	ErrReauthenticationRequired = errors.New("reauthentication_required")
	ErrConfiguration            = errors.New("invalid identity configuration")
)

const (
	TransactionTTL    = 10 * time.Minute
	AbsoluteLifetime  = 8 * time.Hour
	IdleLifetime      = 30 * time.Minute
	SecurityFreshness = 5 * time.Minute
	RefreshWindow     = 2 * time.Minute
)

type Digest [32]byte

type Key struct {
	Issuer  string
	Subject string
}

type Profile struct {
	Key           Key
	Email         string
	EmailVerified bool
	Name          string
}

type AccessClaims struct {
	Key       Key
	IssuedAt  time.Time
	ExpiresAt time.Time
}

type Tokens struct {
	AccessToken  string
	RefreshToken string
	Claims       AccessClaims
	Profile      Profile
}

type Authorization struct {
	State    string
	Nonce    string
	Verifier string
}

type Provider interface {
	AuthorizationURL(Authorization) (string, error)
	Exchange(context.Context, string, string, string) (Tokens, error)
	ValidateAccess(context.Context, string) (AccessClaims, error)
	Refresh(context.Context, string) (Tokens, error)
	Security(context.Context, Key) (SecurityState, error)
}

type SecurityState struct {
	Exists  bool
	Blocked bool
	// Empty is the absent database-password epoch, not an unknown value.
	PasswordReset string
}

type SecuritySnapshot struct {
	SecurityState
	CheckedAt time.Time
	Revision  uint64
}

type Transaction struct {
	StateHash        Digest
	BrowserHash      Digest
	Nonce            string
	Verifier         string
	ReturnPath       string
	ExpiresAt        time.Time
	Reauthentication *ReauthenticationBinding
}

type ReauthenticationBinding struct {
	SessionID  string
	Generation uint64
	Key        Key
}

type Account struct {
	ID              string
	Disabled        bool
	EmailVerified   bool
	ProfileComplete bool
}

type Session struct {
	ID                    string
	Account               Account
	Key                   Key
	Generation            uint64
	AccessHash            Digest
	RefreshCiphertext     []byte
	CSRFToken             string
	AccessExpiresAt       time.Time
	AbsoluteExpiresAt     time.Time
	IdleExpiresAt         time.Time
	PasswordResetBaseline string
	Revoked               bool
	Rotating              bool
}

type LoginSession struct {
	Profile          Profile
	Session          Session
	SecurityRevision uint64
	AccessIssuedAt   time.Time
	Reauthentication *ReauthenticationBinding
}

type Rotation struct {
	ID      string
	Session Session
}

type SessionTokens struct {
	AccessHash        Digest
	AccessIssuedAt    time.Time
	AccessExpiresAt   time.Time
	RefreshCiphertext []byte
	CSRFToken         string
	Now               time.Time
}

type Repository interface {
	PutTransaction(context.Context, Transaction) error
	// Consume even on a binding/expiry failure; never return the same transaction twice.
	TakeTransaction(context.Context, Digest, Digest, time.Time) (Transaction, error)
	// Resolve issuer+subject atomically, reject another identity's normalized email,
	// and fence SecurityRevision/local blocks before persisting any session.
	CreateSession(context.Context, LoginSession) (Session, error)
	// Return current account state on every read; retired bindings are ErrSessionStale.
	SessionByToken(context.Context, Digest) (Session, error)
	TouchSession(context.Context, string, uint64, time.Time) (Session, error)
	RevokeSession(context.Context, string, uint64) error
	// Persist a unique rotation intent before returning; reject stale/currently
	// rotating bindings and recheck account status and both deadlines atomically.
	BeginRotation(context.Context, string, uint64, Digest, time.Time) (Rotation, error)
	// CAS the durable claim and current security/local state; persist credentials
	// and retire the old binding before success. A lost response never permits reuse.
	FinishRotation(context.Context, Rotation, SessionTokens) (Session, error)
	AbortRotation(context.Context, Rotation) error
	// Serialize across replicas. Fresh snapshots may be reused; otherwise persist
	// a lease, fetch outside SQL locks, then CAS the revision. A newer block/reset wins.
	// Failure never extends CheckedAt; ambiguous/crashed leases must fail closed.
	EnsureSecurity(context.Context, Key, time.Time, time.Duration, func(context.Context) (SecurityState, error)) (SecuritySnapshot, error)
}

type TokenCipher interface {
	Seal(string, string) ([]byte, error)
	Open([]byte, string) (string, error)
}

type Config struct {
	Issuer        string
	AllowedOrigin string
}

type Proof struct {
	Origin string
	CSRF   string
}

type LoginStart struct {
	URL          string
	BrowserToken string
	ExpiresAt    time.Time
}

type LoginResult struct {
	AccessToken string
	Session     Session
	ReturnPath  string
}

type Authentication struct {
	Session Session
	Claims  AccessClaims
}
