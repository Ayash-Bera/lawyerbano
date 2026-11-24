package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/jackc/pgx/v5"
)

// The callback may read current publication/session rows in this transaction.
// It must not perform external effects or retain the transaction-bound reader.
func (s *MediaStore) WithVerifiedSourceRead(parent context.Context, ref media.SourceVerificationReference, fn func(context.Context, pgx.Tx, media.SourceVerifiedReader) error) error {
	if parent == nil || fn == nil || !mediaSourceReferenceValid(ref) {
		return media.ErrValidation
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	if err := s.mediaInput(ctx); err != nil {
		return err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return fmt.Errorf("verify source financial history: %w", err)
	}
	proof, err := s.live.proof(ctx, "", "")
	if err != nil {
		return fmt.Errorf("verify source original history: %w", err)
	}
	err = withTxErr(ctx, s.live.pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx, anchors, err := s.mediaSourcePrepareAnchors(ctx, tx, ref)
		if err != nil {
			return err
		}
		load := func(ctx context.Context) (media.VerifiedSourceProof, error) {
			if err := s.mediaSourceCheckAnchors(ctx, tx, ref, anchors); err != nil {
				return media.VerifiedSourceProof{}, err
			}
			if err := s.live.checkProof(ctx, tx, proof); err != nil {
				return media.VerifiedSourceProof{}, err
			}
			if err := s.mediaSourceCheckAnchors(ctx, tx, ref, anchors); err != nil {
				return media.VerifiedSourceProof{}, err
			}
			state, err := s.mediaStateAt(ctx, tx, ref.TaskID, "", learning)
			if err != nil {
				return media.VerifiedSourceProof{}, err
			}
			out, err := mediaVerifiedSourceAt(ctx, tx, state, ref, proof.History.Epoch)
			if err != nil {
				return media.VerifiedSourceProof{}, err
			}
			if _, err = s.mediaPlanAuthority(ctx, tx, state.Request.Plan, state.Request.Work, learning); err != nil {
				return media.VerifiedSourceProof{}, err
			}
			if err = s.live.checkProof(ctx, tx, proof); err != nil {
				return media.VerifiedSourceProof{}, err
			}
			if err = checkLiveDelivery(ctx, tx); err != nil {
				return media.VerifiedSourceProof{}, err
			}
			if err = s.mediaSourceCheckAnchors(ctx, tx, ref, anchors); err != nil {
				return media.VerifiedSourceProof{}, err
			}
			return out, ctx.Err()
		}
		return mediaVerifiedSourceRead(ctx, tx, ref, load, fn)
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("read verified source transaction: %w", err)
	}
	return nil
}

func mediaSourceReferenceValid(ref media.SourceVerificationReference) bool {
	return canonicalID(ref.TaskID) && canonicalID(ref.ResultOperationID) && canonicalID(ref.WriteOperationID) &&
		mediaHexHash(ref.ResultSHA256) && mediaHexHash(ref.WriteReceiptSHA256)
}

func mediaHexHash(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && hex.EncodeToString(b) == s
}

type mediaSourceReadTx struct {
	mu       sync.Mutex
	active   bool
	ctx      context.Context
	original media.VerifiedSourceProof
	load     func(context.Context) (media.VerifiedSourceProof, error)
}

func (r *mediaSourceReadTx) ReadVerifiedSource(ctx context.Context, ref media.SourceVerificationReference) (media.VerifiedSourceProof, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.active || ctx == nil || ref != r.original.Reference {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	if err := ctx.Err(); err != nil {
		return media.VerifiedSourceProof{}, err
	}
	if err := r.ctx.Err(); err != nil {
		return media.VerifiedSourceProof{}, err
	}
	out, err := r.load(r.ctx)
	if err != nil {
		return media.VerifiedSourceProof{}, err
	}
	if err = ctx.Err(); err != nil {
		return media.VerifiedSourceProof{}, err
	}
	if err = r.ctx.Err(); err != nil {
		return media.VerifiedSourceProof{}, err
	}
	if !mediaSameSourceProof(r.original, out) {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	return out, nil
}

func mediaSameSourceProof(a, b media.VerifiedSourceProof) bool {
	if b.CheckedAt.Before(a.CheckedAt) || b.CheckedAt.IsZero() {
		return false
	}
	a.CheckedAt = b.CheckedAt
	return a == b
}

func mediaVerifiedSourceRead(ctx context.Context, tx pgx.Tx, ref media.SourceVerificationReference, load func(context.Context) (media.VerifiedSourceProof, error), fn func(context.Context, pgx.Tx, media.SourceVerifiedReader) error) error {
	if ctx == nil || load == nil || fn == nil || !mediaSourceReferenceValid(ref) {
		return media.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	original, err := load(ctx)
	if err != nil {
		return err
	}
	if original.Reference != ref || !original.Confirmed || original.Held || original.CheckedAt.IsZero() {
		return media.ErrRecovery
	}
	reader := &mediaSourceReadTx{active: true, ctx: ctx, original: original, load: load}
	defer func() { reader.mu.Lock(); reader.active = false; reader.mu.Unlock() }()
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = fn(ctx, tx, reader); err != nil {
		return err
	}
	_, err = reader.ReadVerifiedSource(ctx, ref)
	return err
}

func mediaVerifiedSourceAt(ctx context.Context, tx pgx.Tx, state mediaState, ref media.SourceVerificationReference, epoch int64) (media.VerifiedSourceProof, error) {
	chain, err := mediaChainAt(ctx, tx, ref.TaskID)
	if err != nil {
		return media.VerifiedSourceProof{}, fmt.Errorf("read original source chain: %w", err)
	}
	if len(chain) < 4 || chain[0].Plan != state.Request.Plan {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	var begin *mediaRequest
	for i := range chain {
		if chain[i].Work.Transfer != nil && chain[i].Work.Transfer.Step == media.TransferBegin {
			if begin != nil {
				return media.VerifiedSourceProof{}, media.ErrRecovery
			}
			begin = &chain[i]
		}
	}
	if begin == nil {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return media.VerifiedSourceProof{}, err
	}
	load := func(r mediaRequest) (mediaState, error) {
		claim, err := mediaClaimAt(ctx, tx, r, "", now)
		if err != nil {
			return mediaState{}, err
		}
		result, err := mediaResultAt(ctx, tx, r, claim, "", now)
		return mediaState{Request: r, Work: r.Work, Claim: claim, Result: result}, err
	}
	first, err := load(*begin)
	if err != nil {
		return media.VerifiedSourceProof{}, err
	}
	complete, err := load(chain[1])
	if err != nil {
		return media.VerifiedSourceProof{}, err
	}
	if state.Request.Work.Verification == nil || first.Work.Transfer == nil {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	v := state.Request.Work.Verification
	var receipt, verification string
	var raw, hash []byte
	var hold uint64
	err = tx.QueryRow(ctx, `SELECT s.receipt_operation_id,s.verification_operation_id,s.body,s.body_sha256,b.hold_revision
 FROM app.media_sources s JOIN app.media_recording_parts p ON p.source_id=s.id AND p.source_generation=s.source_generation
 JOIN app.media_recordings r ON r.id=p.recording_id JOIN app.media_retention_batches b ON b.batch_id=r.batch_id
 WHERE p.id=$1 AND r.id=$2 AND r.batch_id=$3 AND NOT r.removed
 AND s.environment=$4 AND s.source_key=$5 AND s.source_generation=$6`,
		v.PartID, v.RecordingID, state.Work.BatchID, v.Object.Object.Environment, v.Object.Object.SourceKey, v.Object.Object.Generation).Scan(&receipt, &verification, &raw, &hash, &hold)
	if err != nil {
		return media.VerifiedSourceProof{}, fmt.Errorf("read original source projection: %w", err)
	}
	var stored mediaSourceBody
	if receipt != complete.Request.Plan.ResultID || verification != state.Request.Plan.ResultID ||
		!bytes.Equal(hash, hashBytes(raw)) || json.Unmarshal(raw, &stored) != nil || !bytes.Equal(raw, scheduleJSON(stored)) ||
		stored.Object != v.Object.Object || stored.File != first.Work.Transfer.File || stored.DiscoveryTaskID != first.Request.Plan.PredecessorID {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	out, err := mediaVerifiedSourceAssociation(state, first, complete, ref, epoch, hold, now)
	if err != nil {
		return media.VerifiedSourceProof{}, err
	}
	if err = ctx.Err(); err != nil {
		return media.VerifiedSourceProof{}, err
	}
	return out, nil
}

func mediaVerifiedSourceAssociation(state, first, complete mediaState, ref media.SourceVerificationReference, epoch int64, hold uint64, now time.Time) (media.VerifiedSourceProof, error) {
	v, result := state.Request.Work.Verification, state.Result
	b, c := first.Request.Work.Transfer, complete.Request.Work.Transfer
	if !mediaSourceReferenceValid(ref) || epoch < 1 || epoch > 9007199254740991 || hold < 1 || hold > 9007199254740991 || now.IsZero() ||
		v == nil || result == nil || result.Verification == nil || state.Readback == nil || !state.Readback.Confirmed ||
		b == nil || b.Step != media.TransferBegin || c == nil || c.Step != media.TransferComplete || first.Claim == nil || complete.Claim == nil ||
		first.Result == nil || first.Result.Transfer == nil || complete.Result == nil || complete.Result.Transfer == nil || complete.Result.Transfer.Completed == nil {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	if mediaValidateResult(state.Request, nil, *result, now) != nil || mediaValidateResult(first.Request, first.Claim, *first.Result, now) != nil ||
		mediaValidateResult(complete.Request, complete.Claim, *complete.Result, now) != nil ||
		state.Request.Work.TaskID != ref.TaskID || state.Request.Plan.ResultID != ref.ResultOperationID ||
		state.Request.Plan.PredecessorID != complete.Request.Work.TaskID || state.Request.Plan.PredecessorResultID != complete.Request.Plan.ResultID ||
		state.Request.Plan.RootID != first.Request.Plan.RootID || state.Request.Work.OperationID != first.Request.Work.OperationID ||
		state.Request.Work.Authority != first.Request.Work.Authority || state.Request.Work.BatchID != first.Request.Work.BatchID ||
		first.Claim.MutationID != ref.WriteOperationID || first.Request.Work.MutationOperationID != ref.WriteOperationID ||
		b.Object != v.Object.Object || c.Object != b.Object || *complete.Result.Transfer.Completed != v.Object ||
		c.Upload == nil || *c.Upload != first.Result.Transfer.Upload || complete.Result.Transfer.Upload != *c.Upload ||
		complete.Result.Transfer.ManifestSHA256 != v.ManifestSHA256 || !reflect.DeepEqual(c.RetainedParts, v.Parts) ||
		!reflect.DeepEqual(result.Verification.Checkpoint, state.Readback.Checkpoint) || state.Readback.Checkpoint.VerifiedOffset != v.Object.Size {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	body, err := mediaResultBody(*result)
	if err != nil || !bytes.Equal(body, state.Request.ResultBody) || hex.EncodeToString(hashBytes(body)) != ref.ResultSHA256 {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	write := media.SourceWriteReceipt{Intent: media.UploadIntent{Version: 1, Object: b.Object, DispatchID: first.Claim.MutationID}, Receipt: v.Object}
	if mediaDigest(write) != ref.WriteReceiptSHA256 {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	return media.VerifiedSourceProof{Reference: ref, Write: write, Object: result.Verification.Source,
		ReadbackBytes: state.Readback.Checkpoint.VerifiedOffset, ReadbackSHA256: state.Readback.Checkpoint.PrefixSHA256,
		ReadbackResultSHA256: ref.ResultSHA256, RecoveryEpoch: uint64(epoch), HoldRevision: hold, Confirmed: true, CheckedAt: now}, nil
}
