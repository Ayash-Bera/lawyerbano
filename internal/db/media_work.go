package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/jackc/pgx/v5"
)

var _ media.WorkRepository = (*MediaStore)(nil)

func (s *MediaStore) ClaimDispatch(ctx context.Context, work media.Work) (media.Dispatch, error) {
	if err := s.mediaInput(ctx); err != nil {
		return media.Dispatch{}, err
	}
	if !canonicalID(work.TaskID) || !canonicalID(work.MutationOperationID) {
		return media.Dispatch{}, media.ErrValidation
	}
	if work.Stage != media.StageEncoding && (work.Stage != media.StageTransfer || work.Transfer == nil || work.Transfer.Step == media.TransferPart) {
		return media.Dispatch{}, media.ErrUnavailable
	}
	var request mediaRequest
	var claim mediaClaim
	created := false
	err := s.mediaRead(ctx, work.TaskID, work.MutationOperationID, func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if err := mediaCallerWork(work, state); err != nil {
			return err
		}
		if state.Claim == nil && (work.Dispatched || work.Reconciliation || state.Result != nil) {
			return media.ErrConflict
		}
		request = state.Request
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return err
		}
		candidate, err := mediaClaimFromBody(request, now)
		if err != nil {
			return err
		}
		if candidate != nil {
			claim = *candidate
			return nil
		}
		decision, err := mediaCapacityDecisionAt(ctx, tx, request, now, nil)
		if err != nil {
			return err
		}
		if decision != nil && len(decision.Blocked) > 0 {
			if err = mediaRequireDelivery(ctx, tx, request.Work); err != nil {
				return err
			}
		}
		claim = mediaClaim{2, work.TaskID, work.MutationOperationID, work.RequestSHA256, mediaDigest(request.Plan), now, decision}
		body := scheduleJSON(claim)
		tag, err := tx.Exec(ctx, "UPDATE app.media_work_requests SET claim_body=$2,claim_body_sha256=$3 WHERE task_id=$1 AND claim_body IS NULL", work.TaskID, body, hashBytes(body))
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return media.ErrRecovery
		}
		created = true
		return nil
	})
	if err != nil {
		return media.Dispatch{}, err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return media.Dispatch{}, mediaError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		state, err := s.mediaStateAt(ctx, tx, work.TaskID, work.MutationOperationID, learning)
		if err != nil {
			return live.Authority{}, err
		}
		if state.Request.Plan != request.Plan || !bytes.Equal(state.Request.ClaimBody, scheduleJSON(claim)) {
			return live.Authority{}, media.ErrRecovery
		}
		if created && claim.Capacity != nil {
			if len(claim.Capacity.Blocked) > 0 {
				if err = mediaRequireDelivery(ctx, tx, request.Work); err != nil {
					return live.Authority{}, err
				}
			}
			if _, err = mediaCapacityDecisionAt(ctx, tx, state.Request, state.Work.CheckedAt, claim.Capacity); err != nil {
				return live.Authority{}, err
			}
		}
		return state.Work.Authority, nil
	}
	winner := false
	_, err = s.live.critical(ctx, liveCommand{ID: work.MutationOperationID, Kind: "media_dispatch", ActorID: request.Work.Authority.AccountID, ResourceKind: "media_task", ResourceID: work.TaskID, Payload: claim}, auth,
		func(ctx context.Context, tx pgx.Tx) error {
			body := scheduleJSON(claim)
			_, err := tx.Exec(ctx, "INSERT INTO app.media_work_claims(operation_id,task_id,mutation_id,claimed_at,body,body_sha256) VALUES($1,$2,$1,$3,$4,$5)", work.MutationOperationID, work.TaskID, claim.ClaimedAt, body, hashBytes(body))
			if err == nil {
				winner = created
			}
			return err
		}, func(ctx context.Context, tx pgx.Tx) (any, error) { return claim, nil })
	if err != nil {
		return media.Dispatch{}, mediaError(err)
	}
	state, err := s.mediaReadStateFinal(ctx, work.TaskID, "", nil, func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if winner && claim.Capacity != nil {
			if len(claim.Capacity.Blocked) > 0 {
				if err := mediaRequireDelivery(ctx, tx, request.Work); err != nil {
					return err
				}
			}
			_, err := mediaCapacityDecisionAt(ctx, tx, state.Request, state.Work.CheckedAt, claim.Capacity)
			return err
		}
		return nil
	})
	if err != nil {
		return media.Dispatch{}, err
	}
	current := state.Work
	if !current.Dispatched {
		return media.Dispatch{}, media.ErrRecovery
	}
	current.Reconciliation = !winner
	dispatch := media.Dispatch{Work: current, Claimed: winner}
	if media.ValidateDispatch(work, dispatch, current.CheckedAt) != nil {
		return media.Dispatch{}, media.ErrRecovery
	}
	return dispatch, nil
}

