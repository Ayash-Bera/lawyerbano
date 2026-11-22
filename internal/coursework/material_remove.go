package coursework

import (
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type MaterialRemovalRepository interface {
	RemoveMaterial(context.Context, identity.Session, string, string, uint64) (Operation, error)
}
