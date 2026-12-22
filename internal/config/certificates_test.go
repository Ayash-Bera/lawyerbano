package config

import (
	"errors"
	"strings"
	"testing"
)

func certificateValues() map[string]string {
	return map[string]string{
		"CERTIFICATE_R2_ACCOUNT_ID": strings.Repeat("a", 32), "CERTIFICATE_R2_ACCESS_KEY_ID": "test-object-id", "CERTIFICATE_R2_SECRET_ACCESS_KEY": "test-object-secret", "CERTIFICATE_R2_BUCKET": "certificate-test",
		"CERTIFICATE_JOURNAL_ACCOUNT_ID": strings.Repeat("b", 32), "CERTIFICATE_JOURNAL_ACCESS_KEY_ID": "test-journal-id", "CERTIFICATE_JOURNAL_SECRET_ACCESS_KEY": "test-journal-secret", "CERTIFICATE_JOURNAL_BUCKET": "receipt-test", "CERTIFICATE_JOURNAL_KEY_ID": "test-key", "CERTIFICATE_JOURNAL_ENCRYPTION_KEY": strings.Repeat("cd", 32),
		"CERTIFICATE_RENDER_RUNTIME": "/fixture/docker", "CERTIFICATE_RENDER_SOCKET": "/fixture/docker.sock", "CERTIFICATE_RENDER_IMAGE": "sha256:" + strings.Repeat("1", 64), "CERTIFICATE_RENDER_MANIFEST_SHA256": strings.Repeat("2", 64), "CERTIFICATE_RENDER_SESSION_ID": "certificate-test",
		"CERTIFICATE_CONTENT_VERSION": "fixture-v1", "CERTIFICATE_OPERATOR": "TEST ONLY Operator", "CERTIFICATE_SIGNATORY": "TEST ONLY Signatory", "CERTIFICATE_ATTENDANCE_BASIS": "TEST ONLY participation wording", "CERTIFICATE_COMPLETION_CONVENTION": "approved_calendar_date", "CERTIFICATE_RETENTION_POLICY": "fixture-policy",
		"CERTIFICATE_RECORD_UNTIL": "2099-01-01T00:00:00Z", "CERTIFICATE_DOCUMENT_UNTIL": "2098-01-01T00:00:00Z", "CERTIFICATE_PUBLIC_UNTIL": "2098-01-01T00:00:00Z",
		"CERTIFICATE_FILES_ORIGIN": "https://files.example.test", "CERTIFICATE_PUBLIC_ORIGIN": "https://app.example.test",
	}
}

func parseCertificateFixture(values map[string]string) (Certificates, error) {
	return parseCertificates(func(k string) string { return values[k] }, Identity{Enabled: true, FrontendOrigin: "https://app.example.test"}, Payments{Configured: true}, Live{Configured: true}, []string{"https://app.example.test"})
}

