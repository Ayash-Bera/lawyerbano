package config

import (
	"encoding/base64"
	"maps"
	"strconv"
	"strings"
	"testing"
)

func attachmentProviderValues(t *testing.T, razorpay, cashfree bool) map[string]string {
	t.Helper()
	v := values()
	maps.Copy(v, attachmentValues(t))
	maps.Copy(v, map[string]string{
		"APP_ENV": "production", "ALLOWED_ORIGINS": "https://bundles.example.test",
		"DATABASE_URL":           "postgres://runtime.abcdefghijklmnopqrst:fixture@aws-0-ap-south-1.pooler.supabase.com:6543/postgres?sslmode=verify-full",
		"MIGRATION_DATABASE_URL": "postgres://owner.abcdefghijklmnopqrst:fixture@aws-0-ap-south-1.pooler.supabase.com:5432/postgres?sslmode=verify-full",
		"AUTH0_ISSUER":           "https://fixture.auth0.com/", "AUTH0_CLIENT_ID": "fixture-client", "AUTH0_CLIENT_SECRET": "fixture-secret", "AUTH0_AUDIENCE": "https://api.example.test",
		"AUTH0_CALLBACK_URL": "https://api.example.test/auth/callback", "AUTH_FRONTEND_ORIGIN": "https://bundles.example.test",
		"AUTH_TOKEN_KEY": strings.Repeat("12", 32), "AUTH_IDENTITY_RELEASE_APPROVED": "true",
		"AUTH0_MANAGEMENT_CLIENT_ID": "fixture-management", "AUTH0_MANAGEMENT_CLIENT_SECRET": "fixture-secret", "AUTH0_MANAGEMENT_AUDIENCE": "https://fixture.auth0.com/api/v2/",
		"RECOVERY_R2_ACCOUNT_ID": strings.Repeat("a", 32), "RECOVERY_R2_ACCESS_KEY_ID": "fixture-access", "RECOVERY_R2_SECRET_ACCESS_KEY": "fixture-secret", "RECOVERY_R2_BUCKET": "fixture-recovery", "RECOVERY_KEY_ID": "fixture-key", "RECOVERY_ENCRYPTION_KEY": strings.Repeat("34", 32),
		"ATTACHMENTS_GRANT_KEY": base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))), "ATTACHMENTS_FILES_ORIGIN": "https://files.example.test", "ATTACHMENTS_GRANT_TTL": "1m", "ATTACHMENTS_TRANSFER_TIMEOUT": "20s",
	})
	if razorpay {
		maps.Copy(v, map[string]string{"RAZORPAY_KEY_ID": "rzp_test_fixture", "RAZORPAY_KEY_SECRET": "fixture-secret", "RAZORPAY_ACCOUNT_ID": "acc_fixture", "RAZORPAY_MODE": "test", "RAZORPAY_WEBHOOK_SECRETS": "fixture-secret", "RAZORPAY_MAX_ORDER_PAISE": "39900"})
	}
	if cashfree {
		maps.Copy(v, map[string]string{"CASHFREE_CLIENT_ID": "fixture-client", "CASHFREE_CLIENT_SECRET": "fixture-secret", "CASHFREE_MERCHANT_ID": "fixture", "CASHFREE_ENVIRONMENT": "production", "CASHFREE_API_VERSION": "2026-01-01", "CASHFREE_RETURN_URL": "https://bundles.example.test/assessments/checkout/{local_order_id}", "CASHFREE_MAX_ORDER_PAISE": "39900"})
	}
	return v
}

