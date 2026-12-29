package config

import (
	"encoding/base64"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/media"
)

type Media struct {
	DiscoveryPlanning            bool
	Environment, StreamAccountID string
	Playback                     bool
	Signing                      media.StreamSigningConfig
	ReadToken                    string `json:"-"`
}

func parseMedia(get func(string) string, environment string, live Live) (Media, error) {
	c := Media{Environment: environment, StreamAccountID: get("STREAM_ACCOUNT_ID")}
	flag := get("MEDIA_DISCOVERY_PLAN_RELEASE_APPROVED")
	playback := get("MEDIA_PLAYBACK_RELEASE_APPROVED")
	origin := get("STREAM_CUSTOMER_ORIGIN")
	keyID := get("STREAM_SIGNING_KEY_ID")
	key := get("STREAM_SIGNING_PRIVATE_KEY")
	c.ReadToken = get("STREAM_READ_API_TOKEN")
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
	if playback != "" && playback != "false" && playback != "true" {
		return Media{}, errors.New("invalid recording playback release approval")
	}
	if playback == "true" || origin != "" || keyID != "" || key != "" || c.ReadToken != "" {
		invalid := errors.New("recording playback requires complete signing and read configuration with live dependencies")
		if origin == "" || keyID == "" || key == "" || c.ReadToken == "" || c.StreamAccountID == "" || !live.Configured || !live.Webhooks ||
			(environment != "development" && environment != "test" && environment != "production") || len(key) > 48<<10 || strings.TrimSpace(c.ReadToken) != c.ReadToken {
			return Media{}, invalid
		}
		private, err := base64.StdEncoding.Strict().DecodeString(key)
		if err != nil || base64.StdEncoding.EncodeToString(private) != key {
			return Media{}, invalid
		}
		c.Signing = media.StreamSigningConfig{AccountID: c.StreamAccountID, Environment: environment, CustomerOrigin: origin, KeyID: keyID, PrivateKeyPEM: private}
		if _, err = media.NewStreamPlaybackSigner(c.Signing, time.Now); err != nil {
			return Media{}, invalid
		}
		if _, err = media.NewStream(media.StreamConfig{AccountID: c.StreamAccountID, Environment: environment, SourceOrigin: origin, APIToken: c.ReadToken}, nil, time.Now); err != nil {
			return Media{}, invalid
		}
	}
	c.Playback = playback == "true"
	return c, nil
}
