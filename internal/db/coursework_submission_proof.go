package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"time"
)

func (v *submissionAuthorityInterval) current(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !v.initialized {
		return identity.ErrSessionStale
	}
	now := time.Now()
	if !v.requestDeadline.IsZero() && !now.Before(v.requestDeadline) {
		return context.DeadlineExceeded
	}
	if !now.Before(v.session) {
		return identity.ErrSessionStale
	}
	if !now.Before(v.security) {
		return identity.ErrSecurityUnavailable
	}
	if !v.scope.IsZero() && !now.Before(v.scope) {
		return identity.ErrForbidden
	}
	return nil
}

func submissionShorten(bound *time.Time, started, observed, expires time.Time) {
	// Anchor before the database observation, so response and commit waits consume the allowance.
	deadline := started.Add(expires.Sub(observed))
	if bound.IsZero() || deadline.Before(*bound) {
		*bound = deadline
	}
}

func submissionSecurityReceipt(proof securityHistory, session identity.Session, revision uint64, checked time.Time) bool {
	found := false
	successful := make(map[uint64]bool)
	for i := 0; i < len(proof.Records); i++ {
		evidence := proof.Records[i]
		if evidence.Kind != "security_snapshot" {
			continue
		}
		if evidence.Stage != "intent" || i+1 >= len(proof.Records) {
			return false
		}
		receipt := proof.Records[i+1]
		if receipt.OperationID != evidence.OperationID || receipt.Kind != evidence.Kind || receipt.Stage != "applied" {
			return false
		}
		i++
		var intent struct {
			OperationID string          `json:"operation_id"`
			Kind        string          `json:"kind"`
			ActorID     string          `json:"actor_id"`
			TargetID    string          `json:"target_id"`
			Epoch       int64           `json:"epoch"`
			RequestHash string          `json:"request_sha256"`
			Request     json.RawMessage `json:"request"`
		}
		var r struct {
			Issuer, Subject string
			Revision        uint64
			State           identity.SecurityState
			CheckedAt       time.Time `json:"checked_at"`
		}
		var applied struct {
			Epoch      int64           `json:"epoch"`
			IntentHash string          `json:"intent_sha256"`
			Result     json.RawMessage `json:"result"`
		}
		if json.Unmarshal(evidence.Body, &intent) != nil || json.Unmarshal(intent.Request, &r) != nil || json.Unmarshal(receipt.Body, &applied) != nil {
			return false
		}
		requestHash := sha256.Sum256(append([]byte("security_snapshot|||"), intent.Request...))
		if !canonicalID(evidence.OperationID) || intent.OperationID != evidence.OperationID || intent.Kind != evidence.Kind || intent.ActorID != "" || intent.TargetID != "" || intent.Epoch != proof.Epoch || applied.Epoch != proof.Epoch || proof.Epoch < 1 || intent.RequestHash != fmt.Sprintf("%x", requestHash) || applied.IntentHash != fmt.Sprintf("%x", sha256.Sum256(evidence.Body)) || r.Issuer == "" || r.Subject == "" || r.Revision == 0 || r.CheckedAt.IsZero() {
			return false
		}
		var result operationResult
		var fields map[string]json.RawMessage
		if json.Unmarshal(applied.Result, &result) != nil || json.Unmarshal(applied.Result, &fields) != nil {
			return false
		}
		if result.Error != "" {
			// These application failures roll back the domain savepoint without advancing a snapshot.
			if len(fields) != 1 || fields["error"] == nil || (result.Error != "session_stale" && result.Error != "not_found") {
				return false
			}
			continue
		}
		for field := range fields {
			if field != "account_id" && field != "revision" {
				return false
			}
		}
		if result.Revision != r.Revision {
			return false
		}
		if r.Issuer != session.Key.Issuer || r.Subject != session.Key.Subject {
			continue
		}
		if successful[r.Revision] || r.Revision > revision {
			return false
		}
		successful[r.Revision] = true
		if r.Revision < revision {
			continue
		}
		found = r.State.Exists && !r.State.Blocked && r.State.PasswordReset == session.PasswordResetBaseline && r.CheckedAt.Truncate(time.Microsecond).Equal(checked) && (result.AccountID == "" || result.AccountID == session.Account.ID)
		if !found {
			return false
		}
	}
	return found
}

func (v *submissionAuthorityInterval) arm() {
	end := submissionTransferUntil(v)
	if !v.requestDeadline.IsZero() && v.requestDeadline.Before(end) {
		end = v.requestDeadline
	}
	if v.cancel == nil || (!v.armedUntil.IsZero() && !end.Before(v.armedUntil)) {
		return
	}
	if v.timer != nil {
		v.timer.Stop()
	}
	v.armedUntil = end
	v.timer = time.AfterFunc(time.Until(end), v.cancel)
}

func submissionRequestContext(ctx context.Context, session identity.Session) (context.Context, context.CancelFunc) {
	end := time.Now().Add(15 * time.Second)
	for _, expiry := range []time.Time{session.AccessExpiresAt, session.AbsoluteExpiresAt, session.IdleExpiresAt} {
		if expiry.Before(end) {
			end = expiry
		}
	}
	return context.WithDeadline(ctx, end)
}
