package config

import (
	"encoding/base64"
	"errors"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
)

type Attachments struct {
	Configured, Enabled                      bool
	AccountID, AccessKeyID, SecretAccessKey  string
	UploadAccessKeyID, UploadSecretAccessKey string
	Storage                                  attachments.S3Options
	Scanner                                  attachments.ScannerOptions
	Options                                  attachments.Options
}

func parseAttachments(get func(string) string, payments Payments, assessment ...Cashfree) (Attachments, error) {
	var c Attachments
	keys := []string{"R2_ACCOUNT_ID", "R2_ACCESS_KEY_ID", "R2_SECRET_ACCESS_KEY", "UPLOAD_ACCESS_KEY_ID", "UPLOAD_SECRET_ACCESS_KEY", "STAGING_BUCKET", "FROZEN_BUCKET", "TEMP_DIR", "UPLOAD_TTL", "WORK_TIMEOUT", "MAX_CONCURRENT_JOBS", "ACCOUNT_RESERVED_BYTES", "BATCH_RESERVED_BYTES", "PRESIGN_TTL", "SCANNER_NETWORK", "SCANNER_ADDRESS", "SCANNER_TIMEOUT", "SCANNER_MAX_BYTES", "SCANNER_CONFIG_VERSION", "PARSER_POLICY_VERSION", "MAX_SIGNATURE_AGE", "SCAN_FORMATS"}
	values := make(map[string]string, len(keys))
	any := false
	for _, key := range keys {
		values[key] = get("ATTACHMENTS_" + key)
		any = any || values[key] != ""
	}
	approved := get("ATTACHMENTS_PROCESSING_RELEASE_APPROVED")
	downloads := get("ATTACHMENTS_DOWNLOAD_RELEASE_APPROVED")
	grantKey, filesOrigin := get("ATTACHMENTS_GRANT_KEY"), get("ATTACHMENTS_FILES_ORIGIN")
	grantTTL, transferTimeout := get("ATTACHMENTS_GRANT_TTL"), get("ATTACHMENTS_TRANSFER_TIMEOUT")
	downloadGroup := grantKey != "" || filesOrigin != "" || grantTTL != "" || transferTimeout != "" || downloads == "true"
	invalid := errors.New("attachment processing requires complete private storage, separate staging credentials, bounded scanner and spool settings, current identity and financial dependencies")
	if approved != "" && approved != "false" && approved != "true" {
		return Attachments{}, invalid
	}
	if downloads != "" && downloads != "false" && downloads != "true" {
		return Attachments{}, invalid
	}
	if !any && approved != "true" && !downloadGroup {
		return c, nil
	}
	for _, value := range values {
		if value == "" || strings.ContainsRune(value, 0) {
			return Attachments{}, invalid
		}
	}
	assessmentConfigured := len(assessment) == 1 && assessment[0].Configured
	if !payments.Configured && !assessmentConfigured {
		return Attachments{}, invalid
	}
	c.AccountID, c.AccessKeyID, c.SecretAccessKey = values["R2_ACCOUNT_ID"], values["R2_ACCESS_KEY_ID"], values["R2_SECRET_ACCESS_KEY"]
	c.UploadAccessKeyID, c.UploadSecretAccessKey = values["UPLOAD_ACCESS_KEY_ID"], values["UPLOAD_SECRET_ACCESS_KEY"]
	c.Storage.StagingBucket, c.Storage.FrozenBucket, c.Storage.PartSize = values["STAGING_BUCKET"], values["FROZEN_BUCKET"], 8<<20
	bucket := regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)
	if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(c.AccountID) || c.AccessKeyID == c.UploadAccessKeyID || !bucket.MatchString(c.Storage.StagingBucket) || !bucket.MatchString(c.Storage.FrozenBucket) || c.Storage.StagingBucket == c.Storage.FrozenBucket {
		return Attachments{}, invalid
	}
	c.Options.TempDir = values["TEMP_DIR"]
	if !filepath.IsAbs(c.Options.TempDir) {
		return Attachments{}, invalid
	}
	for key, target := range map[string]*time.Duration{"UPLOAD_TTL": &c.Options.UploadTTL, "WORK_TIMEOUT": &c.Options.WorkTimeout, "PRESIGN_TTL": &c.Storage.PresignTTL, "SCANNER_TIMEOUT": &c.Scanner.Timeout, "MAX_SIGNATURE_AGE": &c.Scanner.MaxSignatureAge} {
		duration, err := time.ParseDuration(values[key])
		if err != nil || duration <= 0 {
			return Attachments{}, invalid
		}
		*target = duration
	}
	for key, target := range map[string]*int64{"ACCOUNT_RESERVED_BYTES": &c.Options.MaxReservedBytesPerAccount, "BATCH_RESERVED_BYTES": &c.Options.MaxReservedBytesPerBatch, "SCANNER_MAX_BYTES": &c.Scanner.MaxBytes} {
		value, err := strconv.ParseInt(values[key], 10, 64)
		if err != nil || value <= 0 {
			return Attachments{}, invalid
		}
		*target = value
	}
	var err error
	c.Options.MaxConcurrentJobs, err = strconv.Atoi(values["MAX_CONCURRENT_JOBS"])
	if err != nil || c.Options.MaxConcurrentJobs < 1 || c.Options.MaxConcurrentJobs > 16 || c.Options.WorkTimeout < time.Millisecond || c.Options.WorkTimeout > 20*time.Second || c.Scanner.Timeout > c.Options.WorkTimeout || c.Options.UploadTTL < time.Second || c.Options.UploadTTL > time.Hour || c.Storage.PresignTTL > 5*time.Minute {
		return Attachments{}, invalid
	}
	c.Scanner.Network, c.Scanner.Address = values["SCANNER_NETWORK"], values["SCANNER_ADDRESS"]
	c.Scanner.ConfigVersion, c.Scanner.ParserPolicyVersion = values["SCANNER_CONFIG_VERSION"], values["PARSER_POLICY_VERSION"]
	if c.Scanner.Network == "managed" {
		if _, err = attachments.ReadManagedConfig(c.Scanner); err != nil {
			return Attachments{}, invalid
		}
	} else if _, err = attachments.NewClamdScanner(c.Scanner); err != nil {
		return Attachments{}, invalid
	}
	c.Options.ScanPolicy = attachments.ScanPolicy{ConfigVersion: c.Scanner.ConfigVersion, ParserPolicyVersion: c.Scanner.ParserPolicyVersion, MaxSignatureAge: c.Scanner.MaxSignatureAge, Formats: strings.Split(values["SCAN_FORMATS"], ",")}
	if c.Scanner.Network == "managed" {
		if strings.Join(c.Options.ScanPolicy.Formats, ",") != "text/plain,application/pdf,application/zip" {
			return Attachments{}, invalid
		}
	} else if len(c.Options.ScanPolicy.Formats) != 1 || c.Options.ScanPolicy.Formats[0] != "text/plain" {
		return Attachments{}, invalid
	}
	c.Configured, c.Enabled = true, approved == "true"
	if downloadGroup {
		c.Options.GrantKey, err = base64.StdEncoding.Strict().DecodeString(grantKey)
		if err != nil || len(c.Options.GrantKey) != 32 || base64.StdEncoding.EncodeToString(c.Options.GrantKey) != grantKey {
			return Attachments{}, invalid
		}
		c.Options.FilesOrigin = filesOrigin
		c.Options.GrantTTL, err = time.ParseDuration(grantTTL)
		if err != nil {
			return Attachments{}, invalid
		}
		c.Options.TransferTimeout, err = time.ParseDuration(transferTimeout)
		if err != nil || attachments.ValidateDownloadOptions(c.Options) != nil {
			return Attachments{}, invalid
		}
		c.Options.DownloadsEnabled = downloads == "true"
	}
	return c, nil
}
