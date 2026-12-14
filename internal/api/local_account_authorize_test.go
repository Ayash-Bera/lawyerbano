package api

import (
	"crypto/subtle"
	"encoding/base64"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"golang.org/x/oauth2"
)

const localAccountAPI = "http://127.0.0.1:48187"
const localAccountFrontend = "http://127.0.0.1:3187"

type localBrowserProvider struct {
	identity.Provider
	issuer string
}

func (p localBrowserProvider) AuthorizationURL(a identity.Authorization) (string, error) {
	address, err := p.Provider.AuthorizationURL(a)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(address)
	issuer, issuerErr := url.Parse(p.issuer)
	if err != nil || issuerErr != nil || u.Scheme != "https" || u.Host != issuer.Host || u.User != nil || u.Path != "/authorize" || u.RawPath != "" || u.Fragment != "" {
		return "", identity.ErrProviderUnavailable
	}
	u.Scheme, u.Host, u.Path = "http", "127.0.0.1:48187", "/__test/authorize"
	return u.String(), nil
}

type localBrowserGrant struct {
	state, nonce, challenge string
	expires                 time.Time
}

type localBrowserGrants struct {
	mu    sync.Mutex
	forms map[string]localBrowserGrant
	codes map[string]localBrowserGrant
}

func newLocalBrowserGrants() *localBrowserGrants {
	return &localBrowserGrants{forms: make(map[string]localBrowserGrant), codes: make(map[string]localBrowserGrant)}
}

func (g *localBrowserGrants) consumeCode(code, challenge string) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	grant, ok := g.codes[code]
	delete(g.codes, code)
	if !ok || !time.Now().Before(grant.expires) || subtle.ConstantTimeCompare([]byte(grant.challenge), []byte(challenge)) != 1 {
		return "", false
	}
	return grant.nonce, true
}

func localVerifier(value string) bool {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	return err == nil && len(decoded) == 32 && base64.RawURLEncoding.EncodeToString(decoded) == value
}

var localAuthorizePage = template.Must(template.New("local-authorize").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Local sample account</title></head><body><main><h1>Local sample account</h1><p>This is a synthetic test account. Do not enter personal information.</p><form method="post" action="/__test/authorize"><input type="hidden" name="ticket" value="{{.}}"><button type="submit">Continue with sample account</button></form></main></body></html>`))

func (g *localBrowserGrants) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	if r.Host != "127.0.0.1:48187" || r.URL.Path != "/__test/authorize" || r.URL.RawPath != "" {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		q, err := url.ParseQuery(r.URL.RawQuery)
		allowed := map[string]bool{"client_id": true, "redirect_uri": true, "response_type": true, "scope": true, "state": true, "nonce": true, "audience": true, "code_challenge": true, "code_challenge_method": true, "screen_hint": true}
		if err != nil {
			http.Error(w, "Invalid local authorization", 400)
			return
		}
		for key, values := range q {
			if !allowed[key] || len(values) != 1 {
				http.Error(w, "Invalid local authorization", 400)
				return
			}
		}
		if q.Get("client_id") != "local-client" || q.Get("redirect_uri") != localAccountAPI+"/auth/callback" || q.Get("response_type") != "code" || q.Get("scope") != "openid profile email offline_access" || q.Get("audience") != "local-api" || q.Get("code_challenge_method") != "S256" || !localVerifier(q.Get("state")) || !localVerifier(q.Get("nonce")) || !localVerifier(q.Get("code_challenge")) || (q.Get("screen_hint") != "" && q.Get("screen_hint") != "signup") {
			http.Error(w, "Invalid local authorization", 400)
			return
		}
		ticket := oauth2.GenerateVerifier()
		g.mu.Lock()
		for key, grant := range g.forms {
			if !time.Now().Before(grant.expires) {
				delete(g.forms, key)
			}
		}
		for key, grant := range g.codes {
			if !time.Now().Before(grant.expires) {
				delete(g.codes, key)
			}
		}
		if len(g.forms) >= 128 {
			g.mu.Unlock()
			http.Error(w, "Local authorization busy", 503)
			return
		}
		g.forms[ticket] = localBrowserGrant{state: q.Get("state"), nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), expires: time.Now().Add(2 * time.Minute)}
		g.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = localAuthorizePage.Execute(w, ticket)
	case http.MethodPost:
		if r.Header.Get("Origin") != localAccountAPI || r.URL.RawQuery != "" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			http.Error(w, "Invalid local authorization", 400)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil || len(r.PostForm) != 1 || len(r.PostForm["ticket"]) != 1 || !localVerifier(r.PostForm.Get("ticket")) {
			http.Error(w, "Invalid local authorization", 400)
			return
		}
		g.mu.Lock()
		grant, ok := g.forms[r.PostForm.Get("ticket")]
		delete(g.forms, r.PostForm.Get("ticket"))
		code := oauth2.GenerateVerifier()
		if ok && time.Now().Before(grant.expires) && len(g.codes) < 128 {
			g.codes[code] = grant
		} else {
			ok = false
		}
		g.mu.Unlock()
		if !ok {
			http.Error(w, "Invalid local authorization", 400)
			return
		}
		q := url.Values{"state": {grant.state}, "code": {code}}
		http.Redirect(w, r, localAccountAPI+"/auth/callback?"+q.Encode(), http.StatusSeeOther)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

var _ identity.Provider = localBrowserProvider{}
