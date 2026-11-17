package media

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func streamSignerTestConfig(t *testing.T, bits int, kid string) (StreamSigningConfig, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatal("synthetic key generation failed")
	}
	return StreamSigningConfig{AccountID: streamTestConfig().AccountID, Environment: "test", CustomerOrigin: "https://customer-example.cloudflarestream.com", KeyID: kid, PrivateKeyPEM: pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})}, key
}

func streamSignerTestNew(t *testing.T, config StreamSigningConfig, clock func() time.Time) *StreamPlaybackSigner {
	t.Helper()
	s, err := NewStreamPlaybackSigner(config, clock)
	if err != nil || s == nil {
		t.Fatalf("valid signer: %v", err)
	}
	return s
}

func TestStreamPlaybackSignerExactClaimsAndImmutableKey(t *testing.T) {
	config, key := streamSignerTestConfig(t, 2048, "key-old")
	now := streamTestNow.Add(250 * time.Millisecond)
	signer := streamSignerTestNew(t, config, func() time.Time { return now })
	originalPEM := string(config.PrivateKeyPEM)
	for i := range config.PrivateKeyPEM {
		config.PrivateKeyPEM[i] = 0
	}
	expiry := now.Add(15 * time.Minute)
	got, err := signer.Sign(context.Background(), streamTestUID, expiry)
	if err != nil || got.UID != streamTestUID || !got.ExpiresAt.Equal(expiry.Truncate(time.Second)) {
		t.Fatalf("signed expiry: %v", err)
	}
	claims := jwt.MapClaims{}
	token, err := jwt.ParseWithClaims(got.Value, claims, func(token *jwt.Token) (any, error) {
		if token.Method != jwt.SigningMethodRS256 || token.Header["alg"] != "RS256" || token.Header["kid"] != "key-old" {
			t.Fatal("wrong signing algorithm or key")
		}
		for k := range token.Header {
			if k != "alg" && k != "kid" && k != "typ" {
				t.Fatal("unexpected JWT header")
			}
		}
		return &key.PublicKey, nil
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithTimeFunc(func() time.Time { return now }), jwt.WithJSONNumber())
	if err != nil || !token.Valid {
		t.Fatal("maintained verifier rejected token")
	}
	if len(claims) != 4 || claims["sub"] != streamTestUID || claims["kid"] != "key-old" || claims["exp"] != json.Number(strconv.FormatInt(expiry.Unix(), 10)) || claims["nbf"] != json.Number(strconv.FormatInt(now.Unix(), 10)) {
		t.Fatal("claim set changed")
	}
	if _, exists := claims["downloadable"]; exists {
		t.Fatal("download permission emitted")
	}
	streamTestRedacted(t, got, got.Value)
	streamTestRedacted(t, signer, originalPEM, "RSA PRIVATE KEY", key.D.String(), strings.Split(originalPEM, "\n")[1])
	streamTestRedacted(t, StreamSigningConfig{PrivateKeyPEM: []byte(originalPEM)}, originalPEM, "RSA PRIVATE KEY")
	config2, key2 := streamSignerTestConfig(t, 2048, "key-new")
	second := streamSignerTestNew(t, config2, func() time.Time { return now })
	next, err := second.Sign(context.Background(), streamTestUID, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = jwt.Parse(next.Value, func(token *jwt.Token) (any, error) {
		if token.Header["kid"] != "key-new" {
			t.Fatal("old key fallback")
		}
		return &key2.PublicKey, nil
	}, jwt.WithTimeFunc(func() time.Time { return now })); err != nil {
		t.Fatal("selected new key invalid")
	}
	if _, err = jwt.Parse(next.Value, func(*jwt.Token) (any, error) { return &key.PublicKey, nil }, jwt.WithTimeFunc(func() time.Time { return now })); err == nil {
		t.Fatal("new signer reused old key")
	}
}

func TestStreamPlaybackSignerExpiryAndContext(t *testing.T) {
	config, _ := streamSignerTestConfig(t, 2048, "key-active")
	now := streamTestNow.Add(900 * time.Millisecond)
	signer := streamSignerTestNew(t, config, func() time.Time { return now })
	for _, expiry := range []time.Time{time.Time{}, now, now.Add(-time.Second), now.Add(15*time.Minute + time.Nanosecond), now.Add(50 * time.Millisecond)} {
		if got, err := signer.Sign(context.Background(), streamTestUID, expiry); err == nil || got.Value != "" {
			t.Fatal("invalid or floor-expired token issued")
		}
	}
	for _, uid := range []string{"", strings.ToUpper(streamTestUID), "opaque", streamTestUID + "/other"} {
		if got, err := signer.Sign(context.Background(), uid, now.Add(time.Minute)); !errors.Is(err, ErrValidation) || got.Value != "" {
			t.Fatal("invalid video UID accepted")
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := signer.Sign(ctx, streamTestUID, now.Add(time.Minute)); !errors.Is(err, context.Canceled) || got.Value != "" {
		t.Fatal("canceled signing issued a token")
	}
	for _, stage := range []string{"cancel", "expire"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			armed := false
			s := streamSignerTestNew(t, config, func() time.Time {
				if armed {
					calls++
					if calls == 2 {
						if stage == "cancel" {
							cancel()
						} else {
							return now.Add(2 * time.Minute)
						}
					}
				}
				return now
			})
			armed = true
			got, err := s.Sign(ctx, streamTestUID, now.Add(time.Minute))
			if err == nil || got.Value != "" || calls < 2 {
				t.Fatal("post-signing authority clock not checked")
			}
			if stage == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal("post-signing cancellation hidden")
			}
		})
	}
}

func TestStreamPlaybackSignerRejectsUnsafeConfiguration(t *testing.T) {
	config, key := streamSignerTestConfig(t, 2048, "active-key")
	public, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecBytes, err := x509.MarshalECPrivateKey(ec)
	if err != nil {
		t.Fatal(err)
	}
	small, _ := streamSignerTestConfig(t, 1024, "small")
	for _, raw := range [][]byte{nil, []byte("private-parser-diagnostic"), pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecBytes}), append(append([]byte{}, config.PrivateKeyPEM...), []byte("trailing-secret")...), append(append([]byte{}, config.PrivateKeyPEM...), config.PrivateKeyPEM...), small.PrivateKeyPEM} {
		bad := config
		bad.PrivateKeyPEM = raw
		if s, e := NewStreamPlaybackSigner(bad, func() time.Time { return streamTestNow }); e == nil || s != nil {
			t.Fatal("unsafe key accepted")
		} else {
			streamTestRedacted(t, e, "private-parser-diagnostic", "trailing-secret")
		}
	}
	for _, origin := range []string{"http://customer-example.cloudflarestream.com", "https://cloudflarestream.com", "https://customer-example.cloudflarestream.com.foreign.invalid", "https://customer-example.cloudflarestream.com/", "https://customer-example.cloudflarestream.com:443", "https://user@customer-example.cloudflarestream.com", "https://customer-example.cloudflarestream.com?x=1", "https://customer-example.cloudflarestream.com#fragment"} {
		bad := config
		bad.CustomerOrigin = origin
		if s, e := NewStreamPlaybackSigner(bad, func() time.Time { return streamTestNow }); e == nil || s != nil {
			t.Fatal("unsafe customer origin accepted")
		}
	}
	for _, change := range []func(*StreamSigningConfig){func(c *StreamSigningConfig) { c.AccountID = "" }, func(c *StreamSigningConfig) { c.Environment = "bad/env" }, func(c *StreamSigningConfig) { c.KeyID = "" }} {
		bad := config
		change(&bad)
		if s, e := NewStreamPlaybackSigner(bad, func() time.Time { return streamTestNow }); e == nil || s != nil {
			t.Fatal("unbound key configuration accepted")
		}
	}
	if s, e := NewStreamPlaybackSigner(config, nil); e == nil || s != nil {
		t.Fatal("missing signing clock accepted")
	}
	var missing *StreamPlaybackSigner
	if got, err := missing.Sign(context.Background(), streamTestUID, streamTestNow.Add(time.Minute)); !errors.Is(err, ErrUnavailable) || got.Value != "" {
		t.Fatal("missing signer accepted")
	}
}
