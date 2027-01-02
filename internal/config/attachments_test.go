package config

import (
	"encoding/base64"
	"encoding/json"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAttachmentConfigurationRefusesIncomplete(t *testing.T) {
	for name, extra := range map[string]map[string]string{
		"unknown flag":                  {"ATTACHMENTS_PROCESSING_RELEASE_APPROVED": "yes"},
		"missing dependencies":          {"ATTACHMENTS_PROCESSING_RELEASE_APPROVED": "true"},
		"partial disabled settings":     {"ATTACHMENTS_R2_ACCOUNT_ID": "partial"},
		"secret without infrastructure": {"ATTACHMENTS_R2_SECRET_ACCESS_KEY": "sensitive-marker"},
	} {
		t.Run(name, func(t *testing.T) {
			v := values()
			for key, value := range extra {
				v[key] = value
			}
			_, err := Parse(func(key string) string { return v[key] })
			if err == nil {
				t.Fatal("incomplete attachment configuration accepted")
			}
			if strings.Contains(err.Error(), "sensitive-marker") {
				t.Fatal("attachment credential disclosed")
			}
		})
	}
}

func TestManagedAttachmentConfigurationIsSeparateFromRuntimeProof(t *testing.T) {
	v := attachmentValues(t)
	c := attachments.ManagedConfig{Clamd: "/usr/sbin/clamd", Sigtool: "/usr/bin/sigtool", QPDF: "/usr/bin/qpdf", Limiter: "/usr/bin/prlimit", DatabaseDirectory: "/database", SpoolDirectory: "/tmp/private", RuntimeFiles: map[string]string{}, Databases: map[string]string{}}
	for _, p := range []string{c.Clamd, c.Sigtool, c.QPDF, c.Limiter} {
		c.RuntimeFiles[p] = strings.Repeat("a", 64)
	}
	for _, name := range []string{"main.cvd", "daily.cld", "bytecode.cvd"} {
		c.Databases[name] = strings.Repeat("b", 64)
	}
	path := filepath.Join(t.TempDir(), "managed.json")
	body, _ := json.Marshal(c)
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	o := attachments.ScannerOptions{Network: "managed", Address: path, ParserPolicyVersion: attachments.ResourceParserVersion, Timeout: 20 * time.Second, MaxSignatureAge: 72 * time.Hour, MaxBytes: 64 << 20}
	o.ConfigVersion = attachments.ManagedPolicyVersion(o)
	for k, value := range map[string]string{"SCANNER_NETWORK": "managed", "SCANNER_ADDRESS": path, "SCANNER_CONFIG_VERSION": o.ConfigVersion, "PARSER_POLICY_VERSION": attachments.ResourceParserVersion, "SCANNER_TIMEOUT": "20s", "SCANNER_MAX_BYTES": "67108864", "MAX_SIGNATURE_AGE": "72h", "SCAN_FORMATS": "text/plain,application/pdf,application/zip"} {
		v["ATTACHMENTS_"+k] = value
	}
	parsed, err := parseAttachments(func(k string) string { return v[k] }, Payments{Configured: true})
	if err != nil || !parsed.Configured || parsed.Enabled {
		t.Fatal("managed configuration parse", err)
	}
	for _, values := range []map[string]string{{"SCANNER_CONFIG_VERSION": "desired-only"}, {"SCAN_FORMATS": "application/pdf"}, {"PARSER_POLICY_VERSION": "text-prose-v3"}, {"SCANNER_MAX_BYTES": "67108865"}} {
		bad := maps.Clone(v)
		for k, value := range values {
			bad["ATTACHMENTS_"+k] = value
		}
		if _, err = parseAttachments(func(k string) string { return bad[k] }, Payments{Configured: true}); err == nil {
			t.Fatal("unbound managed declaration accepted")
		}
	}
}

func attachmentValues(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"ATTACHMENTS_R2_ACCOUNT_ID": strings.Repeat("a", 32), "ATTACHMENTS_R2_ACCESS_KEY_ID": "private-key", "ATTACHMENTS_R2_SECRET_ACCESS_KEY": "private-secret",
		"ATTACHMENTS_UPLOAD_ACCESS_KEY_ID": "staging-key", "ATTACHMENTS_UPLOAD_SECRET_ACCESS_KEY": "staging-secret", "ATTACHMENTS_STAGING_BUCKET": "staging-files", "ATTACHMENTS_FROZEN_BUCKET": "frozen-files",
		"ATTACHMENTS_TEMP_DIR": t.TempDir(), "ATTACHMENTS_UPLOAD_TTL": "1h", "ATTACHMENTS_WORK_TIMEOUT": "20s", "ATTACHMENTS_MAX_CONCURRENT_JOBS": "1", "ATTACHMENTS_ACCOUNT_RESERVED_BYTES": "1073741824", "ATTACHMENTS_BATCH_RESERVED_BYTES": "2147483648",
		"ATTACHMENTS_PRESIGN_TTL": "2m", "ATTACHMENTS_SCANNER_NETWORK": "unix", "ATTACHMENTS_SCANNER_ADDRESS": "/tmp/product-scanner.sock", "ATTACHMENTS_SCANNER_TIMEOUT": "10s", "ATTACHMENTS_SCANNER_MAX_BYTES": "262144000",
		"ATTACHMENTS_SCANNER_CONFIG_VERSION": "desired-policy", "ATTACHMENTS_PARSER_POLICY_VERSION": "text-prose-v3", "ATTACHMENTS_MAX_SIGNATURE_AGE": "24h", "ATTACHMENTS_SCAN_FORMATS": "text/plain",
	}
}

