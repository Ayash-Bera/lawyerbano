package config

import (
	"bytes"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
)

type PasswordChange struct {
	Enabled                          bool
	Tenant, ConnectionID, Deployment string
	Keys                             map[string][]byte
}

var passwordChangeIdentifier = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
var passwordChangeKey = regexp.MustCompile(`^[a-f0-9]{64}$`)

func parsePasswordChange(get func(string) string, identity Identity, rateKey []byte) (PasswordChange, error) {
	c := PasswordChange{Tenant: get("AUTH_PASSWORD_CHANGE_TENANT"), ConnectionID: get("AUTH_PASSWORD_CHANGE_CONNECTION_ID"), Deployment: get("AUTH_PASSWORD_CHANGE_DEPLOYMENT")}
	approved := get("AUTH_PASSWORD_CHANGE_RELEASE_APPROVED")
	keyID, key := get("AUTH_PASSWORD_CHANGE_KEY_ID"), get("AUTH_PASSWORD_CHANGE_KEY")
	previousID, previousKey := get("AUTH_PASSWORD_CHANGE_PREVIOUS_KEY_ID"), get("AUTH_PASSWORD_CHANGE_PREVIOUS_KEY")
	if c.Tenant == "" && c.ConnectionID == "" && c.Deployment == "" && keyID == "" && key == "" && previousID == "" && previousKey == "" && (approved == "" || approved == "false") {
		return c, nil
	}
	invalid := errors.New("password-change receiver requires complete independent signing keys, reviewed deployment and identity settings")
	identifier := func(s string, max int) bool { return len(s) <= max && passwordChangeIdentifier.MatchString(s) }
	issuerASCII := len(identity.Issuer) <= 512
	for _, c := range []byte(identity.Issuer) {
		issuerASCII = issuerASCII && c >= 0x21 && c <= 0x7e
	}
	issuer, err := url.Parse(identity.Issuer)
	if err != nil || !issuerASCII || issuer.Scheme != "https" || issuer.Hostname() == "" || issuer.User != nil || issuer.Path != "/" || issuer.RawPath != "" || issuer.RawQuery != "" || issuer.ForceQuery || issuer.Fragment != "" || issuer.Opaque != "" {
		return PasswordChange{}, invalid
	}
	if (approved != "" && approved != "false" && approved != "true") || (approved == "true" && !identity.Enabled) || !identifier(c.Tenant, 128) || !identifier(c.ConnectionID, 128) || c.Deployment != "password-changed-1" || !identifier(keyID, 64) || !passwordChangeKey.MatchString(key) {
		return PasswordChange{}, invalid
	}
	if (previousID == "") != (previousKey == "") || (previousID != "" && (!identifier(previousID, 64) || previousID == keyID || !passwordChangeKey.MatchString(previousKey) || previousKey == key)) {
		return PasswordChange{}, invalid
	}
	c.Keys = make(map[string][]byte, 2)
	for name, encoded := range map[string]string{keyID: key, previousID: previousKey} {
		if name == "" {
			continue
		}
		decoded, err := hex.DecodeString(encoded)
		if err != nil || len(decoded) != 32 {
			return PasswordChange{}, invalid
		}
		for _, other := range [][]byte{identity.TokenKey, identity.Journal.EncryptionKey, rateKey, []byte(identity.ClientSecret), []byte(identity.ManagementClientSecret), []byte(identity.Journal.SecretAccessKey)} {
			if bytes.Equal(decoded, other) {
				return PasswordChange{}, invalid
			}
		}
		c.Keys[name] = decoded
	}
	c.Enabled = approved == "true"
	return c, nil
}
