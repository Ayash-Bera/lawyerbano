package config

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestAnnouncementProviderGroup(t *testing.T) {
	m := map[string]string{}
	get := func(k string) string { return m[k] }
	if c, err := parseAnnouncements(get, Identity{}, Payments{}); err != nil || c.Enabled {
		t.Fatal("unset group blocked boot")
	}
	m = map[string]string{"ANNOUNCEMENTS_EMAIL_APP_ID": uuid.NewString(), "ANNOUNCEMENTS_EMAIL_API_KEY": "private-fixture-key", "ANNOUNCEMENTS_PUSH_APP_ID": uuid.NewString(), "ANNOUNCEMENTS_PUSH_API_KEY": "private-fixture-key"}
	for _, key := range []string{"ANNOUNCEMENTS_EMAIL_APP_ID", "ANNOUNCEMENTS_EMAIL_API_KEY", "ANNOUNCEMENTS_PUSH_APP_ID", "ANNOUNCEMENTS_PUSH_API_KEY"} {
		old := m[key]
		delete(m, key)
		if _, err := parseAnnouncements(get, Identity{Enabled: true}, Payments{Configured: true}); err == nil || strings.Contains(err.Error(), "private-fixture") {
			t.Fatal("partial group accepted or disclosed")
		}
		m[key] = old
	}
	for _, release := range []string{"", "false", "true", "TRUE"} {
		m["ANNOUNCEMENTS_DELIVERY_RELEASE_APPROVED"] = release
		c, err := parseAnnouncements(get, Identity{Enabled: true}, Payments{Configured: true})
		if (err != nil) != (release == "TRUE") || c.Enabled != (release == "true") {
			t.Fatal("release gate changed")
		}
	}
	m["ANNOUNCEMENTS_DELIVERY_RELEASE_APPROVED"] = "true"
	if _, err := parseAnnouncements(get, Identity{}, Payments{Configured: true}); err == nil {
		t.Fatal("missing identity accepted")
	}
	if _, err := parseAnnouncements(get, Identity{Enabled: true}, Payments{}); err == nil {
		t.Fatal("missing purchase history accepted")
	}
	if c, err := parseAnnouncements(get, Identity{Enabled: true}, Payments{}, Cashfree{Configured: true}); err != nil || !c.Enabled {
		t.Fatal("assessment purchase history", c, err)
	}
}

func TestAnnouncementPartialGroupFailsProductionParse(t *testing.T) {
	m := values()
	m["APP_ENV"] = "production"
	m["ALLOWED_ORIGINS"] = "https://example.test"
	m["DATABASE_URL"] = "postgres://runtime.abcdefghijklmnopqrst:fixture@aws-0-ap-south-1.pooler.supabase.com:6543/postgres?sslmode=verify-full"
	m["MIGRATION_DATABASE_URL"] = "postgres://owner.abcdefghijklmnopqrst:fixture@aws-0-ap-south-1.pooler.supabase.com:5432/postgres?sslmode=verify-full"
	if c, err := Parse(func(k string) string { return m[k] }); err != nil || c.Announcements.Enabled {
		t.Fatal("unset production group refused")
	}
	m["ANNOUNCEMENTS_EMAIL_API_KEY"] = "private-fixture-key"
	if _, err := Parse(func(k string) string { return m[k] }); err == nil || !strings.Contains(err.Error(), "announcement delivery requires") || strings.Contains(err.Error(), "private-fixture") {
		t.Fatal("partial production group accepted or disclosed")
	}
}
