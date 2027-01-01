package config

import (
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/joho/godotenv"
)

type Config struct {
	Environment            string
	Port                   int
	DatabaseURL            string
	MigrationDatabaseURL   string
	AllowedOrigins         []string
	CallbackTrustedProxies []netip.Prefix
	RateLimitKey           []byte
	Identity               Identity
	PasswordChange         PasswordChange
	Payments               Payments
	Cashfree               Cashfree
	Finance                Finance
	Live                   Live
	Media                  Media
	Attachments            Attachments
	Operations             Operations
	Certificates           Certificates
	Announcements          Announcements
}

func Load() (Config, error) {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Config{}, fmt.Errorf("load environment file: %w", err)
	}
	return Parse(os.Getenv)
}

func Parse(get func(string) string) (Config, error) {
	c := Config{Environment: get("APP_ENV"), Port: 8080, DatabaseURL: get("DATABASE_URL"), MigrationDatabaseURL: get("MIGRATION_DATABASE_URL")}
	if c.Environment != "development" && c.Environment != "test" && c.Environment != "production" {
		return Config{}, errors.New("APP_ENV must be development, test or production")
	}
	if p := get("PORT"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return Config{}, errors.New("PORT must be a valid TCP port")
		}
		c.Port = n
	}
	var err error
	c.CallbackTrustedProxies, err = parseTrustedProxies(get("CALLBACK_TRUSTED_PROXIES"))
	if err != nil {
		return Config{}, err
	}
	c.RateLimitKey, err = hex.DecodeString(get("RATE_LIMIT_HMAC_KEY"))
	if err != nil || len(c.RateLimitKey) != 32 {
		return Config{}, errors.New("RATE_LIMIT_HMAC_KEY requires 32 hex-encoded bytes")
	}
	runtime, err := databaseURL(c.DatabaseURL, c.Environment, "DATABASE_URL", 6543)
	if err != nil {
		return Config{}, err
	}
	migration, err := databaseURL(c.MigrationDatabaseURL, c.Environment, "MIGRATION_DATABASE_URL", 5432)
	if err != nil {
		return Config{}, err
	}
	if runtime.Hostname() != migration.Hostname() || runtime.Path != migration.Path {
		return Config{}, errors.New("database connections must target the same host and database")
	}
	if runtime.User.Username() == migration.User.Username() {
		return Config{}, errors.New("database runtime and migration identities must differ")
	}
	if c.Environment == "production" {
		runtimeProject, runtimeOK := poolerProject(runtime.User.Username())
		migrationProject, migrationOK := poolerProject(migration.User.Username())
		if !runtimeOK || !migrationOK || runtimeProject != migrationProject {
			return Config{}, errors.New("production database identities require the same explicit project suffix")
		}
	}
	for _, s := range strings.Split(get("ALLOWED_ORIGINS"), ",") {
		s = strings.TrimSpace(s)
		u, e := url.Parse(s)
		if e != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.Contains(s, "*") || (u.Scheme != "https" && u.Scheme != "http") {
			return Config{}, errors.New("ALLOWED_ORIGINS must contain exact HTTP origins")
		}
		if c.Environment == "production" && u.Scheme != "https" {
			return Config{}, errors.New("production origins require HTTPS")
		}
		if u.Scheme == "http" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
			return Config{}, errors.New("HTTP origins must be loopback")
		}
		c.AllowedOrigins = append(c.AllowedOrigins, s)
	}
	c.Identity, err = parseIdentity(get, c.Environment, c.AllowedOrigins)
	if err != nil {
		return Config{}, err
	}
	c.PasswordChange, err = parsePasswordChange(get, c.Identity, c.RateLimitKey)
	if err != nil {
		return Config{}, err
	}
	c.Payments, err = parsePayments(get, c.Identity)
	if err != nil {
		return Config{}, err
	}
	c.Cashfree, err = parseCashfree(get, c.Identity)
	if err != nil {
		return Config{}, err
	}
	c.Finance, err = parseFinance(get, c.Payments, c.Cashfree)
	if err != nil {
		return Config{}, err
	}
	c.Announcements, err = parseAnnouncements(get, c.Identity, c.Payments, c.Cashfree)
	if err != nil {
		return Config{}, err
	}
	c.Live, err = parseLive(get, c.Identity, c.Payments)
	if err != nil {
		return Config{}, err
	}
	c.Media, err = parseMedia(get, c.Environment, c.Live)
	if err != nil {
		return Config{}, err
	}
	c.Attachments, err = parseAttachments(get, c.Payments, c.Cashfree)
	if err != nil {
		return Config{}, err
	}
	c.Certificates, err = parseCertificates(get, c.Identity, c.Payments, c.Live, c.AllowedOrigins)
	if err != nil {
		return Config{}, err
	}
	c.Certificates.Recovery, err = loadCertificateRecovery(c.Certificates.RecoveryFile, c.Environment, c.DatabaseURL)
	if err != nil {
		return Config{}, err
	}
	c.Operations, err = parseOperations(get)
	if err != nil {
		return Config{}, err
	}
	return c, nil
}

