package identity

import (
	"net/http"
	"strings"
	"time"
)

type CookieConfig struct{ Secure bool }

func (c CookieConfig) Session(raw string, session Session, now time.Time) (*http.Cookie, error) {
	expires := session.AccessExpiresAt
	if session.AbsoluteExpiresAt.Before(expires) {
		expires = session.AbsoluteExpiresAt
	}
	if raw == "" || !now.Before(expires) {
		return nil, ErrUnauthenticated
	}
	cookie := c.cookie("lb_session", raw)
	cookie.Expires = expires
	if err := cookie.Valid(); err != nil || len(cookie.String()) > 4096 {
		return nil, ErrInvalidToken
	}
	return cookie, nil
}

func (c CookieConfig) Transaction(start LoginStart) *http.Cookie {
	cookie := c.cookie("lb_login", start.BrowserToken)
	cookie.SameSite = http.SameSiteLaxMode
	cookie.Expires = start.ExpiresAt
	return cookie
}

func (c CookieConfig) ClearSession() *http.Cookie { return c.clear("lb_session") }
func (c CookieConfig) ClearTransaction() *http.Cookie {
	cookie := c.clear("lb_login")
	cookie.SameSite = http.SameSiteLaxMode
	return cookie
}

func (c CookieConfig) cookie(name, value string) *http.Cookie {
	sameSite := http.SameSiteLaxMode
	if c.Secure {
		sameSite = http.SameSiteNoneMode
	}
	return &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: c.Secure, SameSite: sameSite}
}

func (c CookieConfig) clear(name string) *http.Cookie {
	cookie := c.cookie(name, "")
	cookie.MaxAge = -1
	cookie.Expires = time.Unix(1, 0)
	return cookie
}

func Credentials(request *http.Request) (string, bool, error) {
	var cookie string
	count := 0
	for _, candidate := range request.Cookies() {
		if candidate.Name == "lb_session" {
			count++
			cookie = candidate.Value
		}
	}
	present := count > 0
	if count > 1 || (present && cookie == "") {
		return "", present, ErrInvalidToken
	}
	headers := request.Header.Values("Authorization")
	if len(headers) > 1 {
		return "", present, ErrInvalidToken
	}
	bearer := ""
	if len(headers) == 1 {
		parts := strings.Fields(headers[0])
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			return "", present, ErrInvalidToken
		}
		bearer = parts[1]
	}
	if present && bearer != "" && cookie != bearer {
		return "", true, ErrInvalidToken
	}
	if present {
		return cookie, true, nil
	}
	if bearer != "" {
		return bearer, false, nil
	}
	return "", false, ErrUnauthenticated
}