func mediaProgressID(r mediaRequest, claim mediaClaim, kind string, body []byte) string {
	return mediaDigest(struct{ Domain, Task, Plan, Claim, Request, Body string }{
		"media-progress:" + kind + ":v2", r.Work.TaskID, r.Work.OperationID, claim.MutationID, r.Work.RequestSHA256, hex.EncodeToString(hashBytes(body))})
}

func mediaAppendProgress(ctx context.Context, tx pgx.Tx, state mediaState, kind string, body []byte, at time.Time, manifest string) error {
	if state.Claim == nil || state.Work.Transfer == nil || len(body) > mediaBodyLimit {
		return media.ErrValidation
	}
	id := mediaProgressID(state.Request, *state.Claim, kind, body)
	var existing []byte
	err := tx.QueryRow(ctx, "SELECT body FROM app.media_source_progress WHERE id=$1", id).Scan(&existing)
	if err == nil {
		if !bytes.Equal(existing, body) {
			return media.ErrConflict
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var count, total int
	if err = tx.QueryRow(ctx, "SELECT count(*),coalesce(sum(octet_length(body)),0) FROM app.media_source_progress WHERE task_id=$1", state.Work.TaskID).Scan(&count, &total); err != nil {
		return err
	}
	if count >= 512 || total+len(body) > 16<<20 {
		return media.ErrRecovery
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.media_source_progress(id,task_id,kind,claim_operation_id,claim_task_id,request_sha256,step,part_number,operation_id,object_sha256,manifest_sha256,observed_at,body,body_sha256)
 VALUES($1,$2,$3,$4,$2,$5,$6,0,$7,$8,nullif($9,''),$10,$11,$12)`,
		id, state.Work.TaskID, kind, state.Claim.MutationID, state.Work.RequestSHA256, string(state.Work.Transfer.Step), state.Work.OperationID,
		mediaDigest(state.Work.Transfer.Object), manifest, at, body, hashBytes(body))
	return err
}

func (s *MediaStore) RecordCheckpoint(ctx context.Context, work media.Work, checkpoint media.TransferCheckpoint) error {
	if err := s.mediaInput(ctx); err != nil {
		return err
	}
	return s.mediaRead(ctx, work.TaskID, "", func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if err := mediaCallerWork(work, state); err != nil {
			return err
		}
		if state.Claim == nil {
			return media.ErrRecovery
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return err
		}
		if err = mediaValidateCheckpoint(mediaValidationWork(state.Request, state.Claim), checkpoint, now); err != nil {
			return err
		}
		return mediaAppendProgress(ctx, tx, state, "checkpoint", scheduleJSON(checkpoint), checkpoint.ObservedAt, checkpoint.ManifestSHA256)
	})
}

func (s *MediaStore) RecordResult(ctx context.Context, work media.Work, result media.Result) error {
	if err := s.mediaInput(ctx); err != nil {
		return err
	}
	if !canonicalID(work.TaskID) {
		return media.ErrValidation
	}
	body, err := mediaResultBody(result)
	if err != nil {
		return err
	}
	provisional := result.Outcome == media.OutcomeUnknown || result.Outcome == media.OutcomeHeld
	if result.Outcome == media.OutcomeRejected {
		return media.ErrValidation
	}
	own := mediaKey("result", work.TaskID, nil)
	if provisional {
		own = ""
	}
	var request mediaRequest
	var evidence mediaEvidence
	err = s.mediaRead(ctx, work.TaskID, own, func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if err := mediaCallerWork(work, state); err != nil {
			return err
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return err
		}
		if provisional {
			if state.Work.Probe != nil {
				if e := mediaRequireDelivery(ctx, tx, state.Work); e != nil {
					return e
				}
			}
			if state.Request.Work.Encoding != nil && state.Claim != nil && result.ObservedAt.Before(state.Claim.ClaimedAt) {
				if result.Capacity == nil || mediaCapacityAt(ctx, tx, state.Request, *result.Capacity) != nil {
					return media.ErrRecovery
				}
				state.Claim = nil
			}
			if err = mediaValidateObservation(state.Request, state.Claim, result, now); err != nil {
				return err
			}
			if state.Work.Transfer != nil {
				return mediaAppendProgress(ctx, tx, state, "observation", body, result.ObservedAt, "")
			}
			return mediaAppendObservation(ctx, tx, state, result, body)
		}
		if state.Work.Probe != nil {
			if e := mediaRequireDelivery(ctx, tx, state.Work); e != nil {
				return e
			}
			resolved, e := s.mediaProbeResolvedAt(ctx, tx, state, "")
			if e != nil {
				return e
			}
			body, e = mediaProbeResultBody(result, resolved)
			if e != nil {
				return e
			}
		}
		if len(state.Request.ResultBody) > 0 && !bytes.Equal(body, state.Request.ResultBody) {
			return media.ErrConflict
		}
		if err = mediaValidateResult(state.Request, state.Claim, result, now); err != nil {
			return err
		}
		if work.Stage == media.StageDiscovery {
			if err = sourceCheckInventoryAt(ctx, tx, state.Request, result); err != nil {
				return err
			}
		}
		if result.Verification != nil && (state.Readback == nil || !state.Readback.Confirmed || !bytes.Equal(scheduleJSON(result.Verification.Checkpoint), state.Readback.Raw)) {
			return media.ErrRecovery
		}
		request = state.Request
		evidence = mediaBoundEvidence(request, state.Claim, "", body)
		if len(request.ResultBody) == 0 {
			tag, err := tx.Exec(ctx, "UPDATE app.media_work_requests SET result_body=$2,result_body_sha256=$3 WHERE task_id=$1 AND result_body IS NULL", work.TaskID, body, hashBytes(body))
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return media.ErrRecovery
			}
		}
		return nil
	})
	if err != nil || provisional {
		return err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return mediaError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		state, err := s.mediaStateAt(ctx, tx, work.TaskID, own, learning)
		if err != nil {
			return live.Authority{}, err
		}
		if state.Request.Plan != request.Plan || !bytes.Equal(state.Request.ResultBody, body) || mediaBoundEvidence(state.Request, state.Claim, "", body) != evidence {
			return live.Authority{}, media.ErrRecovery
		}
		if work.Stage == media.StageDiscovery {
			if err = sourceCheckInventoryAt(ctx, tx, state.Request, result); err != nil {
				return live.Authority{}, err
			}
		}
		if result.Verification != nil && (state.Readback == nil || !state.Readback.Confirmed || !bytes.Equal(state.Readback.Raw, scheduleJSON(result.Verification.Checkpoint))) {
			return live.Authority{}, media.ErrRecovery
		}
		return state.Work.Authority, nil
	}
	_, err = s.live.critical(ctx, liveCommand{ID: request.Plan.ResultID, Kind: "media_result", ActorID: request.Work.Authority.AccountID, ResourceKind: "media_task", ResourceID: work.TaskID, Payload: evidence}, auth,
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "INSERT INTO app.media_work_results(operation_id,task_id,observed_at,body,body_sha256) VALUES($1,$2,$3,$4,$5)", request.Plan.ResultID, work.TaskID, result.ObservedAt, body, hashBytes(body))
			return err
		}, func(ctx context.Context, tx pgx.Tx) (any, error) {
			if err := mediaApplyResult(ctx, tx, request, result); err != nil {
				return nil, err
			}
			return evidence, nil
		})
	if err != nil {
		return mediaError(err)
	}
	if work.Stage == media.StageProbe {
		return s.mediaRead(ctx, work.TaskID, "", func(ctx context.Context, tx pgx.Tx, state mediaState) error {
			if state.Result == nil || !bytes.Equal(state.Request.ResultBody, body) {
				return media.ErrRecovery
			}
			if err := mediaRequireDelivery(ctx, tx, state.Work); err != nil {
				return err
			}
			p := state.Work.Probe
			tag, err := tx.Exec(ctx, "UPDATE app.media_assets SET probe_operation_id=$3 WHERE part_id=$1 AND generation=$2 AND observation_operation_id=$4 AND (probe_operation_id IS NULL OR probe_operation_id=$3)", p.Input.Binding.PartID, p.Input.Binding.Generation, state.Request.Plan.ResultID, state.Request.Plan.PredecessorResultID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return media.ErrRecovery
			}
			return nil
		})
	}
	return nil
}

func mediaApplyResult(ctx context.Context, tx pgx.Tx, r mediaRequest, result media.Result) error {
	if result.Outcome != media.OutcomeObserved {
		return nil
	}
	if result.Stage == media.StageDiscovery {
		return sourceApplyInventory(ctx, tx, r, result)
	}
	if result.Asset != nil || result.Reconcile != nil && result.Reconcile.Asset != nil {
		return mediaApplyAsset(ctx, tx, r, result)
	}
	var object media.ObjectSpec
	column := ""
	if result.Transfer != nil && result.Transfer.Step == media.TransferComplete {
		object = result.Transfer.Object
		column = "receipt_operation_id"
	}
	if result.Verification != nil {
		object = result.Verification.Source.Receipt.Object
		column = "verification_operation_id"
	}
	if column == "" {
		return nil
	}
	query := "UPDATE app.media_sources SET " + column + "=$4 WHERE environment=$1 AND source_key=$2 AND source_generation=$3 AND (" + column + " IS NULL OR " + column + "=$4)"
	args := []any{object.Environment, object.SourceKey, object.Generation, r.Plan.ResultID}
	if column == "verification_operation_id" {
		query += " AND receipt_operation_id=$5"
		args = append(args, r.Plan.PredecessorResultID)
	}
	tag, err := tx.Exec(ctx, query, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return media.ErrRecovery
	}
	return nil
}

func (s *MediaStore) RecordReadback(ctx context.Context, work media.Work, checkpoint media.ReadbackCheckpoint) error {
	if err := s.mediaInput(ctx); err != nil {
		return err
	}
	if !canonicalID(work.TaskID) {
		return media.ErrValidation
	}
	own := mediaKey("readback", work.TaskID, checkpoint.VerifiedOffset)
	var retained mediaReadback
	var request mediaRequest
	var evidence mediaEvidence
	err := s.mediaRead(ctx, work.TaskID, own, func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if err := mediaCallerWork(work, state); err != nil {
			return err
		}
		v := state.Request.Work.Verification
		if v == nil {
			return media.ErrValidation
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return err
		}
		if media.ValidateReadback(v.Object, v.ManifestSHA256, checkpoint, now) != nil || checkpoint.ObservedAt.Before(state.Request.Work.CheckedAt) ||
			checkpoint.VerifiedOffset != v.Object.Size && checkpoint.VerifiedOffset%media.ReadbackReceiptBytes != 0 {
			return media.ErrValidation
		}
		body := scheduleJSON(checkpoint)
		existing, e := mediaReadbackAt(ctx, tx, work.TaskID, checkpoint.VerifiedOffset)
		if e == nil {
			if !bytes.Equal(existing.Raw, body) {
				return media.ErrConflict
			}
			retained = existing
		} else if errors.Is(e, pgx.ErrNoRows) {
			previous := ""
			offset := int64(0)
			if state.Readback != nil {
				if !state.Readback.Confirmed {
					return media.ErrRecovery
				}
				previous = state.Readback.OperationID
				offset = state.Readback.Checkpoint.VerifiedOffset
				if checkpoint.ObservedAt.Before(state.Readback.Checkpoint.ObservedAt) {
					return media.ErrValidation
				}
			}
			if checkpoint.VerifiedOffset != min(offset+media.ReadbackReceiptBytes, v.Object.Size) || checkpoint.VerifiedOffset <= offset {
				return media.ErrValidation
			}
			retained = mediaReadback{OperationID: own, PreviousID: previous, Checkpoint: checkpoint, Raw: body}
			_, err = tx.Exec(ctx, `INSERT INTO app.media_readback_checkpoints(task_id,verified_offset,object_sha256,manifest_sha256,state_format,state_sha256,prefix_sha256,observed_at,body,body_sha256,operation_id,previous_operation_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,nullif($12,'')::uuid)`,
				work.TaskID, checkpoint.VerifiedOffset, mediaDigest(checkpoint.Object), checkpoint.ManifestSHA256, checkpoint.StateFormat, checkpoint.StateSHA256, checkpoint.PrefixSHA256,
				checkpoint.ObservedAt, body, hashBytes(body), own, previous)
			if err != nil {
				return err
			}
		} else {
			return e
		}
		request = state.Request
		evidence = mediaBoundEvidence(request, nil, retained.PreviousID, body)
		return nil
	})
	if err != nil {
		return err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return mediaError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		state, err := s.mediaStateAt(ctx, tx, work.TaskID, own, learning)
		if err != nil {
			return live.Authority{}, err
		}
		saved, err := mediaReadbackAt(ctx, tx, work.TaskID, checkpoint.VerifiedOffset)
		if err != nil || state.Request.Plan != request.Plan || saved.OperationID != own || saved.PreviousID != retained.PreviousID || !bytes.Equal(saved.Raw, retained.Raw) {
			return live.Authority{}, media.ErrRecovery
		}
		return state.Work.Authority, nil
	}
	_, err = s.live.critical(ctx, liveCommand{ID: own, Kind: "media_readback", ActorID: request.Work.Authority.AccountID, ResourceKind: "media_task", ResourceID: work.TaskID, Payload: evidence}, auth,
		func(ctx context.Context, tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, "UPDATE app.media_readback_checkpoints SET receipt_operation_id=$3 WHERE task_id=$1 AND verified_offset=$2 AND operation_id=$3 AND receipt_operation_id IS NULL", work.TaskID, checkpoint.VerifiedOffset, own)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return media.ErrRecovery
			}
			return nil
		}, func(ctx context.Context, tx pgx.Tx) (any, error) { return evidence, nil })
	return mediaError(err)
}

func mediaObservationPhase(r mediaRequest, claim *mediaClaim) string {
	if r.Work.Encoding != nil && claim == nil {
		return "preflight"
	}
	if claim != nil {
		return "postclaim"
	}
	return "read"
}

func mediaDiagnosticID(r mediaRequest, claimID, kind, phase string, body []byte) string {
	return mediaDigest(struct{ Domain, Task, Plan, Claim, Request, Phase, Body string }{
		"media-diagnostic:" + kind + ":v1", r.Work.TaskID, r.Plan.BodySHA256, claimID, r.Work.RequestSHA256, phase, hex.EncodeToString(hashBytes(body))})
}

func mediaInsertObservation(ctx context.Context, tx pgx.Tx, r mediaRequest, claim *mediaClaim, kind, receipt string, body []byte, at time.Time) error {
	phase, claimID, claimTask := mediaObservationPhase(r, claim), "", ""
	if claim != nil {
		claimID, claimTask = claim.MutationID, claim.TaskID
	}
	id := mediaDiagnosticID(r, claimID, kind, phase, body)
	var old []byte
	err := tx.QueryRow(ctx, "SELECT body FROM app.media_source_progress WHERE id=$1", id).Scan(&old)
	if err == nil {
		if !bytes.Equal(old, body) {
			return media.ErrConflict
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	var count, total int
	if count, total, err = mediaDiagnosticUsage(ctx, tx, r.Work.TaskID); err != nil {
		return err
	}
	if count >= 32 || total+len(body) > mediaBodyLimit {
		return media.ErrRecovery
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.media_source_progress(id,task_id,kind,phase,claim_operation_id,claim_task_id,receipt_operation_id,request_sha256,step,part_number,operation_id,object_sha256,observed_at,body,body_sha256)
 VALUES($1,$2,$3,$4,nullif($5,'')::uuid,nullif($6,'')::uuid,nullif($7,'')::uuid,$8,$9,0,$10,$11,$12,$13,$14)`,
		id, r.Work.TaskID, kind, phase, claimID, claimTask, receipt, r.Work.RequestSHA256, string(r.Work.Stage), r.Work.OperationID, r.Plan.BodySHA256, at, body, hashBytes(body))
	if err != nil {
		return err
	}
	count, total, err = mediaDiagnosticUsage(ctx, tx, r.Work.TaskID)
	if err != nil {
		return err
	}
	if count > 32 || total > mediaBodyLimit {
		return media.ErrRecovery
	}
	return nil
}

func mediaAppendObservation(ctx context.Context, tx pgx.Tx, state mediaState, result media.Result, body []byte) error {
	if result.Capacity != nil {
		if err := mediaCapacityAt(ctx, tx, state.Request, *result.Capacity); err != nil {
			return err
		}
	}
	return mediaInsertObservation(ctx, tx, state.Request, state.Claim, "observation", "", body, result.ObservedAt)
}

func mediaApplyAsset(ctx context.Context, tx pgx.Tx, r mediaRequest, result media.Result) error {
	origin := r
	asset := result.Asset
	if r.Work.Reconcile != nil {
		if r.Context == nil || result.Reconcile == nil || result.Reconcile.Asset == nil {
			return media.ErrRecovery
		}
		var err error
		origin, err = mediaRequestAt(ctx, tx, r.Context.OriginTaskID)
		if err != nil {
			return err
		}
		asset = result.Reconcile.Asset
	}
	if origin.Work.Encoding == nil || origin.Context == nil || asset == nil {
		return media.ErrRecovery
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return err
	}
	claim, err := mediaClaimAt(ctx, tx, origin, "", now)
	if err != nil || claim == nil || asset.ObservedAt.Before(claim.ClaimedAt) {
		return media.ErrRecovery
	}
	e := origin.Work.Encoding
	if asset.AccountID != e.AccountID || asset.Binding != e.Binding || asset.Marker != e.Marker {
		return media.ErrRecovery
	}
	sourceID := mediaKey("source", e.Binding.SourceKey, e.Binding.SourceGeneration)
	id := mediaKey("asset", e.Binding.PartID, e.Binding.Generation)
	var oldID, account, uid, part, source, copyID, marker, originTask, envelope, plan, initial, observation string
	var generation, sourceGeneration uint64
	var originalAt time.Time
	err = tx.QueryRow(ctx, `SELECT id,stream_account_id,uid,part_id,source_id,source_generation,generation,copy_operation_id,marker,origin_task_id,origin_envelope_sha256,source_plan_operation_id,original_claimed_at,initial_observation_operation_id,observation_operation_id FROM app.media_assets WHERE part_id=$1 AND generation=$2 FOR UPDATE`, e.Binding.PartID, e.Binding.Generation).
		Scan(&oldID, &account, &uid, &part, &source, &sourceGeneration, &generation, &copyID, &marker, &originTask, &envelope, &plan, &originalAt, &initial, &observation)
	if err == nil {
		if oldID != id || account != e.AccountID || uid != asset.UID || part != e.Binding.PartID || source != sourceID || sourceGeneration != e.Binding.SourceGeneration ||
			generation != e.Binding.Generation || copyID != claim.MutationID || marker != e.Marker || originTask != origin.Work.TaskID ||
			envelope != origin.Plan.BodySHA256 || plan != origin.Work.OperationID || !originalAt.Equal(claim.ClaimedAt.Truncate(time.Microsecond)) {
			return media.ErrConflict
		}
		if r.Work.Reconcile == nil || observation == r.Plan.ResultID {
			return nil
		}
		previous := r.Plan.PredecessorResultID
		if r.Context.PredecessorKind == "confirmed_claim" {
			previous = origin.Plan.ResultID
		}
		if observation != previous {
			return media.ErrConflict
		}
		_, err = tx.Exec(ctx, "UPDATE app.media_assets SET observation_operation_id=$2,probe_operation_id=NULL WHERE id=$1", id, r.Plan.ResultID)
		return err
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if r.Work.Reconcile != nil && (asset.SignedOnly == nil || !*asset.SignedOnly) {
		return nil
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.media_assets(id,part_id,stream_account_id,uid,generation,source_id,source_generation,source_sha256,copy_operation_id,marker,observation_operation_id,
 origin_task_id,origin_envelope_sha256,source_plan_operation_id,original_claimed_at,initial_observation_operation_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$11)`, id, e.Binding.PartID, e.AccountID, asset.UID, e.Binding.Generation, sourceID, e.Binding.SourceGeneration, e.Binding.SourceSHA256, claim.MutationID, e.Marker, r.Plan.ResultID,
		origin.Work.TaskID, origin.Plan.BodySHA256, origin.Work.OperationID, claim.ClaimedAt)
	return err
}
