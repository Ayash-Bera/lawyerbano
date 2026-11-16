package config

import (
	"encoding/json"
	"strings"
	"testing"
)

func liveValues() map[string]string {
	return map[string]string{
		"ZOOM_ACCOUNT_ID": "local-account", "ZOOM_CLIENT_ID": "local-client", "ZOOM_CLIENT_SECRET": "private-rest-marker",
		"ZOOM_SDK_KEY": "local-sdk", "ZOOM_SDK_SECRET": "private-sdk-marker", "ZOOM_WEBHOOK_SECRET": "private-webhook-marker",
		"LIVE_INBOX_ENCRYPTION_KEY": strings.Repeat("ef", 32),
	}
}

func TestLiveReleaseDependencies(t *testing.T) {
	for _, tc := range []struct {
		name, schedule, join, webhook         string
		identity, configured, payments, valid bool
	}{
		{"configured held", "", "", "", true, true, false, true},
		{"webhook during hold", "false", "false", "true", true, true, false, true},
		{"schedule only", "true", "false", "true", true, true, true, true},
		{"all released", "true", "true", "true", true, true, true, true},
		{"identity missing", "", "", "", false, true, true, false},
		{"purchase history missing", "", "", "", true, false, true, false},
		{"payments held", "true", "false", "true", true, true, false, false},
		{"schedule without intake", "true", "false", "false", true, true, true, false},
		{"join without schedule", "false", "true", "true", true, true, true, false},
		{"noncanonical schedule", "TRUE", "false", "true", true, true, true, false},
		{"noncanonical join", "true", "1", "true", true, true, true, false},
		{"noncanonical webhook", "true", "true", "yes", true, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := liveValues()
			v["LIVE_SCHEDULE_RELEASE_APPROVED"], v["LIVE_JOIN_RELEASE_APPROVED"], v["LIVE_WEBHOOK_RELEASE_APPROVED"] = tc.schedule, tc.join, tc.webhook
			calls := map[string]int{}
			c, err := parseLive(func(k string) string { calls[k]++; return v[k] }, Identity{Enabled: tc.identity}, Payments{Configured: tc.configured, Enabled: tc.payments})
			if (err == nil) != tc.valid {
				t.Fatal("release dependencies", err)
			}
			for key, count := range calls {
				if count != 1 {
					t.Fatal("configuration read more than once", key)
				}
			}
			if !tc.valid {
				if c.Configured || c.Scheduling || c.Joining || c.Webhooks || len(c.InboxEncryptionKey) != 0 {
					t.Fatal("invalid configuration returned usable state")
				}
				return
			}
			if !c.Configured || c.Scheduling != (tc.schedule == "true") || c.Joining != (tc.join == "true") || c.Webhooks != (tc.webhook == "true") || len(c.InboxEncryptionKey) != 32 {
				t.Fatal("release configuration changed")
			}
			encoded, err := json.Marshal(c)
			if err != nil || strings.Contains(string(encoded), "private-") || strings.Contains(string(encoded), v["LIVE_INBOX_ENCRYPTION_KEY"]) {
				t.Fatal("private configuration disclosed")
			}
		})
	}
}

func TestLiveConfigDefaultsAndCredentialBounds(t *testing.T) {
	c, err := Parse(func(k string) string { return values()[k] })
	if err != nil || c.Live.Configured || c.Live.Scheduling || c.Live.Joining || c.Live.Webhooks {
		t.Fatal("public defaults changed", err)
	}
	for key := range liveValues() {
		for _, invalid := range []string{"", " private-marker", "private-marker\x00", "private-marker\n", "private-marker\u0085", strings.Repeat("x", 4097)} {
			v := liveValues()
			v[key] = invalid
			_, err := parseLive(func(k string) string { return v[k] }, Identity{Enabled: true}, Payments{Configured: true})
			if err == nil || strings.Contains(err.Error(), "private-marker") {
				t.Fatal("invalid credential or disclosed diagnostic", key, err)
			}
		}
	}
	for _, key := range []string{strings.Repeat("a", 63), strings.Repeat("z", 64), strings.Repeat("a", 66)} {
		v := liveValues()
		v["LIVE_INBOX_ENCRYPTION_KEY"] = key
		if _, err := parseLive(func(k string) string { return v[k] }, Identity{Enabled: true}, Payments{Configured: true}); err == nil {
			t.Fatal("invalid encryption key accepted")
		}
	}
}

func TestLiveConfigRejectsPartialCredentialsAndUnconfiguredRelease(t *testing.T) {
	for _, key := range []string{
		"LIVE_SCHEDULE_RELEASE_APPROVED", "LIVE_JOIN_RELEASE_APPROVED", "LIVE_WEBHOOK_RELEASE_APPROVED",
		"ZOOM_ACCOUNT_ID", "ZOOM_CLIENT_ID", "ZOOM_CLIENT_SECRET", "ZOOM_SDK_KEY", "ZOOM_SDK_SECRET", "ZOOM_WEBHOOK_SECRET", "LIVE_INBOX_ENCRYPTION_KEY",
	} {
		t.Run(key, func(t *testing.T) {
			v := values()
			v[key] = "private-config-marker"
			if strings.HasSuffix(key, "APPROVED") {
				v[key] = "true"
			}
			_, err := Parse(func(k string) string { return v[k] })
			if err == nil {
				t.Fatal("incomplete live configuration accepted")
			}
			if strings.Contains(err.Error(), "private-config-marker") {
				t.Fatal("configuration secret disclosed")
			}
		})
	}
}
