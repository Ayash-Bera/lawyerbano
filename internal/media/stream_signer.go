package media

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/pem"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type StreamSigningConfig struct {
	AccountID, Environment, CustomerOrigin, KeyID string
	PrivateKeyPEM                                 []byte `json:"-"`
}

func (StreamSigningConfig) String() string         { return "private stream signing configuration" }
func (v StreamSigningConfig) GoString() string     { return v.String() }
func (v StreamSigningConfig) LogValue() slog.Value { return slog.StringValue(v.String()) }

type StreamPlaybackSigner struct {
	key   *rsa.PrivateKey
	keyID string
	now   func() time.Time
}

func (*StreamPlaybackSigner) String() string         { return "private stream playback signer" }
func (s *StreamPlaybackSigner) GoString() string     { return s.String() }
func (s *StreamPlaybackSigner) LogValue() slog.Value { return slog.StringValue(s.String()) }

var _ PlaybackSigner = (*StreamPlaybackSigner)(nil)

func NewStreamPlaybackSigner(config StreamSigningConfig, now func() time.Time) (*StreamPlaybackSigner, error) {
	if !identifier(config.AccountID, 256) || !identifier(config.Environment, 64) || !identifier(config.KeyID, 256) || !streamCustomerOrigin(config.CustomerOrigin) || now == nil || len(config.PrivateKeyPEM) == 0 || len(config.PrivateKeyPEM) > 32<<10 {
		return nil, ErrValidation
	}
	private := bytes.Clone(config.PrivateKeyPEM)
	defer clear(private)
	block, rest := pem.Decode(private)
	if block == nil || !bytes.HasPrefix(bytes.TrimSpace(private), []byte("-----BEGIN ")) || bytes.Count(private, []byte("-----BEGIN ")) != 1 || bytes.Count(private, []byte("-----END ")) != 1 || len(bytes.TrimSpace(rest)) != 0 || len(block.Headers) != 0 || block.Type != "RSA PRIVATE KEY" && block.Type != "PRIVATE KEY" {
		return nil, ErrValidation
	}
	key, err := jwt.ParseRSAPrivateKeyFromPEM(private)
	if err != nil || key == nil || key.N == nil || key.N.BitLen() < 2048 || key.N.BitLen() > 4096 || key.Validate() != nil {
		return nil, ErrValidation
	}
	return &StreamPlaybackSigner{key: key, keyID: config.KeyID, now: now}, nil
}

func (s *StreamPlaybackSigner) Sign(ctx context.Context, uid string, expiry time.Time) (SignedPlayback, error) {
	if s == nil || s.key == nil || s.now == nil {
		return SignedPlayback{}, ErrUnavailable
	}
	if ctx == nil || !hexString(uid, 32) {
		return SignedPlayback{}, ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return SignedPlayback{}, err
	}
	now := s.now()
	if err := ctx.Err(); err != nil {
		return SignedPlayback{}, err
	}
	if !timestamp(now) || !timestamp(expiry) || !expiry.After(now) || expiry.After(now.Add(PlaybackLifetime)) {
		return SignedPlayback{}, ErrValidation
	}
	encodedExpiry := expiry.UTC().Truncate(time.Second)
	if !encodedExpiry.After(now) {
		return SignedPlayback{}, ErrValidation
	}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"sub": uid, "kid": s.keyID, "exp": encodedExpiry.Unix(), "nbf": now.Unix()})
	token.Header["kid"] = s.keyID
	value, err := token.SignedString(s.key)
	if ctx.Err() != nil {
		return SignedPlayback{}, ctx.Err()
	}
	if err != nil {
		return SignedPlayback{}, ErrPlayback
	}
	completed := s.now()
	if err := ctx.Err(); err != nil {
		return SignedPlayback{}, err
	}
	if !timestamp(completed) || completed.Before(now) || !encodedExpiry.After(completed) {
		return SignedPlayback{}, ErrPlayback
	}
	return SignedPlayback{UID: uid, Value: value, ExpiresAt: encodedExpiry}, nil
}

func streamCustomerOrigin(raw string) bool {
	if !streamOrigin(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	const suffix = ".cloudflarestream.com"
	if !strings.HasPrefix(u.Host, "customer-") || !strings.HasSuffix(u.Host, suffix) {
		return false
	}
	code := strings.TrimSuffix(strings.TrimPrefix(u.Host, "customer-"), suffix)
	if code == "" || len(code) > 63 {
		return false
	}
	for _, r := range code {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return code[0] != '-' && code[len(code)-1] != '-'
}
