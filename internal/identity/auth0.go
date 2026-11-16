package identity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/auth0/go-auth0/v3/authentication"
	"github.com/auth0/go-auth0/v3/authentication/oauth"
	management "github.com/auth0/go-auth0/v3/management/client"
	"github.com/auth0/go-auth0/v3/management/core"
	"github.com/auth0/go-auth0/v3/management/option"
	"github.com/auth0/go-jwt-middleware/v3/jwks"
	"github.com/auth0/go-jwt-middleware/v3/validator"
	"github.com/lestrrat-go/jwx/v2/jwt"
	"golang.org/x/oauth2"
)

type ProviderConfig struct {
	Issuer                 string
	ClientID               string
	ClientSecret           string
	Audience               string
	RedirectURL            string
	ManagementClientID     string
	ManagementClientSecret string
	// Auth0 keeps this identifier on the canonical tenant domain with custom issuers.
	ManagementAudience string
}

type Auth0 struct {
	config     ProviderConfig
	auth       *authentication.Authentication
	management *management.Management
	validator  *validator.Validator
}

func NewAuth0(ctx context.Context, config ProviderConfig, client *http.Client) (*Auth0, error) {
	issuer, err := url.Parse(config.Issuer)
	redirect, redirectErr := url.Parse(config.RedirectURL)
	managementAudience, audienceErr := url.Parse(config.ManagementAudience)
	if audienceErr != nil || managementAudience.Scheme != "https" || managementAudience.Hostname() == "" ||
		managementAudience.User != nil || managementAudience.Path != "/api/v2/" || managementAudience.RawPath != "" ||
		managementAudience.RawQuery != "" || managementAudience.ForceQuery || managementAudience.Fragment != "" {
		return nil, ErrConfiguration
	}
	if err != nil || issuer.Scheme != "https" || issuer.Host == "" ||
		issuer.User != nil || issuer.Path != "/" || issuer.RawQuery != "" ||
		issuer.Fragment != "" || issuer.RawPath != "" || redirectErr != nil ||
		redirect.Host == "" || redirect.User != nil || redirect.Fragment != "" || redirect.RawQuery != "" ||
		(redirect.Scheme != "https" && !(redirect.Scheme == "http" &&
			(redirect.Hostname() == "localhost" || redirect.Hostname() == "127.0.0.1" || redirect.Hostname() == "::1"))) ||
		config.ClientID == "" || config.ClientSecret == "" || config.Audience == "" ||
		config.ManagementClientID == "" || config.ManagementClientSecret == "" {
		return nil, ErrConfiguration
	}
	transport := http.Client{Timeout: 10 * time.Second}
	if client != nil {
		transport = *client
		if transport.Timeout == 0 {
			transport.Timeout = 10 * time.Second
		}
	}
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	auth, err := authentication.New(ctx, issuer.Host, authentication.WithClientID(config.ClientID), authentication.WithClientSecret(config.ClientSecret), authentication.WithIDTokenSigningAlg("RS256"), authentication.WithClient(&transport), authentication.WithNoRetries())
	if err != nil {
		return nil, fmt.Errorf("initialize identity SDK: %w", ErrProviderUnavailable)
	}
	keysURL := issuer.ResolveReference(&url.URL{Path: "/.well-known/jwks.json"})
	keys, err := jwks.NewCachingProvider(jwks.WithIssuerURL(issuer), jwks.WithCustomJWKSURI(keysURL), jwks.WithCustomClient(&transport), jwks.WithCacheTTL(5*time.Minute), jwks.WithStrictJWKSURIOrigin())
	if err != nil {
		return nil, fmt.Errorf("initialize access keys: %w", ErrConfiguration)
	}
	access, err := validator.New(validator.WithKeyFunc(keys.KeyFunc), validator.WithAlgorithm(validator.RS256), validator.WithIssuer(config.Issuer), validator.WithAudience(config.Audience), validator.WithAllowedClockSkew(0))
	if err != nil {
		return nil, fmt.Errorf("initialize access validator: %w", ErrConfiguration)
	}
	managementContext := context.WithValue(ctx, oauth2.HTTPClient, &transport)
	admin := management.NewWithOptions(option.WithBaseURL(config.Issuer+"api/v2"), option.WithHTTPClient(&transport), option.WithClientCredentialsAndAudience(managementContext, config.ManagementClientID, config.ManagementClientSecret, config.ManagementAudience), option.WithoutRetries())
	return &Auth0{config: config, auth: auth, management: admin, validator: access}, nil
}

func (a *Auth0) AuthorizationURL(request Authorization) (string, error) {
	if request.State == "" || request.Nonce == "" || len(request.Verifier) < 43 || len(request.Verifier) > 128 {
		return "", ErrTransaction
	}
	config := oauth2.Config{ClientID: a.config.ClientID, RedirectURL: a.config.RedirectURL, Endpoint: oauth2.Endpoint{AuthURL: a.config.Issuer + "authorize"}, Scopes: []string{"openid", "profile", "email", "offline_access"}}
	return config.AuthCodeURL(request.State, oauth2.SetAuthURLParam("nonce", request.Nonce), oauth2.SetAuthURLParam("audience", a.config.Audience), oauth2.S256ChallengeOption(request.Verifier)), nil
}