func TestAttachmentConfigurationBudgetsAndSeparation(t *testing.T) {
	v := attachmentValues(t)
	reads := map[string]int{}
	c, err := parseAttachments(func(key string) string { reads[key]++; return v[key] }, Payments{Configured: true})
	if err != nil || !c.Configured || c.Enabled || c.Options.WorkTimeout != 20*time.Second || c.Storage.PartSize != 8<<20 {
		t.Fatal("complete default-off configuration", c.Configured, c.Enabled, err)
	}
	for key, count := range reads {
		if count != 1 {
			t.Fatal("configuration read more than once", key, count)
		}
	}
	v["ATTACHMENTS_PROCESSING_RELEASE_APPROVED"] = "true"
	c, err = parseAttachments(func(key string) string { return v[key] }, Payments{Configured: true})
	if err != nil || !c.Enabled {
		t.Fatal("explicit processing configuration", err)
	}
	for _, tc := range []struct{ key, value string }{
		{"WORK_TIMEOUT", "21s"}, {"SCANNER_TIMEOUT", "21s"}, {"UPLOAD_TTL", "2h"}, {"PRESIGN_TTL", "6m"},
		{"MAX_CONCURRENT_JOBS", "0"}, {"ACCOUNT_RESERVED_BYTES", "0"}, {"BATCH_RESERVED_BYTES", ""},
		{"UPLOAD_ACCESS_KEY_ID", "private-key"}, {"FROZEN_BUCKET", "staging-files"}, {"R2_ACCOUNT_ID", "foreign/host"},
		{"TEMP_DIR", "relative"}, {"SCANNER_NETWORK", "public"}, {"SCANNER_MAX_BYTES", "262144001"},
		{"PARSER_POLICY_VERSION", "unknown"}, {"SCAN_FORMATS", "application/pdf"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			bad := maps.Clone(v)
			bad["ATTACHMENTS_"+tc.key] = tc.value
			if _, err := parseAttachments(func(key string) string { return bad[key] }, Payments{Configured: true}); err == nil {
				t.Fatal("unsupported attachment setting accepted")
			}
		})
	}
	v["ATTACHMENTS_PROCESSING_RELEASE_APPROVED"] = "false"
	v["ATTACHMENTS_DOWNLOAD_RELEASE_APPROVED"] = "true"
	v["ATTACHMENTS_GRANT_KEY"] = base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	v["ATTACHMENTS_FILES_ORIGIN"] = "https://files.example.test"
	v["ATTACHMENTS_GRANT_TTL"] = "1m"
	v["ATTACHMENTS_TRANSFER_TIMEOUT"] = "20s"
	c, err = parseAttachments(func(key string) string { return v[key] }, Payments{Configured: true})
	if err != nil || !c.Options.DownloadsEnabled || c.Enabled {
		t.Fatal("download release conflated with processing", err)
	}
	for _, key := range []string{"GRANT_KEY", "FILES_ORIGIN", "GRANT_TTL", "TRANSFER_TIMEOUT"} {
		bad := maps.Clone(v)
		bad["ATTACHMENTS_"+key] = ""
		if _, err := parseAttachments(func(key string) string { return bad[key] }, Payments{Configured: true}); err == nil {
			t.Fatal("partial download configuration accepted", key)
		}
	}
	for key, value := range map[string]string{"GRANT_KEY": "private-marker", "FILES_ORIGIN": "http://files.example.test", "GRANT_TTL": "61s", "TRANSFER_TIMEOUT": "31s", "DOWNLOAD_RELEASE_APPROVED": "yes"} {
		bad := maps.Clone(v)
		bad["ATTACHMENTS_"+key] = value
		if _, err := parseAttachments(func(key string) string { return bad[key] }, Payments{Configured: true}); err == nil || strings.Contains(err.Error(), "private-marker") {
			t.Fatal("invalid download configuration accepted or disclosed", key)
		}
	}
}
