package main

import (
	"bytes"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
)

func TestPasswordChangeServerConstruction(t *testing.T) {
	if h, err := newPasswordChangeReceiver(config.Config{}, nil); err != nil || h != nil {
		t.Fatal("unconfigured receiver must remain absent")
	}
	cfg := config.Config{Identity: config.Identity{Enabled: true, Issuer: "https://identity.example/"}, PasswordChange: config.PasswordChange{Enabled: true, Tenant: "tenant-test", ConnectionID: "con_test", Deployment: "password-changed-1", Keys: map[string][]byte{"current": bytes.Repeat([]byte{7}, 32)}}}
	if _, err := newPasswordChangeReceiver(cfg, nil); err == nil {
		t.Fatal("nil durable repository accepted")
	}
	if h, err := newPasswordChangeReceiver(cfg, &db.IdentityStore{}); err != nil || h == nil {
		t.Fatal("concrete identity sink could not be composed")
	}
	cfg.Identity.Enabled = false
	if _, err := newPasswordChangeReceiver(cfg, &db.IdentityStore{}); err == nil {
		t.Fatal("disabled identity accepted")
	}
	cfg.Identity.Enabled, cfg.Identity.Issuer = true, "http://foreign.example/"
	if _, err := newPasswordChangeReceiver(cfg, &db.IdentityStore{}); err == nil {
		t.Fatal("invalid configured identity issuer accepted")
	}
}
