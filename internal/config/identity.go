package config

import (
	"encoding/hex"
	"errors"
	"net/url"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"golang.org/x/net/publicsuffix"
)

type Identity struct {
	Enabled                                                               bool
	Issuer, ClientID, ClientSecret, Audience, CallbackURL, FrontendOrigin string
	ManagementClientID, ManagementClientSecret                            string
	ManagementAudience                                                    string
	TokenKey                                                              []byte
	Journal                                                               recovery.R2Config
}

func parseIdentity(get func(string) string, environment string, origins []string) (Identity, error) {
	c := Identity{Issuer: get("AUTH0_ISSUER"), ClientID: get("AUTH0_CLIENT_ID"), ClientSecret: get("AUTH0_CLIENT_SECRET"), Audience: get("AUTH0_AUDIENCE"), CallbackURL: get("AUTH0_CALLBACK_URL"), FrontendOrigin: get("AUTH_FRONTEND_ORIGIN")}
	c.ManagementClientID, c.ManagementClientSecret = get("AUTH0_MANAGEMENT_CLIENT_ID"), get("AUTH0_MANAGEMENT_CLIENT_SECRET")
	c.ManagementAudience = get("AUTH0_MANAGEMENT_AUDIENCE")
	c.Journal = recovery.R2Config{AccountID: get("RECOVERY_R2_ACCOUNT_ID"), AccessKeyID: get("RECOVERY_R2_ACCESS_KEY_ID"), SecretAccessKey: get("RECOVERY_R2_SECRET_ACCESS_KEY"), Bucket: get("RECOVERY_R2_BUCKET"), KeyID: get("RECOVERY_KEY_ID")}
	tokenKey, journalKey, approved := get("AUTH_TOKEN_KEY"), get("RECOVERY_ENCRYPTION_KEY"), get("AUTH_IDENTITY_RELEASE_APPROVED")
	configured := []string{c.Issuer, c.ClientID, c.ClientSecret, c.Audience, c.CallbackURL, c.FrontendOrigin, c.ManagementClientID, c.ManagementClientSecret, c.ManagementAudience, tokenKey, c.Journal.AccountID, c.Journal.AccessKeyID, c.Journal.SecretAccessKey, c.Journal.Bucket, c.Journal.KeyID, journalKey}
	any := false
	for _, v := range configured {
		any = any || v != ""
	}
	if !any && (approved == "" || approved == "false") {
		return c, nil
	}
	invalid := errors.New("identity requires complete valid provider, cookie, journal and release settings")
	for _, v := range configured {
		if v == "" {
			return Identity{}, invalid
		}
	}
	if approved != "true" && approved != "false" && approved != "" {
		return Identity{}, invalid
	}
	issuer, err := url.Parse(c.Issuer)
	if err != nil || issuer.Scheme != "https" || issuer.Hostname() == "" || issuer.User != nil || issuer.Path != "/" || issuer.RawQuery != "" || issuer.Fragment != "" {
		return Identity{}, invalid
	}
	management, err := url.Parse(c.ManagementAudience)
	if err != nil || management.Scheme != "https" || management.Hostname() == "" || management.User != nil || management.Port() != "" || management.Path != "/api/v2/" || management.RawPath != "" || management.RawQuery != "" || management.ForceQuery || management.Fragment != "" {
		return Identity{}, invalid
	}
	callback, err := url.Parse(c.CallbackURL)
	if err != nil || callback.User != nil || callback.Path != "/auth/callback" || callback.RawQuery != "" || callback.Fragment != "" || callback.Hostname() == "" {
		return Identity{}, invalid
	}
	if callback.Scheme != "https" && (environment == "production" || callback.Scheme != "http" || (callback.Hostname() != "127.0.0.1" && callback.Hostname() != "localhost")) {
		return Identity{}, invalid
	}
	allowed := false
	for _, origin := range origins {
		allowed = allowed || origin == c.FrontendOrigin
	}
	if !allowed {
		return Identity{}, invalid
	}
	frontend, err := url.Parse(c.FrontendOrigin)
	if err != nil {
		return Identity{}, invalid
	}
	if environment != "production" && (frontend.Hostname() != callback.Hostname() || frontend.Scheme != callback.Scheme) {
		return Identity{}, invalid
	}
	if environment == "production" {
		frontSite, frontErr := publicsuffix.EffectiveTLDPlusOne(frontend.Hostname())
		backSite, backErr := publicsuffix.EffectiveTLDPlusOne(callback.Hostname())
		if frontErr != nil || backErr != nil || frontSite != backSite || strings.HasSuffix(frontend.Hostname(), ".vercel.app") || strings.HasSuffix(callback.Hostname(), ".railway.app") {
			return Identity{}, invalid
		}
	}
	if environment == "production" && !strings.HasPrefix(c.FrontendOrigin, "https://") {
		return Identity{}, invalid
	}
	c.TokenKey, err = hex.DecodeString(tokenKey)
	if err != nil || len(c.TokenKey) != 32 {
		return Identity{}, invalid
	}
	c.Journal.EncryptionKey, err = hex.DecodeString(journalKey)
	if err != nil || len(c.Journal.EncryptionKey) != 32 {
		return Identity{}, invalid
	}
	if _, err := recovery.NewR2Journal(c.Journal); err != nil {
		return Identity{}, invalid
	}
	c.Enabled = approved == "true"
	return c, nil
}
