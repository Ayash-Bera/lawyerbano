package config

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Media struct {
	DiscoveryPlanning            bool
	Environment, StreamAccountID string
}

func parseMedia(get func(string) string, environment string, live Live) (Media, error) {
	c := Media{Environment: environment, StreamAccountID: get("STREAM_ACCOUNT_ID")}
	flag := get("MEDIA_DISCOVERY_PLAN_RELEASE_APPROVED")
	invalid := errors.New("recording discovery planning requires an exact environment, Stream account and configured live webhook dependencies")
	if flag != "" && flag != "false" && flag != "true" {
		return Media{}, invalid
	}
	c.DiscoveryPlanning = flag == "true"
	if c.StreamAccountID != "" && (len(c.StreamAccountID) > 256 || !utf8.ValidString(c.StreamAccountID) || strings.TrimSpace(c.StreamAccountID) != c.StreamAccountID || strings.IndexFunc(c.StreamAccountID, unicode.IsControl) >= 0) {
		return Media{}, invalid
	}
	if c.DiscoveryPlanning && (c.StreamAccountID == "" || !live.Configured || !live.Webhooks || (environment != "development" && environment != "test" && environment != "production")) {
		return Media{}, invalid
	}
	return c, nil
}
