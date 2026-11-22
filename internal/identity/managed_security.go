package identity

import (
	"context"
	"net/url"
)

// BeginSecurity always starts the existing browser-bound flow, including for a current session.
func (s *Service) BeginSecurity(ctx context.Context, original *Session) (LoginStart, error) {
	if err := ctx.Err(); err != nil {
		return LoginStart{}, err
	}
	var binding *ReauthenticationBinding
	if original != nil {
		binding = &ReauthenticationBinding{SessionID: original.ID, Generation: original.Generation, Key: original.Key}
	}
	start, err := s.begin(ctx, "/account/security", binding)
	if err != nil {
		return LoginStart{}, err
	}
	address, err := url.Parse(start.URL)
	issuer, issuerErr := url.Parse(s.config.Issuer)
	if err != nil || issuerErr != nil || address.Scheme != "https" || address.Host != issuer.Host || address.User != nil || address.Path != "/authorize" || address.RawPath != "" || address.Fragment != "" || address.Opaque != "" {
		return LoginStart{}, ErrProviderUnavailable
	}
	query, err := url.ParseQuery(address.RawQuery)
	if err != nil {
		return LoginStart{}, ErrProviderUnavailable
	}
	for _, values := range query {
		if len(values) != 1 {
			return LoginStart{}, ErrProviderUnavailable
		}
	}
	if query.Get("state") == "" || query.Get("nonce") == "" || query.Get("code_challenge") == "" || query.Get("code_challenge_method") != "S256" || query.Get("response_type") != "code" {
		return LoginStart{}, ErrProviderUnavailable
	}
	query.Set("prompt", "login")
	address.RawQuery = query.Encode()
	start.URL = address.String()
	if err := ctx.Err(); err != nil {
		return LoginStart{}, err
	}
	return start, nil
}
