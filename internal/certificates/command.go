package certificates

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

const MaxCommandGeneration int64 = 9007199254740991

// Body preserves the browser request bytes used by the independent receipt.
type CommandRequest struct {
	Change     Change
	Generation int64
	Body       string
}

func (c CommandRequest) Validate() error {
	if c.Change.Validate() != nil || c.Generation < 1 || c.Generation > MaxCommandGeneration || len(c.Body) == 0 || len(c.Body) > 16<<10 || !utf8.ValidString(c.Body) || !json.Valid([]byte(c.Body)) {
		return ErrValidation
	}
	return nil
}

type CommandHead struct {
	Channel     string `json:"channel"`
	Generation  int64  `json:"generation"`
	State       string `json:"state"`
	OperationID string `json:"operation_id,omitempty"`
}

type CommandRepository interface {
	ChangeCommand(context.Context, identity.Session, CommandRequest) (Receipt, error)
	CommandHead(context.Context, identity.Session, string) (CommandHead, error)
}
