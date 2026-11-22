package db

import (
	"context"
	"encoding/hex"
	"encoding/json"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
)

func encodeFinancialIntent(id, kind, actor, order string, epoch int64, digest [32]byte, body json.RawMessage) ([]byte, error) {
	if len(body) > 128<<10 || !json.Valid(body) {
		return nil, checkout.ErrValidation
	}
	intent, err := json.Marshal(map[string]any{"epoch": epoch, "operation_id": id, "kind": kind, "actor_id": actor, "order_id": order, "request_sha256": hex.EncodeToString(digest[:]), "request": body})
	if err != nil {
		return nil, err
	}
	if len(intent) > 128<<10 {
		return nil, checkout.ErrValidation
	}
	return intent, nil
}

func boundedFinancialResult(o financialOperation, result []byte) bool {
	o.Result = result
	return len(result) <= 128<<10 && json.Valid(result) && len(financeReceipt(o)) <= 128<<10
}

func (s *PaymentStore) advanceReviewProof(ctx context.Context, previous reviewProof, original financialOperation) (reviewProof, error) {
	next, err := s.prepareReviewProof(ctx, original.ID)
	if err != nil {
		return reviewProof{}, err
	}
	if !reviewTransition(previous, next, original) {
		return reviewProof{}, checkout.ErrRecovery
	}
	return next, nil
}

func reviewTransition(previous, next reviewProof, original financialOperation) bool {
	if !previous.verified || !next.verified || previous.own != next.own || original.ID != next.own || previous.security.Epoch != next.security.Epoch || previous.financial.Epoch != next.financial.Epoch || next.financial.Revision < previous.financial.Revision {
		return false
	}
	security := make(map[string]securityOriginal, len(next.security.Originals))
	for _, o := range next.security.Originals {
		if _, ok := security[o.ID]; ok {
			return false
		}
		security[o.ID] = o
	}
	for _, o := range previous.security.Originals {
		current, ok := security[o.ID]
		if !ok || !sameRecoveryHistory(o, current) {
			return false
		}
		delete(security, o.ID)
	}
	for _, o := range security {
		if o.State != "confirmed" || !originalIntentBinding(o.Intent, o.ID, o.Kind, o.ActorID, o.TargetID, "target_id", next.security.Epoch, o.Hash) {
			return false
		}
	}
	financial := make(map[string]financialOperation, len(next.financial.Operations))
	for _, o := range next.financial.Operations {
		if _, ok := financial[o.ID]; ok {
			return false
		}
		financial[o.ID] = o
	}
	current, ok := financial[original.ID]
	if !ok || !sameRecoveryHistory(original, current) {
		return false
	}
	for _, o := range previous.financial.Operations {
		if o.ID == original.ID {
			if o.Kind != original.Kind || o.ActorID != original.ActorID || o.OrderID != original.OrderID || o.Epoch != original.Epoch || !sameRecoveryHistory(o.Intent, original.Intent) || !sameRecoveryHistory(o.Hash, original.Hash) {
				return false
			}
			switch o.State {
			case "prepared":
				if original.State == "prepared" {
					if !sameRecoveryHistory(o.Result, original.Result) {
						return false
					}
				} else if original.State != "confirmed" || !boundedFinancialResult(original, original.Result) {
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
			continue
		}
		current, ok := financial[o.ID]
		if !ok || !sameRecoveryHistory(o, current) {
			return false
		}
		delete(financial, o.ID)
	}
	delete(financial, original.ID)
	for _, o := range financial {
		if o.State != "confirmed" || !originalIntentBinding(o.Intent, o.ID, o.Kind, o.ActorID, o.OrderID, "order_id", o.Epoch, o.Hash) {
			return false
		}
	}
	return true
}

func originalIntentBinding(raw []byte, id, kind, actor, resource, resourceField string, epoch int64, hash []byte) bool {
	var in struct {
		ID      string `json:"operation_id"`
		Kind    string `json:"kind"`
		Actor   string `json:"actor_id"`
		Order   string `json:"order_id"`
		Target  string `json:"target_id"`
		Epoch   int64  `json:"epoch"`
		Request string `json:"request_sha256"`
	}
	if json.Unmarshal(raw, &in) != nil || in.ID != id || in.Kind != kind || in.Actor != actor || in.Epoch != epoch || len(hash) != 32 || in.Request != hex.EncodeToString(hash) {
		return false
	}
	if resourceField == "order_id" {
		return in.Order == resource
	}
	return resourceField == "target_id" && in.Target == resource
}
