package config

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

const recoverySourceURL = "postgres://runtime:local-only@127.0.0.1:5432/source?sslmode=disable"

func certificateRecoveryFixture() CertificateRecovery {
	binding := recovery.Binding{Environment: "test", Lineage: "11111111-1111-4111-8111-111111111111"}
	target := "drill-22222222-2222-4222-8222-222222222222"
	pub := ed25519.PublicKey(bytes.Repeat([]byte{7}, 32))
	return CertificateRecovery{Version: 1, TargetDatabaseURL: "postgres://runtime:local-only@127.0.0.1:5432/" + target + "?sslmode=disable",
		Storage: CertificateRecoveryStorage{AccountID: strings.Repeat("a", 32), AccessKeyID: "fixture", SecretAccessKey: "private-marker", Bucket: "fixture-recovery"}, Binding: binding,
		EncryptionKeyID: "encryption", EncryptionKey: bytes.Repeat([]byte{8}, 32), SigningKeyID: "signing", SigningPublicKey: pub, ControlPublicKeys: map[string]ed25519.PublicKey{"signing": pub},
		Restore: recovery.RestoreContract{Version: 1, Binding: binding, Target: target, Phase: "restored_held", Hold: recovery.Head{Generation: 1, Digest: strings.Repeat("a", 64)}, Ledgers: make([]recovery.RestoreLedgerSnapshot, 4), Quarantine: []recovery.QuarantinedRecord{}}}
}

func TestCertificateRecoveryPrivateCanonicalFile(t *testing.T) {
	c := certificateRecoveryFixture()
	body, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "recovery.json")
	write := func(b []byte, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	positive := func() {
		t.Helper()
		write(body, 0600)
		got, err := loadCertificateRecovery(path, "test", recoverySourceURL)
		if err != nil || got == nil || got.Restore.Target != c.Restore.Target {
			t.Fatal("valid private input rejected", err)
		}
	}
	positive()
	for name, b := range map[string][]byte{"whitespace": append(bytes.Clone(body), '\n'), "unknown": bytes.Replace(body, []byte(`"version":1`), []byte(`"unknown":1,"version":1`), 1), "duplicate": bytes.Replace(body, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1), "oversize": bytes.Repeat([]byte("x"), maxCertificateRecoveryConfigBytes+1), "empty": {}} {
		t.Run(name, func(t *testing.T) {
			write(b, 0600)
			_, err := loadCertificateRecovery(path, "test", recoverySourceURL)
			if !errors.Is(err, ErrCertificateRecoveryConfiguration) || strings.Contains(err.Error(), "private-marker") {
				t.Fatal("unsafe input accepted")
			}
		})
	}
	write(body, 0644)
	if _, err = loadCertificateRecovery(path, "test", recoverySourceURL); err == nil {
		t.Fatal("public file accepted")
	}
	positive()
	link := filepath.Join(t.TempDir(), "link.json")
	if err = os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{link, "relative.json", filepath.Dir(path), path + ".missing"} {
		if _, err = loadCertificateRecovery(name, "test", recoverySourceURL); err == nil {
			t.Fatal("unsafe path accepted")
		}
	}
	if got, err := loadCertificateRecovery("", "test", recoverySourceURL); got != nil || err != nil {
		t.Fatal("unset group did not remain held")
	}
}

