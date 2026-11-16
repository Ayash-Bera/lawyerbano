package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

type securityHistory struct {
	Epoch   int64
	Records []recovery.Evidence
}

func (s *IdentityStore) history(ctx context.Context) (securityHistory, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (securityHistory, error) {
		var h securityHistory
		if err := tx.QueryRow(ctx, "SELECT epoch FROM app.recovery_barrier WHERE singleton").Scan(&h.Epoch); err != nil {
			return h, err
		}
		rows, err := tx.Query(ctx, "SELECT id,kind,intent_body,result_body,state FROM app.security_operations ORDER BY id LIMIT 501")
		if err != nil {
			return h, err
		}
		defer rows.Close()
		for rows.Next() {
			var id, kind, state string
			var intent, result []byte
			if err := rows.Scan(&id, &kind, &intent, &result, &state); err != nil {
				return h, err
			}
			if state != "confirmed" || len(h.Records) >= 1000 {
				return h, identity.ErrRecoveryUnavailable
			}
			var header struct {
				Epoch int64 `json:"epoch"`
			}
			if json.Unmarshal(intent, &header) != nil || header.Epoch != h.Epoch {
				return h, identity.ErrRecoveryUnavailable
			}
			receipt, _ := json.Marshal(map[string]any{"epoch": header.Epoch, "intent_sha256": fmt.Sprintf("%x", sha256.Sum256(intent)), "result": json.RawMessage(result)})
			h.Records = append(h.Records, recovery.Evidence{OperationID: id, Kind: kind, Stage: "intent", Body: intent}, recovery.Evidence{OperationID: id, Kind: kind, Stage: "applied", Body: receipt})
		}
		return h, rows.Err()
	})
}
func (s *IdentityStore) CheckHistory(ctx context.Context) error {
	if s.journal == nil {
		return identity.ErrRecoveryUnavailable
	}
	before, err := s.history(ctx)
	if err != nil {
		return identity.ErrRecoveryUnavailable
	}
	if err := s.journal.Verify(ctx, before.Epoch, before.Records); err != nil {
		return identity.ErrRecoveryUnavailable
	}
	after, err := s.history(ctx)
	if err != nil {
		return identity.ErrRecoveryUnavailable
	}
	a, _ := json.Marshal(before)
	b, _ := json.Marshal(after)
	if sha256.Sum256(a) != sha256.Sum256(b) {
		return identity.ErrRecoveryUnavailable
	}
	return nil
}
