package config

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

func passwordChangeValues() map[string]string {
	return map[string]string{
		"AUTH_PASSWORD_CHANGE_RELEASE_APPROVED": "true",
		"AUTH_PASSWORD_CHANGE_TENANT":           "tenant-test",
		"AUTH_PASSWORD_CHANGE_CONNECTION_ID":    "con_test",
		"AUTH_PASSWORD_CHANGE_DEPLOYMENT":       "password-changed-1",
		"AUTH_PASSWORD_CHANGE_KEY_ID":           "current",
		"AUTH_PASSWORD_CHANGE_KEY":              strings.Repeat("12", 32),
	}
}

func TestPasswordChangeConfiguration(t *testing.T) {
	id := Identity{Enabled: true, Issuer: "https://identity.example/", TokenKey: bytes.Repeat([]byte{3}, 32)}
	id.Journal.EncryptionKey = bytes.Repeat([]byte{4}, 32)
	rate := bytes.Repeat([]byte{5}, 32)
	for _, tc := range []struct {
		name           string
		change         func(map[string]string, *Identity)
		valid, enabled bool
	}{
		{"current key", nil, true, true},
		{"rotation", func(v map[string]string, _ *Identity) {
			v["AUTH_PASSWORD_CHANGE_PREVIOUS_KEY_ID"] = "previous"
			v["AUTH_PASSWORD_CHANGE_PREVIOUS_KEY"] = strings.Repeat("34", 32)
		}, true, true},
		{"held", func(v map[string]string, _ *Identity) { v["AUTH_PASSWORD_CHANGE_RELEASE_APPROVED"] = "false" }, true, false},
		{"implicit held", func(v map[string]string, _ *Identity) { delete(v, "AUTH_PASSWORD_CHANGE_RELEASE_APPROVED") }, true, false},
		{"missing field", func(v map[string]string, _ *Identity) { delete(v, "AUTH_PASSWORD_CHANGE_TENANT") }, false, false},
		{"unknown approval", func(v map[string]string, _ *Identity) { v["AUTH_PASSWORD_CHANGE_RELEASE_APPROVED"] = "yes" }, false, false},
		{"identity held", func(_ map[string]string, id *Identity) { id.Enabled = false }, false, false},
		{"issuer absent", func(_ map[string]string, id *Identity) { id.Issuer = "" }, false, false},
		{"foreign deployment", func(v map[string]string, _ *Identity) { v["AUTH_PASSWORD_CHANGE_DEPLOYMENT"] = "password-changed-2" }, false, false},
		{"invalid tenant", func(v map[string]string, _ *Identity) { v["AUTH_PASSWORD_CHANGE_TENANT"] = "tenant/private" }, false, false},
		{"long connection", func(v map[string]string, _ *Identity) {
			v["AUTH_PASSWORD_CHANGE_CONNECTION_ID"] = strings.Repeat("x", 129)
		}, false, false},
		{"uppercase key", func(v map[string]string, _ *Identity) { v["AUTH_PASSWORD_CHANGE_KEY"] = strings.Repeat("AB", 32) }, false, false},
		{"short key", func(v map[string]string, _ *Identity) { v["AUTH_PASSWORD_CHANGE_KEY"] = "sensitive-key-marker" }, false, false},
		{"missing previous key", func(v map[string]string, _ *Identity) { v["AUTH_PASSWORD_CHANGE_PREVIOUS_KEY_ID"] = "previous" }, false, false},
		{"missing previous id", func(v map[string]string, _ *Identity) {
			v["AUTH_PASSWORD_CHANGE_PREVIOUS_KEY"] = strings.Repeat("34", 32)
		}, false, false},
		{"duplicate id", func(v map[string]string, _ *Identity) {
			v["AUTH_PASSWORD_CHANGE_PREVIOUS_KEY_ID"] = "current"
			v["AUTH_PASSWORD_CHANGE_PREVIOUS_KEY"] = strings.Repeat("34", 32)
		}, false, false},
		{"duplicate key", func(v map[string]string, _ *Identity) {
			v["AUTH_PASSWORD_CHANGE_PREVIOUS_KEY_ID"] = "previous"
			v["AUTH_PASSWORD_CHANGE_PREVIOUS_KEY"] = v["AUTH_PASSWORD_CHANGE_KEY"]
		}, false, false},
		{"token key reused", func(v map[string]string, id *Identity) {
			v["AUTH_PASSWORD_CHANGE_KEY"] = hex.EncodeToString(id.TokenKey)
		}, false, false},
		{"journal key reused", func(v map[string]string, id *Identity) {
			v["AUTH_PASSWORD_CHANGE_KEY"] = hex.EncodeToString(id.Journal.EncryptionKey)
		}, false, false},
		{"rate key reused", func(v map[string]string, _ *Identity) { v["AUTH_PASSWORD_CHANGE_KEY"] = hex.EncodeToString(rate) }, false, false},
		{"client secret reused", func(v map[string]string, id *Identity) {
			id.ClientSecret = strings.Repeat("c", 32)
			v["AUTH_PASSWORD_CHANGE_KEY"] = hex.EncodeToString([]byte(id.ClientSecret))
		}, false, false},
		{"management secret reused", func(v map[string]string, id *Identity) {
			id.ManagementClientSecret = strings.Repeat("m", 32)
			v["AUTH_PASSWORD_CHANGE_KEY"] = hex.EncodeToString([]byte(id.ManagementClientSecret))
		}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, identity := passwordChangeValues(), id
			if tc.change != nil {
				tc.change(v, &identity)
			}
			got, err := parsePasswordChange(func(k string) string { return v[k] }, identity, rate)
			if (err == nil) != tc.valid || got.Enabled != tc.enabled {
				t.Fatalf("valid=%v enabled=%v: %v", tc.valid, got.Enabled, err)
			}
			if err != nil && strings.Contains(err.Error(), "sensitive-key-marker") {
				t.Fatal("configuration error disclosed key")
			}
			if tc.valid && (got.Tenant != "tenant-test" || got.Deployment != "password-changed-1" || len(got.Keys["current"]) != 32) {
				t.Fatal("configured event association lost")
			}
		})
	}
	for _, flag := range []string{"", "false"} {
		got, err := parsePasswordChange(func(k string) string {
			if k == "AUTH_PASSWORD_CHANGE_RELEASE_APPROVED" {
				return flag
			}
			return ""
		}, Identity{}, nil)
		if err != nil || got.Enabled || len(got.Keys) != 0 {
			t.Fatal("absent receiver became available")
		}
	}
	v := values()
	v["AUTH_PASSWORD_CHANGE_KEY"] = "sensitive-key-marker"
	if _, err := Parse(func(k string) string { return v[k] }); err == nil || strings.Contains(err.Error(), "sensitive-key-marker") {
		t.Fatal("central configuration omitted event validation")
	}
}
