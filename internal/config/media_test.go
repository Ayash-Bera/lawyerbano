package config

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"testing"
)

func TestDiscoveryReleaseRequiresDependencies(t *testing.T) {
	for _, flag := range []string{"true", "TRUE", "yes"} {
		v := values()
		v["MEDIA_DISCOVERY_PLAN_RELEASE_APPROVED"] = flag
		if _, err := Parse(func(k string) string { return v[k] }); err == nil {
			t.Fatal("discovery release accepted without exact configured dependencies", flag)
		}
	}
}

func TestPlaybackConfiguration(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	private := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	valid := map[string]string{
		"STREAM_ACCOUNT_ID": "test-account", "MEDIA_PLAYBACK_RELEASE_APPROVED": "true",
		"STREAM_CUSTOMER_ORIGIN": "https://customer-test.cloudflarestream.com", "STREAM_SIGNING_KEY_ID": "test-key",
		"STREAM_SIGNING_PRIVATE_KEY": base64.StdEncoding.EncodeToString(private), "STREAM_READ_API_TOKEN": "test-read-token",
	}
	deps := Live{Configured: true, Webhooks: true}
	for _, omitted := range []string{"", "STREAM_ACCOUNT_ID", "STREAM_CUSTOMER_ORIGIN", "STREAM_SIGNING_KEY_ID", "STREAM_SIGNING_PRIVATE_KEY", "STREAM_READ_API_TOKEN"} {
		t.Run("missing_"+omitted, func(t *testing.T) {
			get := func(k string) string {
				if k == omitted {
					return ""
				}
				return valid[k]
			}
			got, err := parseMedia(get, "test", deps)
			if omitted == "" {
				if err != nil || !got.Playback || got.DiscoveryPlanning {
					t.Fatal("complete playback group refused")
				}
			} else if err == nil {
				t.Fatal("partial playback group accepted", omitted)
			}
		})
	}
	for _, flag := range []string{"", "false"} {
		got, err := parseMedia(func(k string) string {
			if k == "MEDIA_PLAYBACK_RELEASE_APPROVED" {
				return flag
			}
			return valid[k]
		}, "test", deps)
		if err != nil || got.Playback {
			t.Fatal("credentials activated playback without approval")
		}
	}
	for key, value := range map[string]string{"MEDIA_PLAYBACK_RELEASE_APPROVED": "TRUE", "STREAM_SIGNING_PRIVATE_KEY": "garbage", "STREAM_CUSTOMER_ORIGIN": "https://public.example.test", "STREAM_READ_API_TOKEN": " token "} {
		if _, err := parseMedia(func(k string) string {
			if k == key {
				return value
			}
			return valid[k]
		}, "test", deps); err == nil {
			t.Fatal("malformed playback configuration accepted", key)
		}
	}
	if _, err := parseMedia(func(k string) string { return valid[k] }, "test", Live{}); err == nil {
		t.Fatal("playback without live dependencies")
	}
}

func TestDiscoveryPlanningConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name, flag, account, environment    string
		configured, webhook, valid, enabled bool
	}{
		{"default", "", "", "test", false, false, true, false},
		{"held", "false", "stream-test", "production", true, true, true, false},
		{"planning only", "true", "stream-test", "test", true, true, true, true},
		{"missing account", "true", "", "test", true, true, false, false},
		{"missing intake", "true", "stream-test", "test", true, false, false, false},
		{"missing dependencies", "true", "stream-test", "test", false, true, false, false},
		{"invalid environment", "true", "stream-test", "", true, true, false, false},
		{"padded account", "true", " stream-test", "test", true, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := map[string]int{}
			get := func(k string) string {
				calls[k]++
				if k == "STREAM_ACCOUNT_ID" {
					return tc.account
				}
				if k == "MEDIA_DISCOVERY_PLAN_RELEASE_APPROVED" {
					return tc.flag
				}
				return ""
			}
			live := Live{Configured: tc.configured, Webhooks: tc.webhook}
			got, err := parseMedia(get, tc.environment, live)
			if (err == nil) != tc.valid || got.DiscoveryPlanning != tc.enabled || live.Scheduling || live.Joining {
				t.Fatal(got, err)
			}
			for _, count := range calls {
				if count != 1 {
					t.Fatal("configuration read repeatedly")
				}
			}
		})
	}
}