func (a *Auth0) Exchange(ctx context.Context, code, verifier, nonce string) (Tokens, error) {
	if code == "" || nonce == "" || len(verifier) < 43 {
		return Tokens{}, ErrTransaction
	}
	tokens, err := a.auth.OAuth.LoginWithAuthCodeWithPKCE(ctx, oauth.LoginWithAuthCodeWithPKCERequest{Code: code, CodeVerifier: verifier, RedirectURI: a.config.RedirectURL}, oauth.IDTokenValidationOptions{Nonce: nonce})
	if err != nil {
		return Tokens{}, fmt.Errorf("exchange authorization code: %w", ErrProviderUnavailable)
	}
	if tokens == nil || tokens.IDToken == "" {
		return Tokens{}, ErrInvalidToken
	}
	// The SDK has verified signature, issuer, client audience and nonce above.
	id, err := jwt.ParseString(tokens.IDToken, jwt.WithVerify(false), jwt.WithValidate(false))
	if err != nil || !time.Now().Before(id.Expiration()) || id.IssuedAt().IsZero() || id.IssuedAt().After(time.Now()) {
		return Tokens{}, ErrInvalidToken
	}
	result, err := a.validatedTokens(ctx, tokens)
	if err != nil {
		return Tokens{}, err
	}
	if id.Subject() != result.Claims.Key.Subject {
		return Tokens{}, ErrInvalidToken
	}
	email, _ := id.Get("email")
	verified, _ := id.Get("email_verified")
	name, _ := id.Get("name")
	result.Profile = Profile{Key: result.Claims.Key}
	result.Profile.Email, _ = email.(string)
	result.Profile.EmailVerified, _ = verified.(bool)
	result.Profile.Name, _ = name.(string)
	if result.Profile.Email == "" {
		return Tokens{}, ErrInvalidToken
	}
	return result, nil
}

func (a *Auth0) ValidateAccess(ctx context.Context, raw string) (AccessClaims, error) {
	if raw == "" || len(raw) > 16384 {
		return AccessClaims{}, ErrInvalidToken
	}
	value, err := a.validator.ValidateToken(ctx, raw)
	if err != nil {
		return AccessClaims{}, ErrInvalidToken
	}
	claims, ok := value.(*validator.ValidatedClaims)
	if !ok || claims.RegisteredClaims.Subject == "" || claims.RegisteredClaims.IssuedAt <= 0 || claims.RegisteredClaims.Expiry <= 0 || claims.ConfirmationClaim != nil || claims.RegisteredClaims.Act != nil {
		return AccessClaims{}, ErrInvalidToken
	}
	registered := claims.RegisteredClaims
	result := AccessClaims{Key: Key{Issuer: registered.Issuer, Subject: registered.Subject}, IssuedAt: time.Unix(registered.IssuedAt, 0), ExpiresAt: time.Unix(registered.Expiry, 0)}
	if !time.Now().Before(result.ExpiresAt) || result.IssuedAt.After(time.Now()) {
		return AccessClaims{}, ErrInvalidToken
	}
	return result, nil
}

func (a *Auth0) Refresh(ctx context.Context, credential string) (Tokens, error) {
	if credential == "" {
		return Tokens{}, ErrUnauthenticated
	}
	tokens, err := a.auth.OAuth.RefreshToken(ctx, oauth.RefreshTokenRequest{RefreshToken: credential}, oauth.IDTokenValidationOptions{})
	if err != nil {
		return Tokens{}, fmt.Errorf("rotate provider credential: %w", ErrProviderUnavailable)
	}
	return a.validatedTokens(ctx, tokens)
}

func (a *Auth0) validatedTokens(ctx context.Context, tokens *oauth.TokenSet) (Tokens, error) {
	if tokens == nil || tokens.AccessToken == "" || tokens.RefreshToken == "" || !strings.EqualFold(tokens.TokenType, "Bearer") {
		return Tokens{}, ErrInvalidToken
	}
	claims, err := a.ValidateAccess(ctx, tokens.AccessToken)
	if err != nil {
		return Tokens{}, err
	}
	return Tokens{AccessToken: tokens.AccessToken, RefreshToken: tokens.RefreshToken, Claims: claims}, nil
}

func (a *Auth0) Security(ctx context.Context, key Key) (SecurityState, error) {
	if key.Issuer != a.config.Issuer || key.Subject == "" {
		return SecurityState{}, ErrInvalidToken
	}
	user, err := a.management.Users.Get(ctx, key.Subject, nil)
	if err != nil {
		var response *core.APIError
		if errors.As(err, &response) && response.StatusCode == 404 {
			return SecurityState{Exists: false}, nil
		}
		return SecurityState{}, fmt.Errorf("lookup provider security: %w", ErrProviderUnavailable)
	}
	if user == nil || user.GetUserID() != key.Subject {
		return SecurityState{}, ErrProviderUnavailable
	}
	state := SecurityState{Exists: true, Blocked: user.GetBlocked()}
	if strings.HasPrefix(key.Subject, "auth0|") && user.LastPasswordReset != nil {
		state.PasswordReset = user.LastPasswordReset.UTC().Format(time.RFC3339Nano)
	}
	return state, nil
}
