package config

import "testing"

func TestDiscoveryReleaseRequiresDependencies(t *testing.T) {
	for _, flag := range []string{"true", "TRUE", "yes"} {
		v := values()
		v["MEDIA_DISCOVERY_PLAN_RELEASE_APPROVED"] = flag
		if _, err := Parse(func(k string) string { return v[k] }); err == nil {
			t.Fatal("discovery release accepted without exact configured dependencies", flag)
		}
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
				return tc.flag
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
