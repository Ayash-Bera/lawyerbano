package live

import (
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

type SDKSigner struct {
	key    string
	secret []byte
}

func NewSDKSigner(key, secret string) (*SDKSigner, error) {
	if !credentialText(key, 4096) || !credentialText(secret, 4096) {
		return nil, ErrValidation
	}
	return &SDKSigner{key: key, secret: []byte(secret)}, nil
}

func (s *SDKSigner) Sign(claims SDKClaims) (SDKToken, error) {
	if s == nil || s.key == "" || len(s.secret) == 0 {
		return SDKToken{}, ErrUnavailable
	}
	issuedAt := claims.IssuedAt.UTC()
	issued := issuedAt.Unix()
	if claims.Role < 0 || claims.Role > 1 || !meetingNumber(claims.MeetingNumber) || issuedAt.IsZero() || issued <= 0 || issuedAt.Year() < 1970 || issuedAt.Year() > 9999 || issued > 253402300799-int64(SDKTokenLifetime/time.Second) {
		return SDKToken{}, ErrValidation
	}
	expires := issued + int64(SDKTokenLifetime/time.Second)
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"appKey": s.key, "mn": claims.MeetingNumber, "role": claims.Role,
		"iat": issued, "exp": expires, "tokenExp": expires,
	})
	value, err := token.SignedString(s.secret)
	if err != nil {
		return SDKToken{}, ErrUnavailable
	}
	return SDKToken{Value: value, Key: s.key, ExpiresAt: time.Unix(expires, 0).UTC()}, nil
}

func credentialText(value string, limit int) bool {
	return len(value) > 0 && len(value) <= limit && !strings.ContainsRune(value, 0)
}

func meetingNumber(value string) bool {
	if len(value) < 9 || len(value) > 11 || value[0] == '0' {
		return false
	}
	for i := range len(value) {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}