func TestCertificateRecoveryRejectsPartialAndWrongTarget(t *testing.T) {
	for name, change := range map[string]func(*CertificateRecovery){
		"version": func(c *CertificateRecovery) { c.Version = 2 },
		"binding": func(c *CertificateRecovery) { c.Restore.Binding.Lineage = "" },
		"target":  func(c *CertificateRecovery) { c.TargetDatabaseURL = recoverySourceURL },
		"remote_development": func(c *CertificateRecovery) {
			c.TargetDatabaseURL = strings.Replace(c.TargetDatabaseURL, "127.0.0.1", "example.test", 1)
		},
		"missing_ledger": func(c *CertificateRecovery) { c.Restore.Ledgers = c.Restore.Ledgers[:3] },
		"hold":           func(c *CertificateRecovery) { c.Restore.Hold.Digest = "" },
		"key":            func(c *CertificateRecovery) { c.EncryptionKey = nil },
		"public_key":     func(c *CertificateRecovery) { c.SigningPublicKey = bytes.Repeat([]byte{9}, 32) },
		"storage":        func(c *CertificateRecovery) { c.Storage.Bucket = "" },
	} {
		t.Run(name, func(t *testing.T) {
			c := certificateRecoveryFixture()
			change(&c)
			if c.Validate("test", recoverySourceURL) == nil {
				t.Fatal("partial or foreign input accepted")
			}
		})
	}
	c := certificateRecoveryFixture()
	if c.Validate("test", c.TargetDatabaseURL) == nil {
		t.Fatal("source reused as drill target")
	}
	if c.Validate("production", recoverySourceURL) == nil {
		t.Fatal("production connection checks bypassed")
	}
}

func TestCentralCertificateRecoveryConfiguration(t *testing.T) {
	v := values()
	groups := []map[string]string{certificateValues(), liveValues(), {
		"AUTH0_ISSUER": "https://example.auth0.com/", "AUTH0_CLIENT_ID": "fixture-client", "AUTH0_CLIENT_SECRET": "fixture-secret", "AUTH0_AUDIENCE": "https://api.example.test", "AUTH0_CALLBACK_URL": "http://127.0.0.1:8080/auth/callback", "AUTH_FRONTEND_ORIGIN": v["ALLOWED_ORIGINS"],
		"AUTH_TOKEN_KEY": strings.Repeat("12", 32), "AUTH_IDENTITY_RELEASE_APPROVED": "true", "AUTH0_MANAGEMENT_CLIENT_ID": "fixture-management", "AUTH0_MANAGEMENT_CLIENT_SECRET": "fixture-management-secret", "AUTH0_MANAGEMENT_AUDIENCE": "https://canonical.auth0.com/api/v2/",
		"RECOVERY_R2_ACCOUNT_ID": strings.Repeat("a", 32), "RECOVERY_R2_ACCESS_KEY_ID": "fixture-access", "RECOVERY_R2_SECRET_ACCESS_KEY": "fixture-secret", "RECOVERY_R2_BUCKET": "fixture-recovery", "RECOVERY_KEY_ID": "fixture-key", "RECOVERY_ENCRYPTION_KEY": strings.Repeat("34", 32),
		"RAZORPAY_KEY_ID": "rzp_test_fixture", "RAZORPAY_KEY_SECRET": "fixture-secret", "RAZORPAY_ACCOUNT_ID": "acc_fixture", "RAZORPAY_MODE": "test", "RAZORPAY_WEBHOOK_SECRETS": "fixture-secret", "RAZORPAY_MAX_ORDER_PAISE": "1000000",
		"CERTIFICATE_RELEASE_APPROVED": "true",
	}}
	for _, group := range groups {
		for key, value := range group {
			v[key] = value
		}
	}
	path := filepath.Join(t.TempDir(), "certificate-recovery.json")
	body, err := json.Marshal(certificateRecoveryFixture())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	v["CERTIFICATE_RECOVERY_CONFIG"] = path
	reads := map[string]int{}
	c, err := Parse(func(key string) string { reads[key]++; return v[key] })
	if err != nil || !c.Certificates.ReleaseApproved || c.Certificates.Recovery == nil {
		t.Fatal("central release input", err)
	}
	for key, count := range reads {
		if count != 1 {
			t.Fatal("configuration reread", key)
		}
	}
	encoded, err := json.Marshal(c.Certificates)
	if err != nil || strings.Contains(string(encoded), path) || strings.Contains(string(encoded), "private-marker") {
		t.Fatal("private recovery input exposed")
	}
	if err = os.WriteFile(path, append(body, '\n'), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = Parse(func(key string) string { return v[key] }); !errors.Is(err, ErrCertificateRecoveryConfiguration) {
		t.Fatal("malformed central input accepted", err)
	}
}
