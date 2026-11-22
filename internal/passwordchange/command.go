package passwordchange

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

var ErrCommand = errors.New("invalid password event command")

// ValidateCommand checks stored semantics, not journal membership or delivery authority.
func ValidateCommand(command Command) error {
	issuer, err := url.Parse(command.Issuer)
	if err != nil || issuer.Scheme != "https" || issuer.Hostname() == "" || issuer.User != nil || issuer.Path != "/" || issuer.RawPath != "" || issuer.RawQuery != "" || issuer.ForceQuery || issuer.Fragment != "" ||
		!ascii(command.Issuer, 512) || !identifier(command.Tenant, 128) || !identifier(command.ConnectionID, 128) ||
		command.Version != Version || command.Kind != Kind || command.Strategy != "auth0" ||
		!ascii(command.Subject, 255) || !strings.HasPrefix(command.Subject, "auth0|") || len(command.Subject) <= 6 {
		return ErrCommand
	}
	if _, err := ParseReset(command.ResetAt); err != nil {
		return ErrCommand
	}
	semantic, _ := json.Marshal([]string{"lawyerbano.password-changed.semantic.v1", command.Version, command.Kind, command.Tenant, command.Issuer, command.ConnectionID, command.Strategy, command.Subject, command.ResetAt})
	digest := sha256.Sum256(semantic)
	if command.SemanticSHA256 != hex.EncodeToString(digest[:]) {
		return ErrCommand
	}
	id := [16]byte(digest[:16])
	id[6] = (id[6] & 0x0f) | 0x80
	id[8] = (id[8] & 0x3f) | 0x80
	if command.OperationID != fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]) {
		return ErrCommand
	}
	return nil
}
