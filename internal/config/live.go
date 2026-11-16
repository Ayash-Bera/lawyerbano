package config

import (
	"encoding/hex"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

type Live struct {
	Configured, Scheduling, Joining, Webhooks bool
	Provider                                  live.ZoomConfig `json:"-"`
	SDKKey                                    string
	SDKSecret                                 string `json:"-"`
	WebhookSecret                             string `json:"-"`
	InboxEncryptionKey                        []byte `json:"-"`
}

func parseLive(get func(string) string, managed Identity, payments Payments) (Live, error) {
	c := Live{
		Provider: live.ZoomConfig{AccountID: get("ZOOM_ACCOUNT_ID"), ClientID: get("ZOOM_CLIENT_ID"), ClientSecret: get("ZOOM_CLIENT_SECRET")},
		SDKKey:   get("ZOOM_SDK_KEY"), SDKSecret: get("ZOOM_SDK_SECRET"), WebhookSecret: get("ZOOM_WEBHOOK_SECRET"),
	}
	inboxKey := get("LIVE_INBOX_ENCRYPTION_KEY")
	invalid := errors.New("live classes require complete provider, encrypted inbox, managed identity and explicit release settings")
	for key, target := range map[string]*bool{
		"LIVE_SCHEDULE_RELEASE_APPROVED": &c.Scheduling,
		"LIVE_JOIN_RELEASE_APPROVED":     &c.Joining,
		"LIVE_WEBHOOK_RELEASE_APPROVED":  &c.Webhooks,
	} {
		v := get(key)
		if v != "" && v != "false" && v != "true" {
			return Live{}, invalid
		}
		*target = v == "true"
	}
	values := []string{c.Provider.AccountID, c.Provider.ClientID, c.Provider.ClientSecret, c.SDKKey, c.SDKSecret, c.WebhookSecret, inboxKey}
	any := c.Scheduling || c.Joining || c.Webhooks
	for _, v := range values {
		any = any || v != ""
	}
	if !any {
		return c, nil
	}
	for _, v := range values {
		if v == "" || len(v) > 4096 || !utf8.ValidString(v) || strings.TrimSpace(v) != v || strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return Live{}, invalid
		}
	}
	if !managed.Enabled || !payments.Configured ||
		((c.Scheduling || c.Joining) && (!payments.Enabled || !c.Webhooks)) || (c.Joining && !c.Scheduling) {
		return Live{}, invalid
	}
	var err error
	c.InboxEncryptionKey, err = hex.DecodeString(inboxKey)
	if err != nil || len(c.InboxEncryptionKey) != 32 {
		return Live{}, invalid
	}
	if _, err = identity.NewTokenCipher(c.InboxEncryptionKey); err != nil {
		return Live{}, invalid
	}
	if _, err = live.NewZoom(c.Provider, nil); err != nil {
		return Live{}, invalid
	}
	if _, err = live.NewSDKSigner(c.SDKKey, c.SDKSecret); err != nil {
		return Live{}, invalid
	}
	if _, err = live.NewWebhookVerifier(c.WebhookSecret, c.Provider.AccountID); err != nil {
		return Live{}, invalid
	}
	c.Configured = true
	return c, nil
}
