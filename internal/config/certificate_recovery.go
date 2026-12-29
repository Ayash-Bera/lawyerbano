package config

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

const maxCertificateRecoveryConfigBytes = 1 << 20

var ErrCertificateRecoveryConfiguration = errors.New("certificate recovery requires a private canonical configuration and a distinct held drill target")

type CertificateRecoveryStorage struct {
	AccountID       string `json:"account_id"`
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	Bucket          string `json:"bucket"`
}

func (s CertificateRecoveryStorage) Config() recovery.StorageConfig {
	return recovery.StorageConfig{AccountID: s.AccountID, AccessKeyID: s.AccessKeyID, SecretAccessKey: s.SecretAccessKey, Bucket: s.Bucket}
}

type CertificateRecovery struct {
	Version           int                          `json:"version"`
	TargetDatabaseURL string                       `json:"target_database_url"`
	Storage           CertificateRecoveryStorage   `json:"storage"`
	Binding           recovery.Binding             `json:"binding"`
	EncryptionKeyID   string                       `json:"encryption_key_id"`
	EncryptionKey     []byte                       `json:"encryption_key"`
	SigningKeyID      string                       `json:"signing_key_id"`
	SigningPublicKey  ed25519.PublicKey            `json:"signing_public_key"`
	ControlPublicKeys map[string]ed25519.PublicKey `json:"control_public_keys"`
	Restore           recovery.RestoreContract     `json:"restore"`
}

func loadCertificateRecovery(path, environment, sourceURL string) (*CertificateRecovery, error) {
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.IndexByte(path, 0) >= 0 {
		return nil, ErrCertificateRecoveryConfiguration
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() < 1 || info.Size() > maxCertificateRecoveryConfigBytes {
		return nil, ErrCertificateRecoveryConfiguration
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrCertificateRecoveryConfiguration
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() || opened.Mode().Perm()&0077 != 0 {
		return nil, ErrCertificateRecoveryConfiguration
	}
	body, err := io.ReadAll(io.LimitReader(f, maxCertificateRecoveryConfigBytes+1))
	if err != nil {
		return nil, ErrCertificateRecoveryConfiguration
	}
	var c CertificateRecovery
	if recovery.DecodeCanonical(body, &c, maxCertificateRecoveryConfigBytes) != nil || c.Validate(environment, sourceURL) != nil {
		return nil, ErrCertificateRecoveryConfiguration
	}
	return &c, nil
}

func (c CertificateRecovery) Validate(environment, sourceURL string) error {
	if c.Version != 1 || c.Binding.Validate() != nil || c.Restore.Binding != c.Binding || c.Restore.Hold.Generation < 1 ||
		c.Restore.Version != 1 || c.Restore.Phase != "restored_held" || len(c.Restore.Ledgers) != 4 || c.Restore.Quarantine == nil ||
		!bytes.Equal(c.SigningPublicKey, c.ControlPublicKeys[c.SigningKeyID]) {
		return ErrCertificateRecoveryConfiguration
	}
	target, err := databaseURL(c.TargetDatabaseURL, environment, "certificate recovery target", 6543)
	if err != nil || strings.TrimPrefix(target.Path, "/") != c.Restore.Target || !strings.HasPrefix(c.Restore.Target, "drill-") {
		return ErrCertificateRecoveryConfiguration
	}
	source, err := databaseURL(sourceURL, environment, "certificate recovery source", 6543)
	if err != nil || source.Path == target.Path {
		return ErrCertificateRecoveryConfiguration
	}
	reader, err := recovery.NewRecoveryObjectReader(c.Storage.Config())
	if err != nil {
		return ErrCertificateRecoveryConfiguration
	}
	if _, err = recovery.NewSnapshotCodec(reader, nil, c.Binding, c.EncryptionKeyID, c.EncryptionKey, c.SigningKeyID, c.SigningPublicKey, nil); err != nil {
		return ErrCertificateRecoveryConfiguration
	}
	if _, err = recovery.NewControlVerifier(reader, c.Binding, c.ControlPublicKeys, c.Restore.Hold); err != nil {
		return ErrCertificateRecoveryConfiguration
	}
	return nil
}