func databaseURL(raw, environment, key string, port int) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Hostname() == "" || u.User == nil || u.User.Username() == "" || u.Path == "" || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return nil, fmt.Errorf("%s must be a Postgres URL with an explicit identity and database", key)
	}
	_, authority, _ := strings.Cut(raw, "://")
	authority, _, _ = strings.Cut(authority, "/")
	if strings.Count(authority, "@") != 1 {
		return nil, fmt.Errorf("%s has ambiguous connection authority", key)
	}
	if _, ok := u.User.Password(); !ok {
		return nil, fmt.Errorf("%s requires a password", key)
	}
	options, err := url.ParseQuery(u.RawQuery)
	if err != nil || u.Fragment != "" || strings.Contains(u.Hostname(), ",") {
		return nil, fmt.Errorf("%s has invalid connection options", key)
	}
	for option, values := range options {
		if len(values) != 1 {
			return nil, fmt.Errorf("%s has duplicate connection options", key)
		}
		switch option {
		case "sslmode", "sslrootcert", "connect_timeout", "application_name":
		default:
			return nil, fmt.Errorf("%s contains an unsupported connection option", key)
		}
	}
	if environment == "production" {
		if !strings.HasSuffix(u.Hostname(), ".pooler.supabase.com") || u.Port() != strconv.Itoa(port) || u.Query().Get("sslmode") != "verify-full" {
			return nil, fmt.Errorf("%s requires the designated Supabase pooler port and verify-full TLS", key)
		}
	} else if u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
		return nil, fmt.Errorf("%s must target loopback outside production", key)
	}
	if !driverTargetMatches(raw, u, environment == "production") {
		return nil, fmt.Errorf("%s has inconsistent effective connection settings", key)
	}
	return u, nil
}

func driverTargetMatches(raw string, u *url.URL, production bool) bool {
	cfg, err := pgx.ParseConfig(raw)
	if err != nil {
		return false
	}
	expectedPort := 5432
	if u.Port() != "" {
		expectedPort, err = strconv.Atoi(u.Port())
		if err != nil {
			return false
		}
	}
	password, _ := u.User.Password()
	if cfg.Host != u.Hostname() || int(cfg.Port) != expectedPort || cfg.User != u.User.Username() || cfg.Password != password || cfg.Database != strings.TrimPrefix(u.Path, "/") {
		return false
	}
	validTLS := func(c *tls.Config) bool {
		return !production || (c != nil && !c.InsecureSkipVerify && c.ServerName == u.Hostname())
	}
	if !validTLS(cfg.TLSConfig) {
		return false
	}
	for _, fallback := range cfg.Fallbacks {
		if fallback.Host != u.Hostname() || int(fallback.Port) != expectedPort || !validTLS(fallback.TLSConfig) {
			return false
		}
	}
	return true
}

func poolerProject(username string) (string, bool) {
	separator := strings.LastIndexByte(username, '.')
	if separator < 1 || separator == len(username)-1 {
		return "", false
	}
	project := username[separator+1:]
	for _, r := range project {
		if !(r >= 'a' && r <= 'z') && !(r >= '0' && r <= '9') {
			return "", false
		}
	}
	return project, true
}