func TestAttachmentProviderConfiguration(t *testing.T) {
	for _, provider := range []struct {
		name               string
		razorpay, cashfree bool
	}{
		{"cashfree", false, true}, {"razorpay", true, false}, {"mixed", true, true},
	} {
		for _, release := range []struct {
			name                           string
			payment, processing, downloads bool
		}{
			{"held", false, false, false}, {"payment_only", true, false, false},
			{"downloads_existing_purchases", false, false, true}, {"processing_only", false, true, false}, {"released", true, true, true},
		} {
			t.Run(provider.name+"/"+release.name, func(t *testing.T) {
				v := attachmentProviderValues(t, provider.razorpay, provider.cashfree)
				if provider.razorpay {
					v["PAYMENTS_RELEASE_APPROVED"] = strconv.FormatBool(release.payment)
				}
				if provider.cashfree {
					v["CASHFREE_RELEASE_APPROVED"] = strconv.FormatBool(release.payment)
				}
				v["ATTACHMENTS_PROCESSING_RELEASE_APPROVED"] = strconv.FormatBool(release.processing)
				v["ATTACHMENTS_DOWNLOAD_RELEASE_APPROVED"] = strconv.FormatBool(release.downloads)
				reads := map[string]int{}
				c, err := Parse(func(key string) string { reads[key]++; return v[key] })
				if err != nil {
					t.Fatal("complete provider attachment configuration rejected", err)
				}
				if !c.Identity.Enabled || !c.Attachments.Configured || c.Attachments.Enabled != release.processing || c.Attachments.Options.DownloadsEnabled != release.downloads {
					t.Fatal("attachment release gates changed")
				}
				if c.Payments.Configured != provider.razorpay || c.Payments.Enabled != (provider.razorpay && release.payment) || c.Cashfree.Configured != provider.cashfree || c.Cashfree.Enabled != (provider.cashfree && release.payment) || c.Cashfree.Provider.Enabled != c.Cashfree.Enabled {
					t.Fatal("provider configuration or release changed")
				}
				if c.Attachments.Options.ScanPolicy.ParserPolicyVersion != "text-prose-v3" || strings.Join(c.Attachments.Options.ScanPolicy.Formats, ",") != "text/plain" {
					t.Fatal("scanner policy changed")
				}
				for key, count := range reads {
					if count != 1 {
						t.Fatal("configuration read more than once", key, count)
					}
				}
			})
		}
	}
}

func TestAttachmentCashfreeConfigurationRejectsMissingDependencies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(map[string]string)
	}{
		{"no provider", func(v map[string]string) {
			for key := range v {
				if strings.HasPrefix(key, "CASHFREE_") {
					delete(v, key)
				}
			}
		}},
		{"partial cashfree", func(v map[string]string) { delete(v, "CASHFREE_CLIENT_SECRET") }},
		{"partial razorpay alongside cashfree", func(v map[string]string) { v["RAZORPAY_KEY_ID"] = "rzp_test_fixture" }},
		{"identity held", func(v map[string]string) { v["AUTH_IDENTITY_RELEASE_APPROVED"] = "false" }},
		{"missing recovery", func(v map[string]string) { delete(v, "RECOVERY_ENCRYPTION_KEY") }},
		{"missing private storage", func(v map[string]string) { delete(v, "ATTACHMENTS_R2_SECRET_ACCESS_KEY") }},
		{"shared storage credential", func(v map[string]string) { v["ATTACHMENTS_UPLOAD_ACCESS_KEY_ID"] = v["ATTACHMENTS_R2_ACCESS_KEY_ID"] }},
		{"public scanner", func(v map[string]string) {
			v["ATTACHMENTS_SCANNER_NETWORK"], v["ATTACHMENTS_SCANNER_ADDRESS"] = "tcp", "8.8.8.8:3310"
		}},
		{"pdf format", func(v map[string]string) { v["ATTACHMENTS_SCAN_FORMATS"] = "application/pdf" }},
		{"zip format", func(v map[string]string) { v["ATTACHMENTS_SCAN_FORMATS"] = "application/zip" }},
		{"partial download", func(v map[string]string) { delete(v, "ATTACHMENTS_GRANT_TTL") }},
		{"invalid download release", func(v map[string]string) { v["ATTACHMENTS_DOWNLOAD_RELEASE_APPROVED"] = "yes" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := attachmentProviderValues(t, false, true)
			tc.change(v)
			_, err := Parse(func(key string) string { return v[key] })
			if err == nil {
				t.Fatal("unsafe attachment configuration accepted")
			}
			if strings.Contains(err.Error(), "fixture-secret") || strings.Contains(err.Error(), "private-secret") {
				t.Fatal("configuration error disclosed credentials")
			}
		})
	}
}
