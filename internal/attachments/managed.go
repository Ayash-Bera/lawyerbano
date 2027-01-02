package attachments

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type ManagedConfig struct {
	Clamd             string            `json:"clamd"`
	Sigtool           string            `json:"sigtool"`
	QPDF              string            `json:"qpdf"`
	Limiter           string            `json:"limiter"`
	RuntimeFiles      map[string]string `json:"runtime_files"`
	DatabaseDirectory string            `json:"database_directory"`
	Databases         map[string]string `json:"databases"`
	SpoolDirectory    string            `json:"spool_directory"`
}

func ManagedPolicyVersion(options ScannerOptions) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s|clamav-1.4.7|qpdf-12.4.2|%d|%d|%d|64MiB|16MiB|128|100|depth32|pdf10000|pdfpages1000|pdfjson32MiB|pdfmemory512MiB|decoded64MiB|parts1024|original-comments|ordered-component-priority", ResourceParserVersion, options.MaxBytes, options.Timeout, options.MaxSignatureAge))))
}

func ReadManagedConfig(options ScannerOptions) (ManagedConfig, error) {
	var c ManagedConfig
	if options.Network != "managed" || !filepath.IsAbs(options.Address) || options.ParserPolicyVersion != ResourceParserVersion || options.ConfigVersion != ManagedPolicyVersion(options) || options.MaxBytes < 1024 || options.MaxBytes > resourceMaxBytes || options.Timeout <= 0 || options.Timeout > 20*time.Second || options.MaxSignatureAge <= 0 || options.MaxSignatureAge > 72*time.Hour {
		return c, ErrValidation
	}
	f, err := os.Open(options.Address)
	if err != nil {
		return c, ErrValidation
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || len(data) > 1<<20 {
		return c, ErrValidation
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&c) != nil || d.Decode(new(any)) != io.EOF || len(c.RuntimeFiles) < 4 || len(c.RuntimeFiles) > 1024 || len(c.Databases) != 3 {
		return ManagedConfig{}, ErrValidation
	}
	for _, p := range []string{c.Clamd, c.Sigtool, c.QPDF, c.Limiter, c.DatabaseDirectory, c.SpoolDirectory} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsAny(p, "\r\n\x00") {
			return ManagedConfig{}, ErrValidation
		}
	}
	for _, p := range []string{c.Clamd, c.Sigtool, c.QPDF, c.Limiter} {
		if !validHash(c.RuntimeFiles[p]) {
			return ManagedConfig{}, ErrValidation
		}
	}
	for p, h := range c.RuntimeFiles {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || !validHash(h) || strings.ContainsAny(p, "\r\n\x00") {
			return ManagedConfig{}, ErrValidation
		}
	}
	daily := 0
	for p, h := range c.Databases {
		if !validHash(h) {
			return ManagedConfig{}, ErrValidation
		}
		switch p {
		case "main.cvd", "bytecode.cvd":
		case "daily.cvd", "daily.cld":
			daily++
		default:
			return ManagedConfig{}, ErrValidation
		}
	}
	if daily != 1 || c.Databases["main.cvd"] == "" || c.Databases["bytecode.cvd"] == "" {
		return ManagedConfig{}, ErrValidation
	}
	return c, nil
}
