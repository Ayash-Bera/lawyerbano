package config

import (
	"errors"
	"strings"
	"unicode"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/google/uuid"
)

type Announcements struct {
	Enabled  bool
	Provider announcements.ProviderConfig
}

func parseAnnouncements(get func(string) string, identity Identity, payments Payments, assessment ...Cashfree) (Announcements, error) {
	c := Announcements{Provider: announcements.ProviderConfig{
		EmailAppID: get("ANNOUNCEMENTS_EMAIL_APP_ID"), EmailAPIKey: get("ANNOUNCEMENTS_EMAIL_API_KEY"),
		PushAppID: get("ANNOUNCEMENTS_PUSH_APP_ID"), PushAPIKey: get("ANNOUNCEMENTS_PUSH_API_KEY"),
	}}
	release := get("ANNOUNCEMENTS_DELIVERY_RELEASE_APPROVED")
	values := []string{c.Provider.EmailAppID, c.Provider.EmailAPIKey, c.Provider.PushAppID, c.Provider.PushAPIKey}
	any := false
	for _, v := range values {
		any = any || v != ""
	}
	if !any && (release == "" || release == "false") {
		return c, nil
	}
	invalid := errors.New("announcement delivery requires complete email, web push, identity, purchase history and release settings")
	for _, v := range values {
		if v == "" || len(v) > 4096 || strings.TrimSpace(v) != v || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return Announcements{}, invalid
		}
	}
	for _, id := range []string{c.Provider.EmailAppID, c.Provider.PushAppID} {
		parsed, err := uuid.Parse(id)
		if err != nil || parsed == uuid.Nil || parsed.String() != id {
			return Announcements{}, invalid
		}
	}
	assessmentConfigured := len(assessment) == 1 && assessment[0].Configured
	if !identity.Enabled || (!payments.Configured && !assessmentConfigured) || release != "" && release != "false" && release != "true" {
		return Announcements{}, invalid
	}
	c.Enabled = release == "true"
	return c, nil
}
