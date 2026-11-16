package config

import (
	"strings"
	"testing"
)

func values() map[string]string {
	return map[string]string{
		"APP_ENV": "development", "DATABASE_URL": "postgres://runtime:local@127.0.0.1:55433/lawyerbano?sslmode=disable", "MIGRATION_DATABASE_URL": "postgres://owner:local@127.0.0.1:55433/lawyerbano?sslmode=disable", "ALLOWED_ORIGINS": "http://127.0.0.1:3104", "RATE_LIMIT_HMAC_KEY": strings.Repeat("ab", 32),
	}
}

func TestConfigRejectsUnsafeValuesWithoutSecretDisclosure(t *testing.T) {
	for _, tc := range []struct{ name, key, value string }{
		{"query routing override", "DATABASE_URL", "postgres://runtime:local@127.0.0.1:55433/lawyerbano?sslmode=disable&host=remote.example"},
		{"duplicate TLS option", "DATABASE_URL", "postgres://runtime:local@127.0.0.1:55433/lawyerbano?sslmode=disable&sslmode=require"},
		{"missing database", "DATABASE_URL", ""}, {"missing key", "RATE_LIMIT_HMAC_KEY", ""}, {"bad key", "RATE_LIMIT_HMAC_KEY", "do-not-print-this-secret"}, {"wildcard origin", "ALLOWED_ORIGINS", "*"}, {"origin path", "ALLOWED_ORIGINS", "http://localhost:3104/private"}, {"unknown environment", "APP_ENV", "prodution"}, {"same database identity", "MIGRATION_DATABASE_URL", "postgres://runtime:local@127.0.0.1:55433/lawyerbano?sslmode=disable"}, {"unsafe port", "PORT", "70000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := values()
			m[tc.key] = tc.value
			_, err := Parse(func(k string) string { return m[k] })
			if err == nil {
				t.Fatal("unsafe config accepted")
			}
			if strings.Contains(err.Error(), "do-not-print") || strings.Contains(err.Error(), "postgres://") {
				t.Fatal("secret leaked")
			}
		})
	}
}

func TestProductionRequiresVerifiedPoolerConnections(t *testing.T) {
	m := values()
	m["APP_ENV"] = "production"
	if _, err := Parse(func(k string) string { return m[k] }); err == nil {
		t.Fatal("insecure production settings accepted")
	}
	m["DATABASE_URL"] = "postgres://runtime.abcdefghijklmnopqrst:secret@aws-0-ap-south-1.pooler.supabase.com:6543/postgres?sslmode=verify-full"
	m["MIGRATION_DATABASE_URL"] = "postgres://owner.abcdefghijklmnopqrst:secret@aws-0-ap-south-1.pooler.supabase.com:5432/postgres?sslmode=verify-full"
	m["ALLOWED_ORIGINS"] = "https://lawyerbano.com"
	c, err := Parse(func(k string) string { return m[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != 8080 || len(c.RateLimitKey) != 32 {
		t.Fatal("invalid defaults")
	}
	m["MIGRATION_DATABASE_URL"] = "postgres://owner.abcdefghijklmnopqrst:secret@other.pooler.supabase.com:5432/postgres?sslmode=verify-full"
	if _, err = Parse(func(k string) string { return m[k] }); err == nil {
		t.Fatal("different database target accepted")
	}
}

func TestProductionProjectIdentityBeforeConnections(t *testing.T) {
	for _, tc := range []struct {
		name, runtime, owner string
		valid                bool
	}{
		{"same project different roles", "app.abcdefghijklmnopqrst", "owner.abcdefghijklmnopqrst", true},
		{"same role and project", "app.abcdefghijklmnopqrst", "app.abcdefghijklmnopqrst", false},
		{"same decoded role", "%61pp.abcdefghijklmnopqrst", "app.abcdefghijklmnopqrst", false},
		{"different projects", "app.abcdefghijklmnopqrst", "owner.zyxwvutsrqponmlkjihg", false},
		{"runtime missing suffix", "app", "owner.abcdefghijklmnopqrst", false},
		{"owner missing suffix", "app.abcdefghijklmnopqrst", "owner", false},
		{"empty suffix", "app.", "owner.", false},
		{"empty role", ".abcdefghijklmnopqrst", "owner.abcdefghijklmnopqrst", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := values()
			m["APP_ENV"] = "production"
			m["ALLOWED_ORIGINS"] = "https://lawyerbano.com"
			m["DATABASE_URL"] = "postgres://" + tc.runtime + ":sensitive-marker@aws-0-ap-south-1.pooler.supabase.com:6543/postgres?sslmode=verify-full"
			m["MIGRATION_DATABASE_URL"] = "postgres://" + tc.owner + ":sensitive-marker@aws-0-ap-south-1.pooler.supabase.com:5432/postgres?sslmode=verify-full"
			_, err := Parse(func(k string) string { return m[k] })
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
			if err != nil && (strings.Contains(err.Error(), "sensitive-marker") || strings.Contains(err.Error(), "postgres://")) {
				t.Fatal("credentials disclosed")
			}
		})
	}
}

func TestDriverTargetMatchesValidatedURL(t *testing.T) {
	for _, tc := range []struct {
		name, url string
		valid     bool
	}{
		{"ambiguous authority", "postgres://owner.abcdefghijklmnopqrst:dummy@outside.example,ignored@aws-0-ap-south-1.pooler.supabase.com:5432/postgres?sslmode=verify-full", false},
		{"escaped password", "postgres://owner.abcdefghijklmnopqrst:dummy%40outside.example%2Cignored@aws-0-ap-south-1.pooler.supabase.com:5432/postgres?sslmode=verify-full", true},
		{"multiple hosts", "postgres://owner.abcdefghijklmnopqrst:dummy@outside.example:5432,aws-0-ap-south-1.pooler.supabase.com:5432/postgres?sslmode=verify-full", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := values()
			m["APP_ENV"] = "production"
			m["ALLOWED_ORIGINS"] = "https://lawyerbano.com"
			m["DATABASE_URL"] = "postgres://app.abcdefghijklmnopqrst:dummy@aws-0-ap-south-1.pooler.supabase.com:6543/postgres?sslmode=verify-full"
			m["MIGRATION_DATABASE_URL"] = tc.url
			_, err := Parse(func(k string) string { return m[k] })
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}
			if err != nil && (strings.Contains(err.Error(), "dummy") || strings.Contains(err.Error(), "postgres://")) {
				t.Fatal("secret disclosed")
			}
		})
	}
}
