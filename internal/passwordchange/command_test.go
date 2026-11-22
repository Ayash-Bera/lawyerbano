package passwordchange

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func goldenCommand() Command {
	return Command{
		Version: Version, Kind: Kind, Tenant: "tenant-test", Issuer: "https://identity.example/",
		ConnectionID: "con_test", Strategy: "auth0", Subject: "auth0|user-test", ResetAt: "2026-11-22T11:59:00.000Z",
		SemanticSHA256: "184f73ae5abd68606ac430ef1fea42be6918ebd989b4566f67f1f92d551246a7",
		OperationID:    "184f73ae-5abd-8860-aac4-30ef1fea42be",
	}
}

func TestValidateCommandGoldenAndClockIndependence(t *testing.T) {
	for _, vector := range []struct{ reset, digest, operation string }{
		{"2026-11-22T11:59:00.000Z", "184f73ae5abd68606ac430ef1fea42be6918ebd989b4566f67f1f92d551246a7", "184f73ae-5abd-8860-aac4-30ef1fea42be"},
		{"1970-01-01T00:00:00.000Z", "13f586fe8a2f22e725f42c37671fd347f3a7f5dc8af28e6890fa2a17cc048d55", "13f586fe-8a2f-82e7-a5f4-2c37671fd347"},
		{"9999-12-31T23:59:59.999Z", "e1fd89a153ba328118a1f23934bcb4464fedbdea7cd9c412300951699e107af2", "e1fd89a1-53ba-8281-98a1-f23934bcb446"},
	} {
		command := goldenCommand()
		command.ResetAt, command.SemanticSHA256, command.OperationID = vector.reset, vector.digest, vector.operation
		before := command
		if err := ValidateCommand(command); err != nil {
			t.Fatalf("reset %s: %v", vector.reset, err)
		}
		if command != before {
			t.Fatal("validation changed original evidence")
		}
	}
	if err := ValidateCommand(Command{}); err == nil {
		t.Fatal("empty command accepted")
	}
	if (Accepted{}).Valid() || (Accepted{}).Current(testNow) {
		t.Fatal("structural validation authorized a delivery")
	}
}

func TestValidateCommandAuthenticatedReceiverOutput(t *testing.T) {
	calls := 0
	h := receiver(t, sinkFunc(func(_ context.Context, event Accepted) (Outcome, error) {
		calls++
		if event.Command() != goldenCommand() {
			t.Fatal("receiver changed original semantic protocol")
		}
		if err := ValidateCommand(event.Command()); err != nil {
			t.Fatal(err)
		}
		return Confirmed, nil
	}))
	for _, key := range []struct {
		id     string
		secret []byte
	}{
		{"k1", testKey}, {"k2", []byte("12345678901234567890123456789012")},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, request(bodyAt(goldenCommand().ResetAt), testNow.Unix(), key.id, key.secret))
		if w.Code != 204 {
			t.Fatalf("status %d", w.Code)
		}
	}
	if calls != 2 {
		t.Fatalf("calls %d", calls)
	}
}

func TestValidateCommandRejectsOriginalTupleChanges(t *testing.T) {
	for _, change := range []struct {
		name  string
		apply func(*Command)
	}{
		{"tenant", func(c *Command) { c.Tenant = "another-tenant" }},
		{"issuer", func(c *Command) { c.Issuer = "https://another.example/" }},
		{"connection", func(c *Command) { c.ConnectionID = "con_other" }},
		{"subject", func(c *Command) { c.Subject = "auth0|another-user" }},
		{"reset", func(c *Command) { c.ResetAt = "2026-11-22T11:59:00.001Z" }},
		{"missing hash", func(c *Command) { c.SemanticSHA256 = "" }},
		{"hash case", func(c *Command) { c.SemanticSHA256 = strings.ToUpper(c.SemanticSHA256) }},
		{"full hash suffix", func(c *Command) { c.SemanticSHA256 = c.SemanticSHA256[:63] + "8" }},
		{"missing operation", func(c *Command) { c.OperationID = "" }},
		{"operation case", func(c *Command) { c.OperationID = strings.ToUpper(c.OperationID) }},
		{"operation version", func(c *Command) { c.OperationID = "184f73ae-5abd-4860-aac4-30ef1fea42be" }},
		{"operation variant", func(c *Command) { c.OperationID = "184f73ae-5abd-8860-6ac4-30ef1fea42be" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			command := goldenCommand()
			change.apply(&command)
			if err := ValidateCommand(command); err == nil {
				t.Fatal("changed original command accepted")
			}
		})
	}
}

