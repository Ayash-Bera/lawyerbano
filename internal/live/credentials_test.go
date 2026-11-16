package live_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

func TestSDKSignerFixedClaimsAndSignature(t *testing.T) {
	for _, role := range []int{0, 1} {
		signer, err := live.NewSDKSigner("fixture-public-key", "fixture-signing-secret")
		if err != nil {
			t.Fatal(err)
		}
		in := live.SDKClaims{MeetingNumber: "12345678901", Role: role, IssuedAt: time.Unix(1700000000, 123).In(time.FixedZone("fixture", 19800))}
		got, err := signer.Sign(in)
		if err != nil {
			t.Fatal(err)
		}
		if got.Key != "fixture-public-key" || !got.ExpiresAt.Equal(time.Unix(1700001800, 0)) || got.ExpiresAt.Location() != time.UTC {
			t.Fatal("public key or expiry differs from supplied instant plus 1800 seconds")
		}
		parts := strings.Split(got.Value, ".")
		if len(parts) != 3 {
			t.Fatal("invalid compact token")
		}
		decode := func(s string) map[string]any {
			t.Helper()
			raw, err := base64.RawURLEncoding.DecodeString(s)
			if err != nil {
				t.Fatal(err)
			}
			var out map[string]any
			d := json.NewDecoder(strings.NewReader(string(raw)))
			d.UseNumber()
			if err := d.Decode(&out); err != nil {
				t.Fatal(err)
			}
			return out
		}
		if !reflect.DeepEqual(decode(parts[0]), map[string]any{"alg": "HS256", "typ": "JWT"}) {
			t.Fatal("unexpected signing header")
		}
		wantRole := json.Number("0")
		if role == 1 {
			wantRole = "1"
		}
		want := map[string]any{"appKey": "fixture-public-key", "mn": "12345678901", "role": wantRole, "iat": json.Number("1700000000"), "exp": json.Number("1700001800"), "tokenExp": json.Number("1700001800")}
		if !reflect.DeepEqual(decode(parts[1]), want) {
			t.Fatal("token contains missing, altered or extra claims")
		}
		mac := hmac.New(sha256.New, []byte("fixture-signing-secret"))
		mac.Write([]byte(parts[0] + "." + parts[1]))
		sig, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil || !hmac.Equal(sig, mac.Sum(nil)) {
			t.Fatal("signature does not authenticate exact encoded header and claims")
		}
		again, err := signer.Sign(in)
		if err != nil || again != got {
			t.Fatal("fixed input changed token or expiry")
		}
	}
}

func TestSDKSignerRejectsInvalidConfiguration(t *testing.T) {
	for _, tc := range []struct{ name, key, secret string }{
		{"empty key", "", "fixture-private"}, {"empty secret", "fixture-key", ""},
		{"key NUL", "fixture\x00key", "fixture-private"}, {"secret NUL", "fixture-key", "fixture\x00private"},
		{"large key", strings.Repeat("k", 4097), "fixture-private"}, {"large secret", "fixture-key", strings.Repeat("s", 4097)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := live.NewSDKSigner(tc.key, tc.secret)
			if got != nil || !errors.Is(err, live.ErrValidation) || err.Error() != live.ErrValidation.Error() {
				t.Fatal("invalid configuration did not return a generic validation error")
			}
		})
	}
	if _, err := live.NewSDKSigner(strings.Repeat("k", 4096), strings.Repeat("s", 4096)); err != nil {
		t.Fatal("bounded credentials rejected")
	}
}

func TestSDKSignerRejectsInvalidClaims(t *testing.T) {
	signer, err := live.NewSDKSigner("fixture-key", "fixture-private")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func(*live.SDKClaims)
	}{
		{"negative role", func(c *live.SDKClaims) { c.Role = -1 }},
		{"other role", func(c *live.SDKClaims) { c.Role = 2 }},
		{"short meeting", func(c *live.SDKClaims) { c.MeetingNumber = "12345678" }},
		{"long meeting", func(c *live.SDKClaims) { c.MeetingNumber = "123456789012" }},
		{"leading zero", func(c *live.SDKClaims) { c.MeetingNumber = "0123456789" }},
		{"signed meeting", func(c *live.SDKClaims) { c.MeetingNumber = "+123456789" }},
		{"meeting whitespace", func(c *live.SDKClaims) { c.MeetingNumber = "123456789 " }},
		{"meeting Unicode", func(c *live.SDKClaims) { c.MeetingNumber = "१२३४५६७८९" }},
		{"zero time", func(c *live.SDKClaims) { c.IssuedAt = time.Time{} }},
		{"epoch zero", func(c *live.SDKClaims) { c.IssuedAt = time.Unix(0, 0) }},
		{"before epoch", func(c *live.SDKClaims) { c.IssuedAt = time.Unix(-1, 0) }},
		{"expiry outside calendar", func(c *live.SDKClaims) { c.IssuedAt = time.Date(9999, 12, 31, 23, 40, 0, 0, time.UTC) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := live.SDKClaims{MeetingNumber: "123456789", IssuedAt: time.Unix(1700000000, 0)}
			tc.edit(&in)
			got, err := signer.Sign(in)
			if got != (live.SDKToken{}) || !errors.Is(err, live.ErrValidation) || err.Error() != live.ErrValidation.Error() {
				t.Fatal("invalid claims emitted credentials or a non-generic error")
			}
		})
	}
	for _, signer := range []*live.SDKSigner{nil, {}} {
		if got, err := signer.Sign(live.SDKClaims{}); err == nil || got != (live.SDKToken{}) {
			t.Fatal("unconfigured signer emitted credentials")
		}
	}
}

func TestSDKSignerUTCExpiryBoundary(t *testing.T) {
	signer, err := live.NewSDKSigner("fixture-key", "fixture-private")
	if err != nil {
		t.Fatal(err)
	}
	issued := time.Unix(253402298999, 0).In(time.FixedZone("fixture", 14*3600))
	for _, meeting := range []string{"123456789", "1234567890", "12345678901"} {
		got, err := signer.Sign(live.SDKClaims{MeetingNumber: meeting, IssuedAt: issued})
		if err != nil || got.ExpiresAt.Unix() != 253402300799 || got.ExpiresAt.Location() != time.UTC {
			t.Fatal("valid UTC expiry boundary rejected because of presentation timezone")
		}
	}
	if got, err := signer.Sign(live.SDKClaims{MeetingNumber: "123456789", IssuedAt: issued.Add(time.Second)}); !errors.Is(err, live.ErrValidation) || got != (live.SDKToken{}) {
		t.Fatal("expiry beyond supported UTC calendar accepted")
	}
}
