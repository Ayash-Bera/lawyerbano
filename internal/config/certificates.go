package config

import (
	"encoding/hex"
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

type Certificates struct {
	Configured                bool
	ReleaseApproved           bool
	RecoveryFile              string                    `json:"-"`
	Recovery                  *CertificateRecovery      `json:"-"`
	Storage                   certificates.ObjectConfig `json:"-"`
	Journal                   recovery.R2Config         `json:"-"`
	Renderer                  documentrender.Config
	Approval                  certificates.Approval
	FilesOrigin, PublicOrigin string
}

var ErrCertificateConfiguration = errors.New("certificates require complete explicit content, retention, private storage, journal, runtime pins and separate HTTPS file origin")

func parseCertificates(get func(string) string, managed Identity, payments Payments, live Live, origins []string) (Certificates, error) {
	c := Certificates{}
	fields := map[string]*string{
		"R2_ACCOUNT_ID": &c.Storage.AccountID, "R2_ACCESS_KEY_ID": &c.Storage.AccessKeyID, "R2_SECRET_ACCESS_KEY": &c.Storage.SecretAccessKey, "R2_BUCKET": &c.Storage.Bucket,
		"JOURNAL_ACCOUNT_ID": &c.Journal.AccountID, "JOURNAL_ACCESS_KEY_ID": &c.Journal.AccessKeyID, "JOURNAL_SECRET_ACCESS_KEY": &c.Journal.SecretAccessKey, "JOURNAL_BUCKET": &c.Journal.Bucket, "JOURNAL_KEY_ID": &c.Journal.KeyID,
		"RENDER_RUNTIME": &c.Renderer.RuntimePath, "RENDER_SOCKET": &c.Renderer.SocketPath, "RENDER_IMAGE": &c.Renderer.ImageID, "RENDER_MANIFEST_SHA256": &c.Renderer.ManifestSHA256, "RENDER_SESSION_ID": &c.Renderer.SessionID,
		"CONTENT_VERSION": &c.Approval.Version, "OPERATOR": &c.Approval.Operator, "SIGNATORY": &c.Approval.Signatory, "ATTENDANCE_BASIS": &c.Approval.AttendanceBasis, "COMPLETION_CONVENTION": &c.Approval.CompletionConvention, "RETENTION_POLICY": &c.Approval.RetentionPolicy,
		"FILES_ORIGIN": &c.FilesOrigin, "PUBLIC_ORIGIN": &c.PublicOrigin,
	}
	any := false
	for key, target := range fields {
		*target = get("CERTIFICATE_" + key)
		any = any || *target != ""
	}
	key := get("CERTIFICATE_JOURNAL_ENCRYPTION_KEY")
	values := map[string]string{}
	for _, name := range []string{"RECORD_UNTIL", "DOCUMENT_UNTIL", "PUBLIC_UNTIL"} {
		values[name] = get("CERTIFICATE_" + name)
		any = any || values[name] != ""
	}
	release := get("CERTIFICATE_RELEASE_APPROVED")
	c.RecoveryFile = get("CERTIFICATE_RECOVERY_CONFIG")
	any = any || c.RecoveryFile != ""
	if release != "" && release != "false" && release != "true" {
		return Certificates{}, ErrCertificateConfiguration
	}
	c.ReleaseApproved = release == "true"
	if c.ReleaseApproved && c.RecoveryFile == "" {
		return Certificates{}, ErrCertificateConfiguration
	}
	if !any && key == "" {
		return c, nil
	}
	if !managed.Enabled || !payments.Configured || !live.Configured {
		return Certificates{}, ErrCertificateConfiguration
	}
	for _, value := range fields {
		if *value == "" || len(*value) > 4096 || !utf8.ValidString(*value) || strings.TrimSpace(*value) != *value || strings.IndexFunc(*value, unicode.IsControl) >= 0 {
			return Certificates{}, ErrCertificateConfiguration
		}
	}
	var err error
	c.Journal.EncryptionKey, err = hex.DecodeString(key)
	if err != nil || len(c.Journal.EncryptionKey) != 32 {
		return Certificates{}, ErrCertificateConfiguration
	}
	for name, target := range map[string]*time.Time{"RECORD_UNTIL": &c.Approval.RecordUntil, "DOCUMENT_UNTIL": &c.Approval.DocumentUntil, "PUBLIC_UNTIL": &c.Approval.PublicUntil} {
		*target, err = time.Parse(time.RFC3339Nano, values[name])
		if err != nil || target.Location() != time.UTC || !target.Equal(target.Truncate(time.Microsecond)) {
			return Certificates{}, ErrCertificateConfiguration
		}
	}
	c.Approval.ImageID, c.Approval.ManifestSHA256 = c.Renderer.ImageID, c.Renderer.ManifestSHA256
	c.Configured = true
	if err := c.Validate(time.Now(), append(append([]string{}, origins...), managed.FrontendOrigin)); err != nil {
		return Certificates{}, err
	}
	return c, nil
}

func (c Certificates) Validate(now time.Time, appOrigins []string) error {
	if !c.Configured || c.Approval.Validate(now) != nil || c.Approval.ImageID != c.Renderer.ImageID || c.Approval.ManifestSHA256 != c.Renderer.ManifestSHA256 || !filepath.IsAbs(c.Renderer.RuntimePath) || !filepath.IsAbs(c.Renderer.SocketPath) || strings.ContainsRune(c.Renderer.RuntimePath+c.Renderer.SocketPath, 0) || !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`).MatchString(c.Renderer.SessionID) {
		return ErrCertificateConfiguration
	}
	if _, err := certificates.NewObjects(c.Storage, nil); err != nil {
		return ErrCertificateConfiguration
	}
	if _, err := recovery.NewCertificateR2Journal(c.Journal); err != nil {
		return ErrCertificateConfiguration
	}
	files, err := certificateOrigin(c.FilesOrigin)
	if err != nil {
		return err
	}
	public, err := certificateOrigin(c.PublicOrigin)
	if err != nil || strings.EqualFold(files.Hostname(), public.Hostname()) {
		return ErrCertificateConfiguration
	}
	for _, raw := range appOrigins {
		app, err := url.Parse(raw)
		if err != nil || (app.Hostname() != "" && strings.EqualFold(files.Hostname(), strings.TrimSuffix(app.Hostname(), "."))) {
			return ErrCertificateConfiguration
		}
	}
	return nil
}

func certificateOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || strings.HasSuffix(u.Hostname(), ".") || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(raw, "\r\n\t *") || u.Host != strings.ToLower(u.Host) {
		return nil, ErrCertificateConfiguration
	}
	return u, nil
}