func TestCertificateConfigurationClosedAndComplete(t *testing.T) {
	if c, e := parseCertificateFixture(nil); e != nil || c.Configured {
		t.Fatal(c, e)
	}
	positive := func() {
		t.Helper()
		c, e := parseCertificateFixture(certificateValues())
		if e != nil || !c.Configured || c.Approval.ImageID != c.Renderer.ImageID || c.Approval.ManifestSHA256 != c.Renderer.ManifestSHA256 {
			t.Fatal(c.Configured, e)
		}
	}
	positive()
	for key := range certificateValues() {
		t.Run("missing_"+key, func(t *testing.T) {
			v := certificateValues()
			delete(v, key)
			if _, e := parseCertificateFixture(v); !errors.Is(e, ErrCertificateConfiguration) {
				t.Fatal("partial configuration", e)
			}
		})
	}
	for name, change := range map[string]func(map[string]string){
		"release_flag":        func(v map[string]string) { v["CERTIFICATE_RELEASE_APPROVED"] = "true" },
		"unknown_release":     func(v map[string]string) { v["CERTIFICATE_RELEASE_APPROVED"] = "yes" },
		"same_app_host":       func(v map[string]string) { v["CERTIFICATE_FILES_ORIGIN"] = "https://app.example.test:8443" },
		"origin_query":        func(v map[string]string) { v["CERTIFICATE_FILES_ORIGIN"] += "?" },
		"origin_path":         func(v map[string]string) { v["CERTIFICATE_FILES_ORIGIN"] += "/" },
		"origin_alias":        func(v map[string]string) { v["CERTIFICATE_FILES_ORIGIN"] = "https://app.example.test." },
		"unbounded_retention": func(v map[string]string) { v["CERTIFICATE_PUBLIC_UNTIL"] = "2100-01-01T00:00:00Z" },
		"expired_policy":      func(v map[string]string) { v["CERTIFICATE_RECORD_UNTIL"] = "2000-01-01T00:00:00Z" },
		"bad_pin":             func(v map[string]string) { v["CERTIFICATE_RENDER_MANIFEST_SHA256"] = "latest" },
		"content_control":     func(v map[string]string) { v["CERTIFICATE_OPERATOR"] = "TEST\nONLY" },
		"bad_key":             func(v map[string]string) { v["CERTIFICATE_JOURNAL_ENCRYPTION_KEY"] = "private-marker" },
		"submicrosecond":      func(v map[string]string) { v["CERTIFICATE_DOCUMENT_UNTIL"] = "2098-01-01T00:00:00.000000001Z" },
	} {
		t.Run(name, func(t *testing.T) {
			v := certificateValues()
			change(v)
			_, e := parseCertificateFixture(v)
			if !errors.Is(e, ErrCertificateConfiguration) || strings.Contains(e.Error(), "private-marker") {
				t.Fatal(e)
			}
		})
	}
	positive()
}

func TestCertificateConfigurationRequiresCurrentSourceDependencies(t *testing.T) {
	for _, missing := range []string{"identity", "payments", "live"} {
		t.Run(missing, func(t *testing.T) {
			v := certificateValues()
			i, p, l := Identity{Enabled: true}, Payments{Configured: true}, Live{Configured: true}
			switch missing {
			case "identity":
				i.Enabled = false
			case "payments":
				p.Configured = false
			case "live":
				l.Configured = false
			}
			if _, e := parseCertificates(func(k string) string { return v[k] }, i, p, l, nil); !errors.Is(e, ErrCertificateConfiguration) {
				t.Fatal(e)
			}
		})
	}
}

func TestCentralConfigReadsCertificateSettings(t *testing.T) {
	v := values()
	v["CERTIFICATE_OPERATOR"] = "TEST ONLY partial"
	if _, e := Parse(func(k string) string { return v[k] }); !errors.Is(e, ErrCertificateConfiguration) {
		t.Fatal("central parser ignored certificates", e)
	}
	delete(v, "CERTIFICATE_OPERATOR")
	if c, e := Parse(func(k string) string { return v[k] }); e != nil || c.Certificates.Configured {
		t.Fatal(e)
	}
}

func TestCertificateReleaseRequiresCompleteRecoveryInput(t *testing.T) {
	for _, release := range []string{"", "false", "true", "TRUE", "yes"} {
		for _, configured := range []bool{false, true} {
			for _, recoveryFile := range []string{"", "/private/recovery.json"} {
				v := map[string]string{}
				if configured {
					v = certificateValues()
				}
				v["CERTIFICATE_RELEASE_APPROVED"], v["CERTIFICATE_RECOVERY_CONFIG"] = release, recoveryFile
				c, err := parseCertificateFixture(v)
				valid := (release == "" || release == "false" || release == "true") &&
					(configured || recoveryFile == "") && (release != "true" || configured && recoveryFile != "")
				if (err == nil) != valid || err == nil && c.ReleaseApproved != (release == "true") {
					t.Fatal("release configuration boundary", release, configured, recoveryFile != "", err)
				}
			}
		}
	}
}
