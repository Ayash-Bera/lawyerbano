package config

import (
	"strings"
	"testing"
)

func TestIdentityConfiguration(t *testing.T) {
	values := map[string]string{}
	get := func(k string) string { return values[k] }
	c, err := parseIdentity(get, "development", []string{"http://127.0.0.1:3104"})
	if err != nil || c.Enabled {
		t.Fatalf("absent identity must stay disabled: %v", err)
	}
	values["AUTH0_CLIENT_SECRET"] = "sensitive-test-marker"
	if _, err = parseIdentity(get, "development", []string{"http://127.0.0.1:3104"}); err == nil || strings.Contains(err.Error(), values["AUTH0_CLIENT_SECRET"]) {
		t.Fatal("partial identity configuration not rejected safely")
	}
	values = map[string]string{"AUTH0_ISSUER": "https://example.auth0.com/", "AUTH0_CLIENT_ID": "web-client", "AUTH0_CLIENT_SECRET": "secret", "AUTH0_AUDIENCE": "https://api.example.test", "AUTH0_CALLBACK_URL": "http://127.0.0.1:8080/auth/callback", "AUTH_FRONTEND_ORIGIN": "http://127.0.0.1:3104", "AUTH_TOKEN_KEY": strings.Repeat("ab", 32), "AUTH_IDENTITY_RELEASE_APPROVED": "true", "RECOVERY_R2_ACCOUNT_ID": strings.Repeat("a", 32), "RECOVERY_R2_ACCESS_KEY_ID": "access", "RECOVERY_R2_SECRET_ACCESS_KEY": "secret", "RECOVERY_R2_BUCKET": "recovery", "RECOVERY_KEY_ID": "key-v1", "RECOVERY_ENCRYPTION_KEY": strings.Repeat("cd", 32)}
	values["AUTH0_MANAGEMENT_CLIENT_ID"] = "management-client"
	values["AUTH0_MANAGEMENT_CLIENT_SECRET"] = "management-secret"
	values["AUTH0_MANAGEMENT_AUDIENCE"] = "https://canonical.us.auth0.com/api/v2/"
	c, err = parseIdentity(get, "development", []string{"http://127.0.0.1:3104"})
	if err != nil || !c.Enabled {
		t.Fatalf("complete explicit configuration: %v", err)
	}
	for _, audience := range []string{"", "http://canonical.auth0.com/api/v2/", "https://canonical.auth0.com/api/v2/?secret=true", "https://canonical.auth0.com/", "https://user:secret@canonical.auth0.com/api/v2/"} {
		values["AUTH0_MANAGEMENT_AUDIENCE"] = audience
		if _, err = parseIdentity(get, "development", []string{"http://127.0.0.1:3104"}); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("management audience not rejected safely: %q", audience)
		}
	}
	values["AUTH0_MANAGEMENT_AUDIENCE"] = "https://canonical.us.auth0.com/api/v2/"
	values["AUTH0_ISSUER"] = "https://login.example.test/"
	if _, err = parseIdentity(get, "development", []string{"http://127.0.0.1:3104"}); err != nil {
		t.Fatalf("distinct canonical audience and custom issuer: %v", err)
	}
	values["RECOVERY_ENCRYPTION_KEY"] = ""
	if _, err = parseIdentity(get, "development", []string{"http://127.0.0.1:3104"}); err == nil {
		t.Fatal("approved identity without journal accepted")
	}
	values["RECOVERY_ENCRYPTION_KEY"] = strings.Repeat("cd", 32)
	values["AUTH0_CALLBACK_URL"] = "https://outside.example/auth/callback?secret=true"
	if _, err = parseIdentity(get, "production", []string{"http://127.0.0.1:3104"}); err == nil {
		t.Fatal("unsafe callback accepted")
	}
}
