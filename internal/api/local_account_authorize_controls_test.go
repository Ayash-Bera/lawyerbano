package api

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"golang.org/x/oauth2"
)

type localURLProvider struct {
	identity.Provider
	address string
}

func (p localURLProvider) AuthorizationURL(identity.Authorization) (string, error) {
	return p.address, nil
}

func TestLocalAccountAuthorizationAdapter(t *testing.T) {
	for _, tc := range []struct {
		name, address string
		good          bool
	}{
		{"valid", "https://127.0.0.1:1234/authorize?state=sample", true},
		{"wrong host", "https://outside.test/authorize?state=sample", false},
		{"wrong scheme", "http://127.0.0.1:1234/authorize?state=sample", false},
		{"wrong path", "https://127.0.0.1:1234/other?state=sample", false},
		{"fragment", "https://127.0.0.1:1234/authorize#fragment", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := localBrowserProvider{Provider: localURLProvider{address: tc.address}, issuer: "https://127.0.0.1:1234/"}
			got, err := p.AuthorizationURL(identity.Authorization{})
			if (err == nil) != tc.good {
				t.Fatal("authorization target validation differed")
			}
			if tc.good {
				u, e := url.Parse(got)
				if e != nil || u.Scheme+"://"+u.Host != localAccountAPI || u.Path != "/__test/authorize" || u.Query().Get("state") != "sample" {
					t.Fatal("local target did not preserve query")
				}
			}
		})
	}
}

func localAuthQuery(verifier string) url.Values {
	hash := sha256.Sum256([]byte(verifier))
	return url.Values{"client_id": {"local-client"}, "redirect_uri": {localAccountAPI + "/auth/callback"}, "response_type": {"code"}, "scope": {"openid profile email offline_access"}, "state": {oauth2.GenerateVerifier()}, "nonce": {oauth2.GenerateVerifier()}, "audience": {"local-api"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(hash[:])}, "code_challenge_method": {"S256"}, "screen_hint": {"signup"}}
}

func TestLocalAccountAuthorizeAndCodeProof(t *testing.T) {
	grants := newLocalBrowserGrants()
	verifier := oauth2.GenerateVerifier()
	q := localAuthQuery(verifier)
	get := httptest.NewRequest("GET", localAccountAPI+"/__test/authorize?"+q.Encode(), nil)
	page := httptest.NewRecorder()
	grants.serve(page, get)
	if page.Code != 200 || !strings.Contains(page.Body.String(), "synthetic test account") {
		t.Fatal("synthetic page unavailable")
	}
	_, rest, ok := strings.Cut(page.Body.String(), `name="ticket" value="`)
	if !ok {
		t.Fatal("ticket missing")
	}
	ticket, _, ok := strings.Cut(rest, `"`)
	if !ok {
		t.Fatal("ticket malformed")
	}
	post := func(origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", localAccountAPI+"/__test/authorize", strings.NewReader(url.Values{"ticket": {ticket}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		grants.serve(w, r)
		return w
	}
	if post("http://outside.test").Code != 400 {
		t.Fatal("external origin accepted")
	}
	issued := post(localAccountAPI)
	if issued.Code != 303 {
		t.Fatal("valid authorization refused")
	}
	callback, err := url.Parse(issued.Header().Get("Location"))
	if err != nil || callback.Scheme+"://"+callback.Host != localAccountAPI || callback.Path != "/auth/callback" || callback.Query().Get("state") != q.Get("state") {
		t.Fatal("callback target incorrect")
	}
	if post(localAccountAPI).Code != 400 {
		t.Fatal("form replay accepted")
	}
	code := callback.Query().Get("code")
	if nonce, valid := grants.consumeCode(code, q.Get("code_challenge")); !valid || nonce != q.Get("nonce") {
		t.Fatal("valid proof rejected")
	}
	if _, valid := grants.consumeCode(code, q.Get("code_challenge")); valid {
		t.Fatal("authorization code replay accepted")
	}
}

func TestLocalAccountAuthorizationRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(url.Values)
	}{
		{"external callback", func(q url.Values) { q.Set("redirect_uri", "https://outside.test/auth/callback") }},
		{"duplicate state", func(q url.Values) { q.Add("state", oauth2.GenerateVerifier()) }},
		{"invalid challenge", func(q url.Values) { q.Set("code_challenge", "bad") }},
		{"wrong challenge method", func(q url.Values) { q.Set("code_challenge_method", "plain") }},
		{"unexpected field", func(q url.Values) { q.Set("next", "https://outside.test") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := localAuthQuery(oauth2.GenerateVerifier())
			tc.mutate(q)
			r := httptest.NewRequest("GET", localAccountAPI+"/__test/authorize?"+q.Encode(), nil)
			w := httptest.NewRecorder()
			newLocalBrowserGrants().serve(w, r)
			if w.Code != 400 {
				t.Fatal("unsafe authorization accepted")
			}
		})
	}
	g := newLocalBrowserGrants()
	g.codes["sample"] = localBrowserGrant{nonce: "nonce", challenge: "right", expires: time.Now().Add(time.Minute)}
	if _, ok := g.consumeCode("sample", "wrong"); ok {
		t.Fatal("wrong proof accepted")
	}
	if _, ok := g.consumeCode("sample", "right"); ok {
		t.Fatal("failed code was reusable")
	}
}

func TestLocalAccountDatabaseTargetValidation(t *testing.T) {
	for _, tc := range []struct {
		name, target, role string
		good               bool
	}{
		{"owner", "postgres://lawyerbano_owner:sample@127.0.0.1:55488/lawyerbano_test?sslmode=disable", "lawyerbano_owner", true},
		{"app", "postgres://lawyerbano_app:sample@127.0.0.1:55488/lawyerbano_test?sslmode=disable", "lawyerbano_app", true},
		{"application database", "postgres://lawyerbano_app:sample@127.0.0.1:55487/lawyerbano_test?sslmode=disable", "lawyerbano_app", false},
		{"external host", "postgres://lawyerbano_app:sample@outside.test:55488/lawyerbano_test?sslmode=disable", "lawyerbano_app", false},
		{"wrong role", "postgres://lawyerbano_owner:sample@127.0.0.1:55488/lawyerbano_test?sslmode=disable", "lawyerbano_app", false},
		{"duplicate setting", "postgres://lawyerbano_app:sample@127.0.0.1:55488/lawyerbano_test?sslmode=disable&sslmode=require", "lawyerbano_app", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := localAccountDatabase(tc.target, tc.role); got != tc.good {
				t.Fatal("database target validation differed")
			}
		})
	}
}