func TestValidateCommandRejectsStructurallyInvalidResealedCommand(t *testing.T) {
	for _, change := range []struct {
		name  string
		apply func(*Command)
	}{
		{"version", func(c *Command) { c.Version = "password-changed.v2" }},
		{"kind", func(c *Command) { c.Kind = "security_snapshot" }},
		{"strategy", func(c *Command) { c.Strategy = "google-oauth2" }},
		{"tenant empty", func(c *Command) { c.Tenant = "" }},
		{"tenant length", func(c *Command) { c.Tenant = strings.Repeat("x", 129) }},
		{"tenant punctuation", func(c *Command) { c.Tenant = "tenant/test" }},
		{"connection empty", func(c *Command) { c.ConnectionID = "" }},
		{"connection length", func(c *Command) { c.ConnectionID = strings.Repeat("x", 129) }},
		{"issuer scheme", func(c *Command) { c.Issuer = "http://identity.example/" }},
		{"issuer host", func(c *Command) { c.Issuer = "https:///" }},
		{"issuer credentials", func(c *Command) { c.Issuer = "https://user@identity.example/" }},
		{"issuer path", func(c *Command) { c.Issuer = "https://identity.example/authorize" }},
		{"issuer encoded path", func(c *Command) { c.Issuer = "https://identity.example/%2f" }},
		{"issuer query", func(c *Command) { c.Issuer = "https://identity.example/?x=1" }},
		{"issuer empty query", func(c *Command) { c.Issuer = "https://identity.example/?" }},
		{"issuer fragment", func(c *Command) { c.Issuer = "https://identity.example/#x" }},
		{"issuer length", func(c *Command) { c.Issuer = "https://" + strings.Repeat("x", 505) + "/" }},
		{"subject provider", func(c *Command) { c.Subject = "google-oauth2|user-test" }},
		{"subject empty", func(c *Command) { c.Subject = "auth0|" }},
		{"subject length", func(c *Command) { c.Subject = "auth0|" + strings.Repeat("x", 250) }},
		{"subject unicode", func(c *Command) { c.Subject = "auth0|\u00e9" }},
		{"subject control", func(c *Command) { c.Subject = "auth0|user\n" }},
		{"reset absent", func(c *Command) { c.ResetAt = "" }},
		{"reset second precision", func(c *Command) { c.ResetAt = "2026-11-22T11:59:00Z" }},
		{"reset finer precision", func(c *Command) { c.ResetAt = "2026-11-22T11:59:00.0001Z" }},
		{"reset offset", func(c *Command) { c.ResetAt = "2026-11-22T11:59:00.000+00:00" }},
		{"reset invalid date", func(c *Command) { c.ResetAt = "2026-02-30T11:59:00.000Z" }},
		{"reset before epoch", func(c *Command) { c.ResetAt = "1969-12-31T23:59:59.999Z" }},
	} {
		t.Run(change.name, func(t *testing.T) {
			command := goldenCommand()
			change.apply(&command)
			sealTestCommand(&command)
			if err := ValidateCommand(command); err == nil {
				t.Fatal("invalid structure accepted with matching digest")
			}
		})
	}
}

func sealTestCommand(command *Command) {
	semantic, _ := json.Marshal([]string{"lawyerbano.password-changed.semantic.v1", command.Version, command.Kind, command.Tenant, command.Issuer, command.ConnectionID, command.Strategy, command.Subject, command.ResetAt})
	digest := sha256.Sum256(semantic)
	command.SemanticSHA256 = hex.EncodeToString(digest[:])
	id := [16]byte(digest[:16])
	id[6], id[8] = id[6]&15|128, id[8]&63|128
	command.OperationID = fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
}
