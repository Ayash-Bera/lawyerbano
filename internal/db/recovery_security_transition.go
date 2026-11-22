package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

const boundedSecurityColumns = "id,kind,coalesce(actor_id::text,''),coalesce(target_id::text,''),request_hash,CASE WHEN octet_length(intent_body)<=131072 THEN intent_body END,CASE WHEN octet_length(result_body)<=131072 THEN result_body END,state,result_body IS NULL,coalesce(octet_length(result_body),0)"

func scanSecurityOriginal(row pgx.Row) (operation, error) {
	var o operation
	var resultNull bool
	var resultBytes int64
	if err := row.Scan(&o.ID, &o.Kind, &o.ActorID, &o.TargetID, &o.Hash, &o.Intent, &o.Result, &o.State, &resultNull, &resultBytes); err != nil {
		return o, err
	}
	if resultBytes > 128<<10 || resultBytes != int64(len(o.Result)) || (o.State == "prepared" && !resultNull) {
		return o, identity.ErrRecoveryUnavailable
	}
	var header struct {
		Epoch int64 `json:"epoch"`
	}
	if json.Unmarshal(o.Intent, &header) != nil || header.Epoch < 1 {
		return o, identity.ErrRecoveryUnavailable
	}
	o.Epoch = header.Epoch
	return o, nil
}

func encodeSecurityIntent(id, kind, actor, target string, epoch int64, hash [32]byte, body json.RawMessage) ([]byte, error) {
	if !json.Valid(body) || len(body) > 128<<10 {
		return nil, ErrOperation
	}
	raw, err := json.Marshal(map[string]any{"operation_id": id, "kind": kind, "actor_id": actor, "target_id": target, "epoch": epoch, "request_sha256": hex.EncodeToString(hash[:]), "request": body})
	if err != nil || len(raw) > 128<<10 {
		return nil, ErrOperation
	}
	return raw, nil
}

func securityReceipt(o operation) []byte {
	hash := sha256.Sum256(o.Intent)
	raw, _ := json.Marshal(map[string]any{"epoch": o.Epoch, "intent_sha256": hex.EncodeToString(hash[:]), "result": json.RawMessage(o.Result)})
	return raw
}

func boundedSecurityResult(o operation) bool {
	return json.Valid(o.Result) && len(o.Result) <= 128<<10 && len(securityReceipt(o)) <= 128<<10
}

func sameSecurityMetadata(a, b operation) bool {
	a.State, b.State = "", ""
	a.Result, b.Result = nil, nil
	return sameRecoveryHistory(a, b)
}

func (s *IdentityStore) advanceSecurityProof(ctx context.Context, previous securityProof, original operation) (securityProof, error) {
	next, err := s.prepareSecurityProof(ctx, original.ID)
	if err != nil {
		return securityProof{}, err
	}
	if !securityTransition(previous, next, original) {
		return securityProof{}, identity.ErrRecoveryUnavailable
	}
	return next, nil
}

func securityTransition(previous, next securityProof, original operation) bool {
	if !previous.verified || !next.verified || previous.own != next.own || next.own != original.ID || previous.history.Epoch != next.history.Epoch || original.Epoch != next.history.Epoch {
		return false
	}
	current := make(map[string]operation, len(next.history.Originals))
	for _, o := range next.history.Originals {
		if _, ok := current[o.ID]; ok {
			return false
		}
		current[o.ID] = o
	}
	got, ok := current[original.ID]
	if !ok || !sameRecoveryHistory(got, original) {
		return false
	}
	for _, o := range previous.history.Originals {
		if o.ID == original.ID {
			if !sameSecurityMetadata(o, original) {
				return false
			}
			switch o.State {
			case "prepared":
				if original.State == "prepared" {
					if !sameRecoveryHistory(o.Result, original.Result) {
						return false
					}
				} else if original.State != "applied" || !boundedSecurityResult(original) {
					return false
				}
			case "applied":
				if (original.State != "applied" && original.State != "confirmed") || !sameRecoveryHistory(o.Result, original.Result) {
					return false
				}
			case "confirmed":
				if !sameRecoveryHistory(o, original) {
					return false
				}
			default:
				return false
			}
		} else if got, ok := current[o.ID]; !ok || !sameRecoveryHistory(o, got) {
			return false
		}
		delete(current, o.ID)
	}
	delete(current, original.ID)
	for _, o := range current {
		if o.State != "confirmed" || !originalIntentBinding(o.Intent, o.ID, o.Kind, o.ActorID, o.TargetID, "target_id", o.Epoch, o.Hash) {
			return false
		}
	}
	return true
}
