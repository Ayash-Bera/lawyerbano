package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/jackc/pgx/v5"
)

type mediaProbeParent struct {
	ParentWork                                                                       media.Work
	ParentEnvelopeSHA256, ParentResultOperationID, ParentResultSHA256                string
	SourcePlanOperationID, SourceResultOperationID, SourceResultSHA256               string
	OriginTaskID, OriginEnvelopeSHA256, CopyClaimOperationID, CopyClaimReceiptSHA256 string
	OriginalClaimedAt                                                                time.Time
	SourceFile                                                                       live.RecordingFile
	Source                                                                           media.SourceObject
	Asset                                                                            media.StreamAsset
	VisibilityRevision                                                               uint64
}

type mediaPreparationCapability struct {
	parent          mediaProbeParent
	issuer          *MediaStore
	deliveryContext context.Context
	delivery        jobs.Message
	deadline        time.Time
}

type mediaProbePreparation struct {
	Header, SelectedDelivery, LocalPresentation []byte
}

type mediaProbePreparationReceipt struct {
	OperationID, ReceiptSHA256, HeaderSHA256, SelectedDeliverySHA256, LocalPresentationSHA256 string
	ConfirmedAt                                                                               time.Time
}

type mediaProbeCapability struct {
	work                              media.Work
	envelopeSHA256, planReceiptSHA256 string
	parent                            mediaProbeParent
	preparation                       mediaProbePreparationReceipt
	issuer                            *MediaStore
	deliveryContext                   context.Context
	delivery                          jobs.Message
	deadline                          time.Time
}

type mediaProbeDecodeRecord struct {
	Evidence               media.MediaEvidence
	Proof, RuntimeManifest []byte
}

type mediaProbeDecodeReceipt struct {
	OperationID, ReceiptSHA256, CommitmentSHA256                         string
	TaskID, RequestSHA256, EnvelopeSHA256, PreparationReceiptSHA256      string
	EvidenceSHA256, ProofSHA256, ProofBytesSHA256, RuntimeManifestSHA256 string
	ConfirmedAt                                                          time.Time
}

type mediaProbeRetainedDecode struct {
	Record  mediaProbeDecodeRecord
	Receipt *mediaProbeDecodeReceipt
}

type mediaProbeResolved struct {
	Work                              media.Work
	EnvelopeSHA256, PlanReceiptSHA256 string
	Parent                            mediaProbeParent
	Preparation                       mediaProbePreparationReceipt
	Record                            mediaProbePreparation
	RetainedDecode                    *mediaProbeRetainedDecode
}

func (s *MediaStore) mediaAuthorizeProbePreparation(ctx context.Context, assetTaskID string) (mediaPreparationCapability, error) {
	var capability mediaPreparationCapability
	err := s.mediaRead(ctx, assetTaskID, "", func(txCtx context.Context, tx pgx.Tx, state mediaState) error {
		parent, err := mediaProbeParentAt(txCtx, tx, state)
		if err != nil {
			return err
		}
		if err = mediaRequireDelivery(txCtx, tx, parent.ParentWork); err != nil {
			return err
		}
		deadline, _ := ctx.Deadline()
		capability = mediaPreparationCapability{parent, s, ctx, ctx.Value(liveDeliveryKey{}).(jobs.Message), deadline}
		return nil
	})
	if err != nil {
		return mediaPreparationCapability{}, err
	}
	return capability, nil
}

func (s *MediaStore) mediaRecheckProbePreparation(ctx context.Context, capability mediaPreparationCapability) error {
	if err := s.mediaPreparationContext(ctx, capability); err != nil {
		return err
	}
	return s.mediaRead(ctx, capability.parent.ParentWork.TaskID, "", func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		parent, err := mediaProbeParentAt(ctx, tx, state)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(parent, capability.parent) {
			return media.ErrRecovery
		}
		return mediaRequireDelivery(capability.deliveryContext, tx, parent.ParentWork)
	})
}

func (s *MediaStore) mediaPrepareProbe(ctx context.Context, assetTaskID string, preparation mediaProbePreparation) (string, error) {
	if len(preparation.Header) == 0 || len(preparation.Header) > 64<<10 || len(preparation.SelectedDelivery) == 0 || len(preparation.SelectedDelivery) > 8<<20 || len(preparation.LocalPresentation) == 0 || len(preparation.LocalPresentation) > 8<<20 {
		return "", media.ErrValidation
	}
	preparation = mediaProbePreparation{bytes.Clone(preparation.Header), bytes.Clone(preparation.SelectedDelivery), bytes.Clone(preparation.LocalPresentation)}
	id := mediaKey("probe_preparation", assetTaskID, mediaProbeHash("probe-preparation-v1", preparation.Header))
	var request mediaRequest
	var commitment mediaProbePreparationCommitment
	err := s.mediaRead(ctx, assetTaskID, id, func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		parent, e := mediaProbeParentAt(ctx, tx, state)
		if e != nil {
			return e
		}
		if e = mediaRequireDelivery(ctx, tx, state.Work); e != nil {
			return e
		}
		if _, e = mediaProbeValidatePreparation(parent, preparation); e != nil {
			return e
		}
		request = state.Request
		commitment = mediaProbePreparationCommit(parent, preparation)
		return mediaInsertProbeChunks(ctx, tx, request, mediaProbePreparationChunks(id, preparation))
	})
	if err != nil {
		return "", err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return "", mediaError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		state, e := s.mediaStateAt(ctx, tx, assetTaskID, id, learning)
		if e != nil {
			return live.Authority{}, e
		}
		if e = mediaRequireDelivery(ctx, tx, state.Work); e != nil {
			return live.Authority{}, e
		}
		_, _, got, e := mediaProbePreparationAt(ctx, tx, state, id, id)
		if e != nil || got != commitment {
			return live.Authority{}, media.ErrRecovery
		}
		return state.Work.Authority, nil
	}
	_, err = s.live.critical(ctx, liveCommand{ID: id, Kind: "media_probe_preparation", ActorID: request.Work.Authority.AccountID, ResourceKind: "media_task", ResourceID: assetTaskID, Payload: commitment}, auth, nil, func(context.Context, pgx.Tx) (any, error) { return commitment, nil })
	if err != nil {
		return "", mediaError(err)
	}
	err = s.mediaRead(ctx, assetTaskID, "", func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if e := mediaRequireDelivery(ctx, tx, state.Work); e != nil {
			return e
		}
		_, receipt, got, e := mediaProbePreparationAt(ctx, tx, state, id, "")
		if e != nil || receipt.ConfirmedAt.IsZero() || got != commitment {
			return media.ErrRecovery
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *MediaStore) mediaPlanProbe(ctx context.Context, originTaskID, assetTaskID, preparationID string) (media.Work, error) {
	if !canonicalID(originTaskID) || !canonicalID(preparationID) {
		return media.Work{}, media.ErrValidation
	}
	task := mediaKey("probe", assetTaskID, preparationID)
	return s.mediaCommitDerived(ctx, assetTaskID, task, func(ctx context.Context, tx pgx.Tx, parent mediaState, at time.Time) (mediaRequest, error) {
		if err := mediaRequireDelivery(ctx, tx, parent.Work); err != nil {
			return mediaRequest{}, err
		}
		return mediaProbeRequest(ctx, tx, parent, originTaskID, task, preparationID, at)
	})
}

func (s *MediaStore) mediaProbeWorkCapability(ctx context.Context, taskID string) (mediaProbeCapability, error) {
	var capability mediaProbeCapability
	// Only this task's proof candidate may be pending during scoped recovery.
	own := mediaKey("probe_decode_evidence_v1", taskID, nil)
	err := s.mediaRead(ctx, taskID, own, func(txCtx context.Context, tx pgx.Tx, state mediaState) error {
		resolved, e := s.mediaProbeResolvedAt(txCtx, tx, state, own)
		if e != nil {
			return e
		}
		if e = mediaRequireDelivery(txCtx, tx, state.Work); e != nil {
			return e
		}
		deadline, _ := ctx.Deadline()
		capability = mediaProbeCapability{resolved.Work, resolved.EnvelopeSHA256, resolved.PlanReceiptSHA256, resolved.Parent, resolved.Preparation, s, ctx, ctx.Value(liveDeliveryKey{}).(jobs.Message), deadline}
		return nil
	})
	if err != nil {
		return mediaProbeCapability{}, err
	}
	return capability, nil
}

func (s *MediaStore) mediaResolveProbe(ctx context.Context, capability mediaProbeCapability, input media.ProbeInput) (mediaProbeResolved, error) {
	if err := s.mediaProbeContext(ctx, capability, input); err != nil {
		return mediaProbeResolved{}, err
	}
	var resolved mediaProbeResolved
	own := mediaKey("probe_decode_evidence_v1", capability.work.TaskID, nil)
	err := s.mediaRead(ctx, capability.work.TaskID, own, func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		var err error
		resolved, err = s.mediaProbeResolvedAt(ctx, tx, state, own)
		if err != nil {
			return err
		}
		if !mediaProbeCapabilityMatches(capability, resolved) {
			return media.ErrRecovery
		}
		return mediaRequireDelivery(capability.deliveryContext, tx, state.Work)
	})
	if err != nil {
		return mediaProbeResolved{}, err
	}
	return resolved, nil
}

func (s *MediaStore) mediaRecheckProbe(ctx context.Context, capability mediaProbeCapability, input media.ProbeInput) error {
	_, err := s.mediaResolveProbe(ctx, capability, input)
	return err
}

func (s *MediaStore) mediaRetainProbeDecode(ctx context.Context, capability mediaProbeCapability, record mediaProbeDecodeRecord) (mediaProbeDecodeReceipt, error) {
	var zero mediaProbeDecodeReceipt
	if capability.work.Probe == nil || len(record.Proof) == 0 || len(record.Proof) > 1<<20 || len(record.RuntimeManifest) == 0 || len(record.RuntimeManifest) > 1<<20 || len(record.Evidence.Samples) != 6 {
		return zero, media.ErrValidation
	}
	if err := s.mediaProbeContext(ctx, capability, capability.work.Probe.Input); err != nil {
		return zero, err
	}
	// Detach caller-owned slices before any journal wait.
	raw := scheduleJSON(record.Evidence)
	var detached media.MediaEvidence
	if len(raw) > 1<<20 || json.Unmarshal(raw, &detached) != nil {
		return zero, media.ErrValidation
	}
	record = mediaProbeDecodeRecord{detached, bytes.Clone(record.Proof), bytes.Clone(record.RuntimeManifest)}
	own := mediaKey("probe_decode_evidence_v1", capability.work.TaskID, nil)
	var request mediaRequest
	var commitment mediaProbeDecodeCommitment
	err := s.mediaRead(ctx, capability.work.TaskID, own, func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		resolved, e := s.mediaProbeResolvedAt(ctx, tx, state, own)
		if e != nil {
			return e
		}
		if !mediaProbeCapabilityMatches(capability, resolved) {
			return media.ErrRecovery
		}
		if e = mediaRequireDelivery(capability.deliveryContext, tx, state.Work); e != nil {
			return e
		}
		if resolved.RetainedDecode != nil && !reflect.DeepEqual(record, resolved.RetainedDecode.Record) {
			return media.ErrConflict
		}
		commitment, e = mediaProbeValidateDecode(resolved, record, state.Work.CheckedAt)
		if e != nil {
			return e
		}
		request = state.Request
		return mediaInsertProbeChunks(ctx, tx, request, mediaProbeDecodeChunks(own, record, commitment))
	})
	if err != nil {
		return zero, err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return zero, mediaError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		state, e := s.mediaStateAt(ctx, tx, request.Work.TaskID, own, learning)
		if e != nil {
			return live.Authority{}, e
		}
		resolved, e := s.mediaProbeResolvedAt(ctx, tx, state, own)
		if e != nil {
			return live.Authority{}, e
		}
		if !mediaProbeCapabilityMatches(capability, resolved) || resolved.RetainedDecode == nil || !reflect.DeepEqual(resolved.RetainedDecode.Record, record) {
			return live.Authority{}, media.ErrRecovery
		}
		if e = mediaRequireDelivery(capability.deliveryContext, tx, state.Work); e != nil {
			return live.Authority{}, e
		}
		return state.Work.Authority, nil
	}
	_, err = s.live.critical(ctx, liveCommand{ID: own, Kind: "media_probe_evidence", ActorID: request.Work.Authority.AccountID, ResourceKind: "recording", ResourceID: request.Work.Probe.Input.Binding.RecordingID, Payload: commitment}, auth, nil, func(context.Context, pgx.Tx) (any, error) { return commitment, nil })
	if err != nil {
		return zero, mediaError(err)
	}
	resolved, err := s.mediaResolveProbe(ctx, capability, request.Work.Probe.Input)
	if err != nil {
		return zero, err
	}
	if resolved.RetainedDecode == nil || resolved.RetainedDecode.Receipt == nil || !reflect.DeepEqual(resolved.RetainedDecode.Record, record) {
		return zero, media.ErrRecovery
	}
	return *resolved.RetainedDecode.Receipt, nil
}

type mediaClaim struct {
	Version                                       int
	TaskID, MutationID, RequestSHA256, PlanSHA256 string
	ClaimedAt                                     time.Time
	Capacity                                      *mediaCapacityDecision `json:",omitempty"`
}

type mediaEvidence struct {
	Version                         int
	Plan                            mediaPlan
	ClaimID, PreviousID, BodySHA256 string
	BodySize                        int
}

type mediaReadback struct {
	OperationID, ReceiptID, PreviousID string
	Checkpoint                         media.ReadbackCheckpoint
	Raw                                []byte
	Confirmed                          bool
}

func mediaBoundEvidence(r mediaRequest, claim *mediaClaim, previous string, body []byte) mediaEvidence {
	claimID := ""
	if claim != nil {
		claimID = claim.MutationID
	}
	return mediaEvidence{2, r.Plan, claimID, previous, hex.EncodeToString(hashBytes(body)), len(body)}
}

func mediaClaimFromBody(r mediaRequest, now time.Time) (*mediaClaim, error) {
	if len(r.ClaimBody) == 0 {
		return nil, nil
	}
	var c mediaClaim
	if json.Unmarshal(r.ClaimBody, &c) != nil || !bytes.Equal(r.ClaimBody, scheduleJSON(c)) ||
		c.Version != 2 || c.TaskID != r.Work.TaskID || c.MutationID != r.Work.MutationOperationID || c.RequestSHA256 != r.Work.RequestSHA256 ||
		c.PlanSHA256 != mediaDigest(r.Plan) || c.ClaimedAt.Before(r.Work.CheckedAt) || c.ClaimedAt.After(now) || c.ClaimedAt.IsZero() ||
		r.Work.Stage != media.StageTransfer && r.Work.Stage != media.StageEncoding {
		return nil, media.ErrRecovery
	}
	if r.Work.Encoding == nil && c.Capacity != nil || c.Capacity != nil && c.Capacity.Version != 1 {
		return nil, media.ErrRecovery
	}
	return &c, nil
}

func mediaClaimAt(ctx context.Context, tx pgx.Tx, r mediaRequest, own string, now time.Time) (*mediaClaim, error) {
	candidate, err := mediaClaimFromBody(r, now)
	if err != nil {
		return nil, err
	}
	var operation, mutation string
	var at time.Time
	var body, hash []byte
	err = tx.QueryRow(ctx, "SELECT operation_id,mutation_id,claimed_at,body,body_sha256 FROM app.media_work_claims WHERE task_id=$1", r.Work.TaskID).Scan(&operation, &mutation, &at, &body, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if candidate == nil || operation != r.Work.MutationOperationID || mutation != operation || !bytes.Equal(body, r.ClaimBody) ||
		!bytes.Equal(hash, hashBytes(body)) || !at.Equal(candidate.ClaimedAt.Truncate(time.Microsecond)) {
		return nil, media.ErrRecovery
	}
	op, authority, err := scheduleOperation(ctx, tx, operation, "media_dispatch", "media_task", r.Work.TaskID, *candidate)
	if err != nil || authority != r.Work.Authority {
		return nil, media.ErrRecovery
	}
	if op.State != "confirmed" {
		if operation != own {
			return nil, media.ErrRecovery
		}
		if op.State == "applied" && scheduleApplied(op, *candidate) != nil {
			return nil, media.ErrRecovery
		}
		return nil, nil
	}
	if scheduleApplied(op, *candidate) != nil {
		return nil, media.ErrRecovery
	}
	return candidate, nil
}

func mediaValidationWork(r mediaRequest, claim *mediaClaim) media.Work {
	w := r.Work
	if claim != nil {
		w.Dispatched = true
		if w.CheckedAt.Before(claim.ClaimedAt) {
			w.CheckedAt = claim.ClaimedAt
		}
	}
	return w
}

func mediaValidateResult(r mediaRequest, claim *mediaClaim, result media.Result, now time.Time) error {
	w := mediaValidationWork(r, claim)
	if (w.Stage == media.StageTransfer || w.Stage == media.StageEncoding || w.Stage == media.StageReconciliation) && claim == nil {
		return media.ErrRecovery
	}
	if result.Outcome != media.OutcomeObserved {
		return media.ErrValidation
	}
	if err := media.ValidateResult(w, result, now); err != nil {
		return err
	}
	if result.Asset != nil && result.Asset.ObservedAt.Before(w.CheckedAt) {
		return media.ErrValidation
	}
	if result.Reconcile != nil {
		if result.Reconcile.Asset != nil && result.Reconcile.Asset.ObservedAt.Before(w.CheckedAt) ||
			result.Reconcile.Search != nil && result.Reconcile.Search.ObservedAt.Before(w.CheckedAt) {
			return media.ErrValidation
		}
	}
	if result.Transfer != nil {
		return mediaValidateCheckpoint(w, *result.Transfer, result.ObservedAt)
	}
	return nil
}

func mediaValidateCheckpoint(work media.Work, checkpoint media.TransferCheckpoint, now time.Time) error {
	if err := media.ValidateCheckpoint(work, checkpoint, now); err != nil {
		return err
	}
	if checkpoint.Completed != nil && (checkpoint.Completed.ObservedAt.Before(work.CheckedAt) || checkpoint.Completed.ObservedAt.After(checkpoint.ObservedAt)) {
		return media.ErrValidation
	}
	return nil
}

func mediaValidateObservation(r mediaRequest, claim *mediaClaim, result media.Result, now time.Time) error {
	if result.Outcome != media.OutcomeUnknown && result.Outcome != media.OutcomeHeld {
		return media.ErrValidation
	}
	if claim == nil && (r.Work.Stage == media.StageTransfer || r.Work.Stage == media.StageReconciliation ||
		r.Work.Stage == media.StageEncoding && (result.Outcome != media.OutcomeHeld || result.Capacity == nil)) {
		return media.ErrRecovery
	}
	w := mediaValidationWork(r, claim)
	if w.Transfer != nil && w.Transfer.Step == media.TransferParts {
		return media.ValidateTransferBatchObservation(w, result, now)
	}
	return media.ValidateResult(w, result, now)
}

func mediaResultAt(ctx context.Context, tx pgx.Tx, r mediaRequest, claim *mediaClaim, own string, now time.Time) (*media.Result, error) {
	var candidate *media.Result
	if len(r.ResultBody) > 0 {
		decoded, err := mediaResultFromBody(r.ResultBody)
		if err != nil {
			return nil, err
		}
		if err = mediaValidateResult(r, claim, decoded, now); err != nil {
			return nil, media.ErrRecovery
		}
		candidate = &decoded
	}
	var operation string
	var at time.Time
	var body, hash []byte
	err := tx.QueryRow(ctx, "SELECT operation_id,observed_at,body,body_sha256 FROM app.media_work_results WHERE task_id=$1", r.Work.TaskID).Scan(&operation, &at, &body, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if candidate == nil || operation != r.Plan.ResultID || !at.Equal(candidate.ObservedAt.Truncate(time.Microsecond)) ||
		!bytes.Equal(body, r.ResultBody) || !bytes.Equal(hash, hashBytes(body)) {
		return nil, media.ErrRecovery
	}
	evidence := mediaBoundEvidence(r, claim, "", body)
	op, authority, err := scheduleOperation(ctx, tx, operation, "media_result", "media_task", r.Work.TaskID, evidence)
	if err != nil || authority != r.Work.Authority {
		return nil, media.ErrRecovery
	}
	if op.State != "confirmed" {
		if operation != own {
			return nil, media.ErrRecovery
		}
		if op.State == "applied" && scheduleApplied(op, evidence) != nil {
			return nil, media.ErrRecovery
		}
		return nil, nil
	}
	if scheduleApplied(op, evidence) != nil {
		return nil, media.ErrRecovery
	}
	return candidate, nil
}

func (s *MediaStore) mediaStateAt(ctx context.Context, tx pgx.Tx, id, own string, learning learningProof, extraTasks ...string) (mediaState, error) {
	return s.mediaStateReadAt(ctx, tx, id, own, learning, false, extraTasks...)
}

func (s *MediaStore) mediaStateReadAt(ctx context.Context, tx pgx.Tx, id, own string, learning learningProof, confirmedRead bool, extraTasks ...string) (mediaState, error) {
	chain, err := mediaChainAt(ctx, tx, id)
	if err != nil {
		return mediaState{}, err
	}
	if _, err = s.mediaPlanAuthority(ctx, tx, chain[0].Plan, chain[0].Work, learning, extraTasks...); err != nil {
		return mediaState{}, err
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return mediaState{}, err
	}
	var previous mediaState
	states := map[string]mediaState{}
	for i := len(chain) - 1; i >= 0; i-- {
		r := chain[i]
		if r.Work.CheckedAt.After(now) {
			return mediaState{}, media.ErrRecovery
		}
		if i == len(chain)-1 {
			if r.Plan.RootID != r.Work.TaskID || r.Plan.PredecessorID != "" || r.Work.Stage != media.StageDiscovery {
				return mediaState{}, media.ErrRecovery
			}
		} else if r.Context != nil {
			expected, e := s.mediaExpectedPrivate(ctx, tx, r, previous, states)
			if e != nil || expected.Plan != r.Plan || !bytes.Equal(expected.Raw, r.Raw) {
				return mediaState{}, media.ErrRecovery
			}
		} else {
			if previous.Result == nil || previous.Result.Outcome != media.OutcomeObserved ||
				r.Plan.PredecessorID != previous.Work.TaskID || r.Plan.PredecessorResultID != previous.Request.Plan.ResultID ||
				r.Plan.EventReceiptID != previous.Request.Plan.EventReceiptID || r.Work.CheckedAt.Before(previous.Result.ObservedAt) {
				return mediaState{}, media.ErrRecovery
			}
			var expected mediaRequest
			if previous.Work.Stage == media.StageDiscovery {
				if r.Work.Transfer == nil {
					return mediaState{}, media.ErrRecovery
				}
				if err = mediaDiscoverySelectableAt(ctx, tx, previous); err != nil {
					return mediaState{}, err
				}
				expected, err = mediaTransferRequest(previous.Request, *previous.Result, r.Work.Transfer.Object, r.Work.CheckedAt)
			} else {
				expected, err = mediaSuccessorRequest(previous.Request, *previous.Result, r.Work.CheckedAt)
			}
			if err != nil || expected.Plan != r.Plan || !bytes.Equal(expected.Raw, r.Raw) {
				return mediaState{}, media.ErrRecovery
			}
		}
		if r.Context != nil {
			if e := mediaPrivatePlanAt(ctx, tx, r); e != nil {
				return mediaState{}, e
			}
		} else if r.Plan.RootID == r.Work.TaskID {
			op, authority, e := scheduleOperation(ctx, tx, r.Work.OperationID, "media_plan", "media_task", r.Work.TaskID, r.Plan)
			if e != nil || authority != r.Work.Authority || op.State != "confirmed" || scheduleApplied(op, r.Plan) != nil {
				return mediaState{}, media.ErrRecovery
			}
		} else if i == len(chain)-1 || r.Work.OperationID != previous.Work.OperationID || r.Plan.RootID != previous.Request.Plan.RootID {
			return mediaState{}, media.ErrRecovery
		}
		if r.Work.Transfer != nil && r.Work.Transfer.Step == media.TransferBegin {
			if e := mediaSourceProjectionAt(ctx, tx, r); e != nil {
				return mediaState{}, e
			}
		}
		claim, e := mediaClaimAt(ctx, tx, r, own, now)
		if e != nil {
			return mediaState{}, e
		}
		var origin *mediaState
		if r.Work.Reconcile != nil {
			if r.Context == nil || claim != nil || len(r.ClaimBody) != 0 {
				return mediaState{}, media.ErrRecovery
			}
			o, ok := states[r.Context.OriginTaskID]
			if !ok || o.Request.Work.Encoding == nil || o.Claim == nil || o.Request.Plan.BodySHA256 != r.Context.OriginEnvelopeSHA256 ||
				o.Claim.MutationID != r.Context.OriginClaimID || len(o.Request.ResultBody) > 0 && o.Result == nil {
				return mediaState{}, media.ErrRecovery
			}
			origin = &o
			claim = o.Claim
		}
		result, e := mediaResultAt(ctx, tx, r, claim, own, now)
		if e != nil {
			return mediaState{}, e
		}
		state := mediaState{Request: r, Work: r.Work, Claim: claim, Result: result, Origin: origin}
		if r.Work.Probe != nil {
			state.Work.CheckedAt = now
			if confirmedRead {
				if result == nil || result.Probe == nil || result.Outcome != media.OutcomeObserved {
					return mediaState{}, media.ErrNotReady
				}
			} else {
				if err := mediaRequireDelivery(ctx, tx, r.Work); err != nil {
					return mediaState{}, err
				}
			}
			if len(r.ResultBody) > 0 {
				resolved, e := s.mediaProbeResolvedAt(ctx, tx, state, own)
				if e != nil {
					return mediaState{}, e
				}
				candidate, e := mediaResultFromBody(r.ResultBody)
				if e != nil {
					return mediaState{}, e
				}
				expected, e := mediaProbeResultBody(candidate, resolved)
				if e != nil || !bytes.Equal(expected, r.ResultBody) {
					return mediaState{}, media.ErrRecovery
				}
			}
		}
		if claim != nil {
			state.Work.Dispatched, state.Work.Reconciliation = true, true
		}
		if e = mediaProgressAt(ctx, tx, r, claim, own, now); e != nil {
			return mediaState{}, e
		}
		if r.Work.Verification != nil {
			state.Readback, e = mediaReadbacksAt(ctx, tx, r, own, now)
			if e != nil {
				return mediaState{}, e
			}
			if state.Readback != nil && state.Readback.Confirmed {
				v := *state.Work.Verification
				cp := state.Readback.Checkpoint
				v.Checkpoint = &cp
				state.Work.Verification = &v
			}
			if result != nil && result.Outcome == media.OutcomeObserved &&
				(state.Readback == nil || !state.Readback.Confirmed || result.Verification == nil || !reflect.DeepEqual(result.Verification.Checkpoint, state.Readback.Checkpoint)) {
				return mediaState{}, media.ErrRecovery
			}
		}
		if r.Work.Discovery != nil && r.Work.Discovery.CursorObservedAt != nil && i == 0 && result == nil &&
			!now.Before(r.Work.Discovery.CursorObservedAt.Add(15*time.Minute)) {
			return mediaState{}, media.ErrRecovery
		}
		state.Work.CheckedAt = now
		if media.ValidateWork(state.Work, now) != nil {
			return mediaState{}, media.ErrRecovery
		}
		states[r.Work.TaskID] = state
		previous = state
	}
	previous.Work.CheckedAt, err = scheduleClock(ctx, tx)
	if err != nil || media.ValidateWork(previous.Work, previous.Work.CheckedAt) != nil {
		return mediaState{}, media.ErrRecovery
	}
	return previous, nil
}

func mediaProgressAt(ctx context.Context, tx pgx.Tx, r mediaRequest, claim *mediaClaim, own string, now time.Time) error {
	if r.Work.Transfer == nil {
		return mediaObservationsAt(ctx, tx, r, claim, own, now)
	}
	rows, err := tx.Query(ctx, `SELECT id,kind,operation_id,claim_operation_id,request_sha256,step,part_number,object_sha256,coalesce(manifest_sha256,''),observed_at,body,body_sha256,phase,coalesce(claim_task_id::text,''),coalesce(receipt_operation_id::text,'')
 FROM app.media_source_progress WHERE task_id=$1 ORDER BY observed_at,id LIMIT 513`, r.Work.TaskID)
	if err != nil {
		return err
	}
	defer rows.Close()
	count, total := 0, 0
	for rows.Next() {
		var id, kind, op, claimID, request, step, object, manifest, phase, claimTask, receipt string
		var number int
		var at time.Time
		var body, hash []byte
		if err = rows.Scan(&id, &kind, &op, &claimID, &request, &step, &number, &object, &manifest, &at, &body, &hash, &phase, &claimTask, &receipt); err != nil {
			return err
		}
		count++
		total += len(body)
		if phase != "transfer" || claimTask != r.Work.TaskID || receipt != "" || count > 512 || total > 16<<20 || claim == nil || r.Work.Transfer == nil || op != r.Work.OperationID || claimID != claim.MutationID ||
			request != r.Work.RequestSHA256 || step != string(r.Work.Transfer.Step) || number != 0 || object != mediaDigest(r.Work.Transfer.Object) ||
			!bytes.Equal(hash, hashBytes(body)) || id != mediaProgressID(r, *claim, kind, body) {
			return media.ErrRecovery
		}
		w := mediaValidationWork(r, claim)
		if kind == "observation" {
			result, e := mediaResultFromBody(body)
			if e != nil || mediaValidateObservation(r, claim, result, now) != nil || !at.Equal(result.ObservedAt.Truncate(time.Microsecond)) || manifest != "" {
				return media.ErrRecovery
			}
		} else if kind == "checkpoint" {
			var cp media.TransferCheckpoint
			if json.Unmarshal(body, &cp) != nil || !bytes.Equal(body, scheduleJSON(cp)) || mediaValidateCheckpoint(w, cp, now) != nil ||
				!at.Equal(cp.ObservedAt.Truncate(time.Microsecond)) || manifest != cp.ManifestSHA256 {
				return media.ErrRecovery
			}
		} else {
			return media.ErrRecovery
		}
	}
	return rows.Err()
}

func (s *MediaStore) mediaSourceVerified(ctx context.Context, taskID string) (media.SourceObject, error) {
	var source media.SourceObject
	err := s.mediaRead(ctx, taskID, "", func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if state.Work.Verification == nil || state.Result == nil || state.Result.Outcome != media.OutcomeObserved || state.Result.Verification == nil ||
			state.Readback == nil || !state.Readback.Confirmed || state.Readback.Checkpoint.VerifiedOffset != state.Work.Verification.Object.Size {
			return media.ErrRecovery
		}
		source = state.Result.Verification.Source
		var receipt, verification string
		var body, hash []byte
		err := tx.QueryRow(ctx, "SELECT receipt_operation_id,verification_operation_id,body,body_sha256 FROM app.media_sources WHERE environment=$1 AND source_key=$2 AND source_generation=$3",
			source.Receipt.Object.Environment, source.Receipt.Object.SourceKey, source.Receipt.Object.Generation).Scan(&receipt, &verification, &body, &hash)
		if err != nil || receipt != state.Request.Plan.PredecessorResultID || verification != state.Request.Plan.ResultID || !bytes.Equal(hash, hashBytes(body)) {
			return media.ErrRecovery
		}
		var stored mediaSourceBody
		if json.Unmarshal(body, &stored) != nil || !bytes.Equal(body, scheduleJSON(stored)) || stored.Object != source.Receipt.Object {
			return media.ErrRecovery
		}
		return nil
	})
	if err != nil {
		return media.SourceObject{}, err
	}
	return source, nil
}

func mediaReadbackAt(ctx context.Context, tx pgx.Tx, task string, offset int64) (mediaReadback, error) {
	var r mediaReadback
	var object, manifest, format, state, prefix string
	var at time.Time
	var hash []byte
	err := tx.QueryRow(ctx, "SELECT operation_id,coalesce(receipt_operation_id::text,''),coalesce(previous_operation_id::text,''),object_sha256,manifest_sha256,state_format,state_sha256,prefix_sha256,observed_at,body,body_sha256 FROM app.media_readback_checkpoints WHERE task_id=$1 AND verified_offset=$2", task, offset).Scan(
		&r.OperationID, &r.ReceiptID, &r.PreviousID, &object, &manifest, &format, &state, &prefix, &at, &r.Raw, &hash)
	if err != nil {
		return r, err
	}
	if json.Unmarshal(r.Raw, &r.Checkpoint) != nil || !bytes.Equal(r.Raw, scheduleJSON(r.Checkpoint)) || !bytes.Equal(hash, hashBytes(r.Raw)) ||
		r.OperationID != mediaKey("readback", task, offset) || r.ReceiptID != "" && r.ReceiptID != r.OperationID ||
		r.Checkpoint.VerifiedOffset != offset || object != mediaDigest(r.Checkpoint.Object) || manifest != r.Checkpoint.ManifestSHA256 ||
		format != r.Checkpoint.StateFormat || state != r.Checkpoint.StateSHA256 || prefix != r.Checkpoint.PrefixSHA256 ||
		!at.Equal(r.Checkpoint.ObservedAt.Truncate(time.Microsecond)) {
		return r, media.ErrRecovery
	}
	return r, nil
}

func mediaReadbacksAt(ctx context.Context, tx pgx.Tx, r mediaRequest, own string, now time.Time) (*mediaReadback, error) {
	v := r.Work.Verification
	if v == nil {
		return nil, media.ErrRecovery
	}
	rows, err := tx.Query(ctx, "SELECT verified_offset FROM app.media_readback_checkpoints WHERE task_id=$1 ORDER BY verified_offset LIMIT 258", r.Work.TaskID)
	if err != nil {
		return nil, err
	}
	offsets := []int64{}
	for rows.Next() {
		var offset int64
		if err = rows.Scan(&offset); err != nil {
			rows.Close()
			return nil, err
		}
		offsets = append(offsets, offset)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(offsets) > 256 {
		return nil, media.ErrRecovery
	}
	var last *mediaReadback
	var previous string
	var offset int64
	at := r.Work.CheckedAt
	for _, current := range offsets {
		cp, err := mediaReadbackAt(ctx, tx, r.Work.TaskID, current)
		if err != nil {
			return nil, err
		}
		if last != nil && !last.Confirmed || current != min(offset+media.ReadbackReceiptBytes, v.Object.Size) || current <= offset ||
			cp.PreviousID != previous || cp.Checkpoint.ObservedAt.Before(at) ||
			media.ValidateReadback(v.Object, v.ManifestSHA256, cp.Checkpoint, now) != nil {
			return nil, media.ErrRecovery
		}
		if cp.ReceiptID == "" {
			if cp.OperationID != own {
				return nil, media.ErrRecovery
			}
		} else {
			evidence := mediaBoundEvidence(r, nil, previous, cp.Raw)
			op, authority, err := scheduleOperation(ctx, tx, cp.OperationID, "media_readback", "media_task", r.Work.TaskID, evidence)
			if err != nil || authority != r.Work.Authority {
				return nil, media.ErrRecovery
			}
			if op.State == "confirmed" {
				if scheduleApplied(op, evidence) != nil {
					return nil, media.ErrRecovery
				}
				cp.Confirmed = true
			} else if cp.OperationID != own || op.State == "applied" && scheduleApplied(op, evidence) != nil {
				return nil, media.ErrRecovery
			}
		}
		last = &cp
		previous = cp.OperationID
		offset = current
		at = cp.Checkpoint.ObservedAt
	}
	return last, nil
}

func mediaObservationsAt(ctx context.Context, tx pgx.Tx, r mediaRequest, claim *mediaClaim, own string, now time.Time) error {
	if _, err := mediaProbeChunksAt(ctx, tx, r); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT id,kind,phase,coalesce(claim_operation_id::text,''),coalesce(claim_task_id::text,''),coalesce(receipt_operation_id::text,''),request_sha256,step,part_number,operation_id,object_sha256,coalesce(manifest_sha256,''),observed_at,body,body_sha256 FROM app.media_source_progress WHERE task_id=$1 AND candidate_operation_id IS NULL ORDER BY observed_at,id LIMIT 33`, r.Work.TaskID)
	if err != nil {
		return err
	}
	type observation struct {
		id, kind, phase, claimID, claimTask, receipt, request, step, op, object, manifest string
		number                                                                            int
		at                                                                                time.Time
		body, hash                                                                        []byte
	}
	stored := []observation{}
	total := 0
	for rows.Next() {
		var o observation
		if err = rows.Scan(&o.id, &o.kind, &o.phase, &o.claimID, &o.claimTask, &o.receipt, &o.request, &o.step, &o.number, &o.op, &o.object, &o.manifest, &o.at, &o.body, &o.hash); err != nil {
			rows.Close()
			return err
		}
		stored = append(stored, o)
		total += len(o.body)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if len(stored) > 32 || total > mediaBodyLimit {
		return media.ErrRecovery
	}
	for _, o := range stored {
		c := claim
		switch o.phase {
		case "preflight":
			if r.Work.Encoding == nil {
				return media.ErrRecovery
			}
			c = nil
		case "read":
			if r.Work.Encoding != nil || r.Work.Reconcile != nil {
				return media.ErrRecovery
			}
			c = nil
		case "postclaim":
			if c == nil {
				return media.ErrRecovery
			}
		default:
			return media.ErrRecovery
		}
		claimID, claimTask := "", ""
		if c != nil {
			claimID, claimTask = c.MutationID, c.TaskID
		}
		if o.claimID != claimID || o.claimTask != claimTask || o.request != r.Work.RequestSHA256 || o.step != string(r.Work.Stage) || o.number != 0 ||
			o.op != r.Work.OperationID || o.object != r.Plan.BodySHA256 || o.manifest != "" || !bytes.Equal(o.hash, hashBytes(o.body)) ||
			o.id != mediaDiagnosticID(r, claimID, o.kind, o.phase, o.body) {
			return media.ErrRecovery
		}
		if o.kind == "observation" {
			result, e := mediaResultFromBody(o.body)
			if e != nil || o.receipt != "" || mediaValidateObservation(r, c, result, now) != nil || !o.at.Equal(result.ObservedAt.Truncate(time.Microsecond)) {
				return media.ErrRecovery
			}
			if result.Capacity != nil {
				if e = mediaCapacityAt(ctx, tx, r, *result.Capacity); e != nil {
					return e
				}
			}
		} else if o.kind == "capacity" {
			var capacity mediaCapacityObservation
			if json.Unmarshal(o.body, &capacity) != nil || !bytes.Equal(o.body, scheduleJSON(capacity)) || !o.at.Equal(capacity.ObservedAt.Truncate(time.Microsecond)) ||
				mediaValidateCapacity(r, capacity, now) != nil {
				return media.ErrRecovery
			}
			evidence := mediaBoundEvidence(r, nil, "", o.body)
			op, authority, e := scheduleOperation(ctx, tx, o.receipt, "media_capacity", "media_task", r.Work.TaskID, evidence)
			if e != nil || authority != r.Work.Authority {
				return media.ErrRecovery
			}
			if op.State == "confirmed" {
				if scheduleApplied(op, evidence) != nil {
					return media.ErrRecovery
				}
			} else if o.receipt != own || op.State == "applied" && scheduleApplied(op, evidence) != nil {
				return media.ErrRecovery
			}
		} else {
			return media.ErrRecovery
		}
	}
	return nil
}

func (s *MediaStore) mediaExpectedPrivate(ctx context.Context, tx pgx.Tx, r mediaRequest, parent mediaState, ancestors map[string]mediaState) (mediaRequest, error) {
	if r.Context == nil || r.Plan.PredecessorID != parent.Work.TaskID || r.Context.PredecessorEnvelopeSHA256 != parent.Request.Plan.BodySHA256 ||
		r.Plan.EventReceiptID != parent.Request.Plan.EventReceiptID || r.Plan.RootID != parent.Request.Plan.RootID {
		return mediaRequest{}, media.ErrRecovery
	}
	c := r.Context
	switch c.Purpose {
	case "discovery_page", "discovery_final":
		if r.Work.Discovery == nil || mediaDiscoveryPrefixAt(ctx, tx, parent.Request, r.Work.CheckedAt) != nil {
			return mediaRequest{}, media.ErrRecovery
		}
		if c.Purpose == "discovery_page" {
			for _, a := range ancestors {
				if a.Work.Discovery != nil && a.Work.Discovery.Cursor != "" && a.Work.Discovery.Cursor == r.Work.Discovery.Cursor {
					return mediaRequest{}, media.ErrRecovery
				}
			}
		}
		return mediaDiscoveryRequest(parent, r.Work.TaskID, c.Purpose, r.Work.CheckedAt)
	case "encode":
		return s.mediaEncodingRequest(ctx, tx, parent, r.Work.TaskID, r.Work.CheckedAt)
	case "resolve_copy", "poll_asset":
		origin, ok := ancestors[c.OriginTaskID]
		if !ok || r.Work.Reconcile == nil {
			return mediaRequest{}, media.ErrRecovery
		}
		return mediaReconciliationRequest(origin, parent, r.Work.TaskID, mediaReconcileIntent{Purpose: c.Purpose, UID: r.Work.Reconcile.UID, Lookup: r.Work.Reconcile.Lookup}, r.Work.CheckedAt)
	case "probe":
		return mediaProbeRequest(ctx, tx, parent, c.OriginTaskID, r.Work.TaskID, c.PreparationID, r.Work.CheckedAt)
	default:
		return mediaRequest{}, media.ErrUnavailable
	}
}

func mediaRequireDelivery(ctx context.Context, tx pgx.Tx, work media.Work) error {
	if ctx == nil {
		return media.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	msg, ok := ctx.Value(liveDeliveryKey{}).(jobs.Message)
	deadline, bounded := ctx.Deadline()
	if !ok || !bounded || !time.Now().Before(deadline) || msg.Kind != "live_recording" || msg.OperationKey != work.ClassID || msg.ID <= 0 || msg.ReadCount < 1 {
		return media.ErrRecovery
	}
	return checkLiveDelivery(ctx, tx)
}

func (s *MediaStore) mediaPreparationContext(ctx context.Context, c mediaPreparationCapability) error {
	if err := s.mediaInput(ctx); err != nil {
		return err
	}
	if c.issuer != s || c.deliveryContext == nil || c.deliveryContext.Err() != nil || !time.Now().Before(c.deadline) {
		return media.ErrRecovery
	}
	msg, ok := ctx.Value(liveDeliveryKey{}).(jobs.Message)
	if !ok || msg != c.delivery {
		return media.ErrRecovery
	}
	return nil
}

func mediaProbeReceiptAt(ctx context.Context, tx pgx.Tx, id, kind, resourceKind, resourceID string, payload any, authority live.Authority, own string) (string, time.Time, bool, error) {
	op, a, err := scheduleOperation(ctx, tx, id, kind, resourceKind, resourceID, payload)
	if errors.Is(err, pgx.ErrNoRows) && id == own {
		return "", time.Time{}, false, nil
	}
	if err != nil || a != authority {
		return "", time.Time{}, false, media.ErrRecovery
	}
	if op.State != "confirmed" {
		if id != own || op.State == "applied" && scheduleApplied(op, payload) != nil {
			return "", time.Time{}, false, media.ErrRecovery
		}
		return "", time.Time{}, false, nil
	}
	if scheduleApplied(op, payload) != nil {
		return "", time.Time{}, false, media.ErrRecovery
	}
	var at time.Time
	if err = tx.QueryRow(ctx, "SELECT confirmed_at FROM app.live_operations WHERE id=$1", id).Scan(&at); err != nil || at.IsZero() {
		return "", time.Time{}, false, media.ErrRecovery
	}
	return hex.EncodeToString(hashBytes(liveReceipt(op))), at, true, nil
}

func mediaProbeParentAt(ctx context.Context, tx pgx.Tx, state mediaState) (mediaProbeParent, error) {
	var out mediaProbeParent
	origin := state
	asset := (*media.StreamAsset)(nil)
	if state.Result == nil {
		return out, media.ErrRecovery
	}
	if state.Request.Work.Encoding != nil {
		asset = state.Result.Asset
	} else if state.Request.Work.Reconcile != nil && state.Origin != nil && state.Result.Reconcile != nil {
		origin = *state.Origin
		asset = state.Result.Reconcile.Asset
	} else {
		return out, media.ErrValidation
	}
	e := origin.Request.Work.Encoding
	if asset == nil || e == nil || origin.Claim == nil || origin.Request.Context == nil || asset.SignedOnly == nil || !*asset.SignedOnly ||
		asset.ReadyToStream == nil || !*asset.ReadyToStream || asset.State != "ready" || asset.DurationSeconds == nil ||
		math.IsNaN(*asset.DurationSeconds) || math.IsInf(*asset.DurationSeconds, 0) || *asset.DurationSeconds <= 0 || *asset.DurationSeconds > media.MaximumRecordingDuration.Seconds() ||
		asset.Binding != e.Binding || asset.AccountID != e.AccountID || asset.Marker != e.Marker {
		return out, media.ErrRecovery
	}
	percentage, err := strconv.ParseFloat(asset.PctComplete, 64)
	if err != nil || percentage != 100 {
		return out, media.ErrRecovery
	}
	verified, err := mediaRequestAt(ctx, tx, origin.Request.Context.VerificationTaskID)
	if err != nil || verified.Work.Verification == nil {
		return out, media.ErrRecovery
	}
	result, err := mediaResultAt(ctx, tx, verified, nil, "", state.Work.CheckedAt)
	if err != nil || result == nil || result.Verification == nil || !reflect.DeepEqual(result.Verification.Source, e.Source) {
		return out, media.ErrRecovery
	}
	readback, err := mediaReadbacksAt(ctx, tx, verified, "", state.Work.CheckedAt)
	if err != nil || readback == nil || !readback.Confirmed || readback.Checkpoint.VerifiedOffset != e.Source.Receipt.Size || !reflect.DeepEqual(readback.Checkpoint, result.Verification.Checkpoint) {
		return out, media.ErrRecovery
	}
	var raw, hash []byte
	var sourceResult, head, copyID, originID, envelope, plan, marker, account, uid, sourceID, sourceHash string
	var sourceGen, streamGen, visibility uint64
	var removed bool
	var claimedAt time.Time
	err = tx.QueryRow(ctx, `SELECT s.body,s.body_sha256,s.verification_operation_id,a.observation_operation_id,a.copy_operation_id,a.origin_task_id,a.origin_envelope_sha256,a.source_plan_operation_id,a.marker,a.stream_account_id,a.uid,a.source_id,a.source_sha256,a.source_generation,a.generation,r.visibility_revision,r.removed,a.original_claimed_at
 FROM app.media_assets a JOIN app.media_recording_parts p ON p.id=a.part_id JOIN app.media_recordings r ON r.id=p.recording_id JOIN app.media_sources s ON s.id=a.source_id
 WHERE a.part_id=$1 AND a.generation=$2 AND p.source_id=a.source_id AND p.source_generation=a.source_generation AND p.stream_generation=a.generation FOR UPDATE OF a,p,r,s`, e.Binding.PartID, e.Binding.Generation).Scan(&raw, &hash, &sourceResult, &head, &copyID, &originID, &envelope, &plan, &marker, &account, &uid, &sourceID, &sourceHash, &sourceGen, &streamGen, &visibility, &removed, &claimedAt)
	if err != nil || removed || visibility != e.VisibilityRevision || sourceResult != verified.Plan.ResultID || head != state.Request.Plan.ResultID || copyID != origin.Claim.MutationID ||
		originID != origin.Request.Work.TaskID || envelope != origin.Request.Plan.BodySHA256 || plan != origin.Request.Work.OperationID || marker != e.Marker || account != e.AccountID || uid != asset.UID ||
		sourceID != mediaKey("source", e.Binding.SourceKey, e.Binding.SourceGeneration) || sourceHash != e.Source.SHA256 || sourceGen != e.Binding.SourceGeneration || streamGen != e.Binding.Generation ||
		!claimedAt.Equal(origin.Claim.ClaimedAt.Truncate(time.Microsecond)) || !bytes.Equal(hash, hashBytes(raw)) {
		return out, media.ErrRecovery
	}
	var source mediaSourceBody
	if json.Unmarshal(raw, &source) != nil || !bytes.Equal(raw, scheduleJSON(source)) || !reflect.DeepEqual(source.Object, e.Source.Receipt.Object) {
		return out, media.ErrRecovery
	}
	sourceMS := source.File.EndsAt.Sub(source.File.StartsAt).Milliseconds()
	deliveryMS := int64(math.Round(*asset.DurationSeconds * 1000))
	if _, err = media.SampleWindows(sourceMS); err != nil {
		return out, media.ErrRecovery
	}
	if _, err = media.SampleWindows(deliveryMS); err != nil || math.Abs(float64(deliveryMS-sourceMS)) > math.Max(5000, float64(sourceMS)*.05) {
		return out, media.ErrRecovery
	}
	claimHash, _, _, err := mediaProbeReceiptAt(ctx, tx, copyID, "media_dispatch", "media_task", originID, *origin.Claim, origin.Request.Work.Authority, "")
	if err != nil {
		return out, err
	}
	out = mediaProbeParent{state.Request.Work, state.Request.Plan.BodySHA256, state.Request.Plan.ResultID, hex.EncodeToString(hashBytes(state.Request.ResultBody)),
		origin.Request.Work.OperationID, verified.Plan.ResultID, hex.EncodeToString(hashBytes(verified.ResultBody)), originID, envelope, copyID, claimHash, origin.Claim.ClaimedAt, source.File, e.Source, *asset, visibility}
	return out, nil
}

type mediaProbeChunk struct {
	Kind, Part, OperationID string
	Index, Count, Total     int
	Body                    []byte
}

func mediaProbeChunkID(r mediaRequest, c mediaProbeChunk) string {
	return mediaDigest(struct {
		Domain, Task, Envelope, Operation, Kind, Part string
		Index                                         int
	}{"media-probe-chunk-v1", r.Work.TaskID, r.Plan.BodySHA256, c.OperationID, c.Kind, c.Part, c.Index})
}

func mediaProbeChunksAt(ctx context.Context, tx pgx.Tx, r mediaRequest) ([]mediaProbeChunk, error) {
	rows, err := tx.Query(ctx, `SELECT id,kind,chunk_kind,candidate_operation_id,part_number,chunk_count,total_bytes,body,body_sha256,request_sha256,object_sha256,operation_id,phase,step,observed_at,claim_operation_id,receipt_operation_id,manifest_sha256
 FROM app.media_source_progress WHERE task_id=$1 AND candidate_operation_id IS NOT NULL ORDER BY candidate_operation_id,chunk_kind,part_number LIMIT 49`, r.Work.TaskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := []mediaProbeChunk{}
	descriptors, descriptorCount, total := 0, 0, 0
	for rows.Next() {
		var c mediaProbeChunk
		var id, request, envelope, op, phase, step string
		var hash []byte
		var at time.Time
		var claim, receipt, manifest *string
		if err = rows.Scan(&id, &c.Kind, &c.Part, &c.OperationID, &c.Index, &c.Count, &c.Total, &c.Body, &hash, &request, &envelope, &op, &phase, &step, &at, &claim, &receipt, &manifest); err != nil {
			return nil, err
		}
		if id != mediaProbeChunkID(r, c) || !canonicalID(c.OperationID) || request != r.Work.RequestSHA256 || envelope != r.Plan.BodySHA256 || op != r.Work.OperationID || phase != "read" || step != string(r.Work.Stage) ||
			!at.Equal(r.Work.CheckedAt.Truncate(time.Microsecond)) || claim != nil || receipt != nil || manifest != nil || !bytes.Equal(hash, hashBytes(c.Body)) || len(c.Body) == 0 {
			return nil, media.ErrRecovery
		}
		if c.Kind == "probe_descriptor" {
			if (c.Part != "selected_delivery" && c.Part != "local_presentation") || c.Count < 1 || c.Count > 8 || c.Index < 0 || c.Index >= c.Count || c.Total < 1 || c.Total > 8<<20 || len(c.Body) > 1<<20 {
				return nil, media.ErrRecovery
			}
			descriptors += len(c.Body)
			descriptorCount++
		} else {
			if c.Index != 0 || c.Count != 1 || c.Total != len(c.Body) || len(c.Body) > 1<<20 || (c.Kind != "probe_header" && c.Kind != "probe_evidence") || c.Kind == "probe_header" && (c.Part != "header" || len(c.Body) > 64<<10) || c.Kind == "probe_evidence" && c.Part != "evidence" && c.Part != "proof" && c.Part != "runtime" && c.Part != "commitment" {
				return nil, media.ErrRecovery
			}
			total += len(c.Body)
		}
		all = append(all, c)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	var count, other int
	if count, other, err = mediaDiagnosticUsage(ctx, tx, r.Work.TaskID); err != nil {
		return nil, err
	}
	if len(all) > 48 || descriptorCount > 16 || descriptors > 16<<20 || total > mediaBodyLimit || count > 32 || other > mediaBodyLimit {
		return nil, media.ErrRecovery
	}
	return all, nil
}

func mediaDiagnosticUsage(ctx context.Context, tx pgx.Tx, task string) (int, int, error) {
	var count, total int
	// Descriptor bodies have their own bound; all retained row framing shares the diagnostic budget.
	err := tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE kind<>'probe_descriptor'),coalesce(sum(
 CASE WHEN kind='probe_descriptor' THEN 0 ELSE octet_length(body) END + 4 +
 pg_column_size(ROW(id,task_id,kind,phase,claim_operation_id,claim_task_id,receipt_operation_id,candidate_operation_id,chunk_kind,chunk_count,total_bytes,request_sha256,step,part_number,operation_id,object_sha256,manifest_sha256,observed_at,body_sha256))),0)
 FROM app.media_source_progress WHERE task_id=$1`, task).Scan(&count, &total)
	return count, total, err
}

func mediaInsertProbeChunks(ctx context.Context, tx pgx.Tx, r mediaRequest, chunks []mediaProbeChunk) error {
	all, err := mediaProbeChunksAt(ctx, tx, r)
	if err != nil {
		return err
	}
	for _, c := range chunks {
		found := false
		for _, old := range all {
			if mediaProbeChunkID(r, old) == mediaProbeChunkID(r, c) {
				if !reflect.DeepEqual(old, c) {
					return media.ErrConflict
				}
				found = true
			}
		}
		if found {
			continue
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.media_source_progress(id,task_id,kind,phase,request_sha256,step,part_number,operation_id,object_sha256,observed_at,body,body_sha256,candidate_operation_id,chunk_kind,chunk_count,total_bytes)
 VALUES($1,$2,$3,'read',$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`, mediaProbeChunkID(r, c), r.Work.TaskID, c.Kind, r.Work.RequestSHA256, string(r.Work.Stage), c.Index, r.Work.OperationID, r.Plan.BodySHA256, r.Work.CheckedAt, c.Body, hashBytes(c.Body), c.OperationID, c.Part, c.Count, c.Total)
		if err != nil {
			return err
		}
	}
	_, err = mediaProbeChunksAt(ctx, tx, r)
	return err
}

func mediaProbeResultBody(result media.Result, resolved mediaProbeResolved) ([]byte, error) {
	d := resolved.RetainedDecode
	if result.Probe == nil || d == nil || d.Receipt == nil || !bytes.Equal(scheduleJSON(*result.Probe), scheduleJSON(d.Record.Evidence)) {
		return nil, media.ErrRecovery
	}
	for _, sample := range d.Record.Evidence.Samples {
		if sample.ObservedAt.After(result.ObservedAt) {
			return nil, media.ErrValidation
		}
	}
	if result.TaskID != resolved.Work.TaskID || result.RequestSHA256 != resolved.Work.RequestSHA256 {
		return nil, media.ErrValidation
	}
	body := scheduleJSON(mediaPrivateResult{Version: 2, Result: result, Probe: d.Receipt, RuntimeManifestBytes: len(d.Record.RuntimeManifest)})
	if len(body) > mediaBodyLimit {
		return nil, media.ErrValidation
	}
	return body, nil
}

type mediaProbeDecodeCommitment struct {
	SchemaVersion            string `json:"schema_version"`
	TaskID                   string `json:"task_id"`
	RequestSHA256            string `json:"request_sha256"`
	EnvelopeSHA256           string `json:"envelope_sha256"`
	TaskPlanReceiptSHA256    string `json:"task_plan_receipt_sha256"`
	PreparationOperationID   string `json:"preparation_operation_id"`
	PreparationReceiptSHA256 string `json:"preparation_receipt_sha256"`
	PreparationHeaderSHA256  string `json:"preparation_header_sha256"`
	EvidenceBytes            string `json:"evidence_bytes"`
	EvidenceSHA256           string `json:"evidence_sha256"`
	ProofBytes               string `json:"proof_bytes"`
	ProofBytesSHA256         string `json:"proof_bytes_sha256"`
	ProofSHA256              string `json:"proof_sha256"`
	RuntimeManifestBytes     string `json:"runtime_manifest_bytes"`
	RuntimeManifestSHA256    string `json:"runtime_manifest_sha256"`
	ImageSHA256              string `json:"image_sha256"`
	VerifierVersion          string `json:"verifier_version"`
}

func mediaProbeValidateDecode(r mediaProbeResolved, record mediaProbeDecodeRecord, now time.Time) (mediaProbeDecodeCommitment, error) {
	var zero mediaProbeDecodeCommitment
	var p mediaProbeWireProof
	e := record.Evidence
	evidence := scheduleJSON(e)
	if len(e.Samples) != 6 || len(evidence) > 1<<20 || len(record.Proof) > 1<<20 || len(record.RuntimeManifest) == 0 || len(record.RuntimeManifest) > 1<<20 || mediaProbeCanonical(record.Proof, &p) != nil {
		return zero, media.ErrValidation
	}
	result := media.Result{TaskID: r.Work.TaskID, OperationID: r.Work.OperationID, MutationOperationID: r.Work.MutationOperationID, RequestSHA256: r.Work.RequestSHA256, Stage: media.StageProbe, Outcome: media.OutcomeObserved, ObservedAt: now, Probe: &e}
	if media.ValidateResult(r.Work, result, now) != nil || r.Work.Probe == nil || p.SchemaVersion != "1" || p.TaskID != r.Work.TaskID || p.RequestSHA256 != r.Work.RequestSHA256 || p.EnvelopeSHA256 != r.EnvelopeSHA256 ||
		p.TaskPlanReceiptSHA256 != r.PlanReceiptSHA256 || p.PreparationOperationID != r.Preparation.OperationID || p.PreparationReceiptSHA256 != r.Preparation.ReceiptSHA256 || p.PreparationHeaderSHA256 != r.Preparation.HeaderSHA256 ||
		p.EvidenceBytes != strconv.Itoa(len(evidence)) || p.EvidenceSHA256 != mediaProbeRawHash(evidence) || p.RuntimeManifestBytes != strconv.Itoa(len(record.RuntimeManifest)) || p.RuntimeManifestSHA256 != mediaProbeRawHash(record.RuntimeManifest) ||
		p.ImageSHA256 != e.ImageSHA256 || p.VerifierVersion != e.VerifierVersion || p.ParserModuleSum != "h1:qcX5h+kh3RDUQsvWzS0G8NdLquHi6eY3Ap67ywzIjgY=" || p.ParserGoModSum != "h1:9jzVfwCo1+TC6yz+TKDBt9gIshzI9fhVE7M5AhcOSnQ=" || p.ParserLicenseSHA256 != "6ab761c390bd51fe7608f0b0d7c1861ea5f1e2d2f1444747d107f9f7ab6645de" {
		return zero, media.ErrValidation
	}
	var presentation mediaProbeWirePresentation
	if mediaProbeCanonical(r.Record.LocalPresentation, &presentation) != nil || len(presentation.Inputs) < 1 || len(presentation.Inputs) > 2 || len(p.Clocks) != len(presentation.Inputs)+1 {
		return zero, media.ErrValidation
	}
	for i, sample := range e.Samples {
		target, duration, bytesHash := media.SourceTarget, e.Input.SourceDurationMillis, r.Parent.Source.SHA256
		if i >= 3 {
			target, duration, bytesHash = media.DeliveryTarget, e.Input.DeliveryDurationMillis, r.Preparation.LocalPresentationSHA256
		}
		windows, err := media.SampleWindows(duration)
		if err != nil || sample.Target != target || sample.Window != windows[i%3] || sample.BytesSHA256 != bytesHash || sample.ObservedAt.Before(r.Work.CheckedAt) || sample.ObservedAt.After(now) || sample.ObservedAt.Location() != time.UTC {
			return zero, media.ErrValidation
		}
		videoHash, audioHash := r.Parent.Source.SHA256, r.Parent.Source.SHA256
		if i >= 3 {
			videoHash = presentation.Inputs[0].SHA256
			audioHash = presentation.Inputs[len(presentation.Inputs)-1].SHA256
		}
		if sample.Video.InputSHA256 != videoHash || sample.Audio.InputSHA256 != audioHash || sample.Video.Codec != "h264" || sample.Audio.Codec != "aac" {
			return zero, media.ErrValidation
		}
	}
	var deliveryOrigin, deliveryStart *big.Rat
	for i, clock := range p.Clocks {
		input := r.Parent.Source.SHA256
		kinds := []string{"video", "audio"}
		if i > 0 {
			input = presentation.Inputs[i-1].SHA256
			if len(presentation.Inputs) == 2 {
				kinds = []string{presentation.Inputs[i-1].Preimage.Role}
			}
		}
		if clock.InputSHA256 != input || len(clock.Tracks) != len(kinds) {
			return zero, media.ErrValidation
		}
		origin, err := mediaProbeRational(clock.OriginSeconds, false)
		if err != nil {
			return zero, err
		}
		if i > 0 {
			if deliveryOrigin != nil && deliveryOrigin.Cmp(origin) != 0 {
				return zero, media.ErrValidation
			}
			deliveryOrigin = new(big.Rat).Set(origin)
		}
		var minimum *big.Rat
		lastIndex := int64(-1)
		seen := map[string]bool{}
		for _, track := range clock.Tracks {
			index, err := mediaProbeDecimal(track.Index, false)
			base, e2 := mediaProbeRational(track.TimeBase, true)
			start, e3 := mediaProbeSigned(track.StartPTS)
			if err != nil || e2 != nil || e3 != nil || index <= lastIndex || seen[track.Kind] || track.Kind != "video" && track.Kind != "audio" {
				return zero, media.ErrValidation
			}
			allowed := false
			for _, kind := range kinds {
				if kind == track.Kind {
					allowed = true
				}
			}
			if !allowed {
				return zero, media.ErrValidation
			}
			seen[track.Kind] = true
			lastIndex = index
			startSeconds := new(big.Rat).Mul(new(big.Rat).SetInt64(start), base)
			if minimum == nil || startSeconds.Cmp(minimum) < 0 {
				minimum = startSeconds
			}
			frames := [3][]int64{}
			lastExact := [3]*big.Rat{}
			lastWindow := int64(-1)
			for _, frame := range track.Frames {
				pts, err := mediaProbeSigned(frame.PTS)
				samples, e2 := mediaProbeDecimal(frame.Samples, track.Kind == "audio")
				ordinal, e3 := mediaProbeDecimal(frame.WindowOrdinal, false)
				if err != nil || e2 != nil || e3 != nil || ordinal > 2 || ordinal < lastWindow || track.Kind == "video" && samples != 0 {
					return zero, media.ErrValidation
				}
				sample := e.Samples[ordinal]
				if i > 0 {
					sample = e.Samples[ordinal+3]
				}
				exact := new(big.Rat).Mul(new(big.Rat).SetInt64(pts), base)
				exact.Sub(exact, origin)
				if exact.Cmp(big.NewRat(sample.Window.StartMillis, 1000)) < 0 || exact.Cmp(big.NewRat(sample.Window.EndMillis, 1000)) >= 0 || lastExact[ordinal] != nil && exact.Cmp(lastExact[ordinal]) < 0 {
					return zero, media.ErrValidation
				}
				lastExact[ordinal] = exact
				ms, err := mediaProbeClockMillis(pts, base, origin)
				if err != nil {
					return zero, err
				}
				group := frames[ordinal]
				if len(group) > 0 && ms < group[len(group)-1] {
					return zero, media.ErrValidation
				}
				frames[ordinal] = append(group, ms)
				lastWindow = ordinal
			}
			for ordinal, group := range frames {
				if len(group) == 0 {
					return zero, media.ErrValidation
				}
				sample := e.Samples[ordinal]
				if i > 0 {
					sample = e.Samples[ordinal+3]
				}
				evidence := sample.Video
				if track.Kind == "audio" {
					evidence = sample.Audio
				}
				if evidence.Index != int(index) || evidence.InputSHA256 != input || evidence.Frames != uint64(len(group)) || evidence.FirstFrameMillis != group[0] || evidence.LastFrameMillis != group[len(group)-1] {
					return zero, media.ErrValidation
				}
			}
		}
		if minimum == nil || minimum.Cmp(origin) < 0 || (i == 0 || len(presentation.Inputs) == 1) && minimum.Cmp(origin) != 0 {
			return zero, media.ErrValidation
		}
		if i > 0 && (deliveryStart == nil || minimum.Cmp(deliveryStart) < 0) {
			deliveryStart = new(big.Rat).Set(minimum)
		}
	}
	if deliveryStart == nil || deliveryOrigin == nil || deliveryStart.Cmp(deliveryOrigin) != 0 {
		return zero, media.ErrValidation
	}
	return mediaProbeDecodeCommitment{"1", r.Work.TaskID, r.Work.RequestSHA256, r.EnvelopeSHA256, r.PlanReceiptSHA256, r.Preparation.OperationID, r.Preparation.ReceiptSHA256, r.Preparation.HeaderSHA256,
		strconv.Itoa(len(evidence)), mediaProbeRawHash(evidence), strconv.Itoa(len(record.Proof)), mediaProbeRawHash(record.Proof), mediaProbeHash("probe-decode-proof-v1", record.Proof), strconv.Itoa(len(record.RuntimeManifest)), mediaProbeRawHash(record.RuntimeManifest), e.ImageSHA256, e.VerifierVersion}, nil
}

func mediaProbeSigned(s string) (int64, error) {
	n, e := strconv.ParseInt(s, 10, 64)
	if e != nil || strconv.FormatInt(n, 10) != s {
		return 0, media.ErrValidation
	}
	return n, nil
}
func mediaProbeRational(r mediaProbeWireRational, positive bool) (*big.Rat, error) {
	n, e := mediaProbeSigned(r.Numerator)
	d, e2 := mediaProbeDecimal(r.Denominator, true)
	if e != nil || e2 != nil || positive && n <= 0 {
		return nil, media.ErrValidation
	}
	v := new(big.Rat).SetFrac(big.NewInt(n), big.NewInt(d))
	if v.Num().String() != r.Numerator || v.Denom().String() != r.Denominator {
		return nil, media.ErrValidation
	}
	return v, nil
}
func mediaProbeClockMillis(pts int64, base, origin *big.Rat) (int64, error) {
	v := new(big.Rat).Mul(new(big.Rat).SetInt64(pts), base)
	v.Sub(v, origin)
	v.Mul(v, big.NewRat(1000, 1))
	if v.Sign() < 0 {
		return 0, media.ErrValidation
	}
	q := new(big.Int).Quo(v.Num(), v.Denom())
	if !q.IsInt64() {
		return 0, media.ErrValidation
	}
	return q.Int64(), nil
}

func mediaProbeDecodeChunks(id string, r mediaProbeDecodeRecord, c mediaProbeDecodeCommitment) []mediaProbeChunk {
	out := []mediaProbeChunk{}
	for _, item := range []struct {
		name string
		raw  []byte
	}{{"evidence", scheduleJSON(r.Evidence)}, {"proof", r.Proof}, {"runtime", r.RuntimeManifest}, {"commitment", scheduleJSON(c)}} {
		out = append(out, mediaProbeChunk{"probe_evidence", item.name, id, 0, 1, len(item.raw), item.raw})
	}
	return out
}

func mediaProbeDecodeAt(ctx context.Context, tx pgx.Tx, r mediaRequest, resolved mediaProbeResolved, own string, now time.Time) (*mediaProbeRetainedDecode, error) {
	chunks, err := mediaProbeChunksAt(ctx, tx, r)
	if err != nil {
		return nil, err
	}
	id := mediaKey("probe_decode_evidence_v1", r.Work.TaskID, nil)
	var record mediaProbeDecodeRecord
	var commitment mediaProbeDecodeCommitment
	count := 0
	for _, c := range chunks {
		if c.Kind != "probe_evidence" {
			continue
		}
		if c.OperationID != id {
			return nil, media.ErrRecovery
		}
		count++
		switch c.Part {
		case "evidence":
			err = mediaProbeCanonical(c.Body, &record.Evidence)
		case "proof":
			record.Proof = bytes.Clone(c.Body)
		case "runtime":
			record.RuntimeManifest = bytes.Clone(c.Body)
		case "commitment":
			err = mediaProbeCanonical(c.Body, &commitment)
		default:
			return nil, media.ErrRecovery
		}
		if err != nil {
			return nil, media.ErrRecovery
		}
	}
	if count == 0 {
		return nil, nil
	}
	if count != 4 {
		return nil, media.ErrRecovery
	}
	expected, err := mediaProbeValidateDecode(resolved, record, now)
	if err != nil || expected != commitment {
		return nil, media.ErrRecovery
	}
	hash, at, confirmed, err := mediaProbeReceiptAt(ctx, tx, id, "media_probe_evidence", "recording", r.Work.Probe.Input.Binding.RecordingID, commitment, r.Work.Authority, own)
	if err != nil {
		return nil, err
	}
	retained := &mediaProbeRetainedDecode{Record: record}
	if confirmed {
		retained.Receipt = &mediaProbeDecodeReceipt{id, hash, mediaProbeRawHash(scheduleJSON(commitment)), r.Work.TaskID, r.Work.RequestSHA256, r.Plan.BodySHA256, resolved.Preparation.ReceiptSHA256, commitment.EvidenceSHA256, commitment.ProofSHA256, commitment.ProofBytesSHA256, commitment.RuntimeManifestSHA256, at}
	}
	return retained, nil
}

type mediaProbePreparationCommitment struct {
	Version                                                                           int
	ParentTaskID, ParentEnvelopeSHA256, ParentSHA256, HeaderSHA256, HeaderBytesSHA256 string
	HeaderBytes                                                                       int
	SelectedSHA256, PresentationSHA256                                                string
}

func mediaProbePreparationCommit(parent mediaProbeParent, r mediaProbePreparation) mediaProbePreparationCommitment {
	return mediaProbePreparationCommitment{1, parent.ParentWork.TaskID, parent.ParentEnvelopeSHA256, mediaDigest(parent), mediaProbeHash("probe-preparation-v1", r.Header), mediaProbeRawHash(r.Header), len(r.Header), mediaProbeHash("selected-delivery-v1", r.SelectedDelivery), mediaProbeHash("local-presentation-v1", r.LocalPresentation)}
}

func mediaProbePreparationChunks(id string, r mediaProbePreparation) []mediaProbeChunk {
	chunks := []mediaProbeChunk{{"probe_header", "header", id, 0, 1, len(r.Header), r.Header}}
	for _, item := range []struct {
		kind string
		body []byte
	}{{"selected_delivery", r.SelectedDelivery}, {"local_presentation", r.LocalPresentation}} {
		count := (len(item.body) + (1 << 20) - 1) / (1 << 20)
		for offset, index := 0, 0; offset < len(item.body); offset, index = offset+(1<<20), index+1 {
			chunks = append(chunks, mediaProbeChunk{"probe_descriptor", item.kind, id, index, count, len(item.body), item.body[offset:min(offset+(1<<20), len(item.body))]})
		}
	}
	return chunks
}

func mediaProbePreparationAt(ctx context.Context, tx pgx.Tx, state mediaState, id, own string) (mediaProbePreparation, mediaProbePreparationReceipt, mediaProbePreparationCommitment, error) {
	var record mediaProbePreparation
	var receipt mediaProbePreparationReceipt
	var commitment mediaProbePreparationCommitment
	parent, err := mediaProbeParentAt(ctx, tx, state)
	if err != nil {
		return record, receipt, commitment, err
	}
	chunks, err := mediaProbeChunksAt(ctx, tx, state.Request)
	if err != nil {
		return record, receipt, commitment, err
	}
	selected := []mediaProbeChunk{}
	for _, c := range chunks {
		if c.OperationID != id {
			continue
		}
		selected = append(selected, c)
		switch c.Part {
		case "header":
			record.Header = bytes.Clone(c.Body)
		case "selected_delivery":
			record.SelectedDelivery = append(record.SelectedDelivery, c.Body...)
		case "local_presentation":
			record.LocalPresentation = append(record.LocalPresentation, c.Body...)
		default:
			return record, receipt, commitment, media.ErrRecovery
		}
	}
	if _, err = mediaProbeValidatePreparation(parent, record); err != nil {
		return record, receipt, commitment, media.ErrRecovery
	}
	expected := mediaProbePreparationChunks(id, record)
	if len(expected) != len(selected) {
		return record, receipt, commitment, media.ErrRecovery
	}
	for _, c := range expected {
		found := false
		for _, got := range selected {
			if reflect.DeepEqual(c, got) {
				found = true
			}
		}
		if !found {
			return record, receipt, commitment, media.ErrRecovery
		}
	}
	if id != mediaKey("probe_preparation", state.Work.TaskID, mediaProbeHash("probe-preparation-v1", record.Header)) {
		return record, receipt, commitment, media.ErrRecovery
	}
	commitment = mediaProbePreparationCommit(parent, record)
	hash, at, confirmed, err := mediaProbeReceiptAt(ctx, tx, id, "media_probe_preparation", "media_task", state.Work.TaskID, commitment, state.Request.Work.Authority, own)
	if err != nil {
		return record, receipt, commitment, err
	}
	if confirmed {
		receipt = mediaProbePreparationReceipt{id, hash, commitment.HeaderSHA256, commitment.SelectedSHA256, commitment.PresentationSHA256, at}
	}
	return record, receipt, commitment, nil
}

func mediaProbeRequest(ctx context.Context, tx pgx.Tx, parent mediaState, origin, task, preparationID string, at time.Time) (mediaRequest, error) {
	p, err := mediaProbeParentAt(ctx, tx, parent)
	if err != nil || origin != p.OriginTaskID || parent.Result == nil || at.Before(parent.Result.ObservedAt) || task != mediaKey("probe", parent.Work.TaskID, preparationID) {
		return mediaRequest{}, media.ErrRecovery
	}
	record, receipt, _, err := mediaProbePreparationAt(ctx, tx, parent, preparationID, "")
	if err != nil || receipt.ConfirmedAt.IsZero() || at.Before(receipt.ConfirmedAt) {
		return mediaRequest{}, media.ErrRecovery
	}
	input, err := mediaProbeValidatePreparation(p, record)
	if err != nil {
		return mediaRequest{}, err
	}
	w := mediaChildWork(parent.Request, task, media.StageProbe, at)
	w.MutationOperationID = p.CopyClaimOperationID
	w.Probe = &media.ProbeWork{Source: p.Source, Asset: p.Asset, Input: input, VisibilityRevision: p.VisibilityRevision}
	w.RequestSHA256, err = media.WorkRequestDigest(w)
	if err != nil {
		return mediaRequest{}, err
	}
	c := mediaChildContext(parent, task, "probe")
	c.OriginTaskID, c.OriginEnvelopeSHA256, c.OriginClaimID = p.OriginTaskID, p.OriginEnvelopeSHA256, p.CopyClaimOperationID
	c.PreparationID, c.PreparationSHA256, c.PreparationReceiptSHA256 = preparationID, receipt.HeaderSHA256, receipt.ReceiptSHA256
	return mediaMakePrivateRequest(w, parent.Request.Plan.EventReceiptID, parent.Request.Plan.RootID, parent.Work.TaskID, parent.Request.Plan.ResultID, c)
}

func (s *MediaStore) mediaProbeResolvedAt(ctx context.Context, tx pgx.Tx, state mediaState, own string) (mediaProbeResolved, error) {
	var out mediaProbeResolved
	r := state.Request
	if r.Context == nil || r.Context.Purpose != "probe" || r.Work.Probe == nil {
		return out, media.ErrValidation
	}
	// The current state walk already independently validated every ancestor's receipts.
	parentRequest, err := mediaRequestAt(ctx, tx, r.Plan.PredecessorID)
	if err != nil {
		return out, err
	}
	now := state.Work.CheckedAt
	originRequest, err := mediaRequestAt(ctx, tx, r.Context.OriginTaskID)
	if err != nil {
		return out, err
	}
	claim, err := mediaClaimAt(ctx, tx, originRequest, "", now)
	if err != nil || claim == nil {
		return out, media.ErrRecovery
	}
	parentResult, err := mediaResultAt(ctx, tx, parentRequest, claim, "", now)
	if err != nil || parentResult == nil {
		return out, media.ErrRecovery
	}
	parent := mediaState{Request: parentRequest, Work: parentRequest.Work, Claim: claim, Result: parentResult}
	parent.Work.CheckedAt = now
	if parentRequest.Work.Reconcile != nil {
		parent.Origin = &mediaState{Request: originRequest, Work: originRequest.Work, Claim: claim}
	}
	p, err := mediaProbeParentAt(ctx, tx, parent)
	if err != nil {
		return out, err
	}
	record, receipt, _, err := mediaProbePreparationAt(ctx, tx, parent, r.Context.PreparationID, "")
	if err != nil || receipt.HeaderSHA256 != r.Context.PreparationSHA256 || receipt.ReceiptSHA256 != r.Context.PreparationReceiptSHA256 {
		return out, media.ErrRecovery
	}
	planHash, _, _, err := mediaProbeReceiptAt(ctx, tx, r.Plan.PlanReceiptID, "media_task_plan", "media_task", r.Work.TaskID, r.Plan, r.Work.Authority, "")
	if err != nil {
		return out, err
	}
	out = mediaProbeResolved{Work: r.Work, EnvelopeSHA256: r.Plan.BodySHA256, PlanReceiptSHA256: planHash, Parent: p, Preparation: receipt, Record: record}
	out.RetainedDecode, err = mediaProbeDecodeAt(ctx, tx, r, out, own, now)
	return out, err
}

func (s *MediaStore) mediaProbeContext(ctx context.Context, c mediaProbeCapability, input media.ProbeInput) error {
	if c.work.Probe == nil || input != c.work.Probe.Input {
		return media.ErrValidation
	}
	return s.mediaPreparationContext(ctx, mediaPreparationCapability{c.parent, c.issuer, c.deliveryContext, c.delivery, c.deadline})
}

func mediaProbeCapabilityMatches(c mediaProbeCapability, r mediaProbeResolved) bool {
	return reflect.DeepEqual(c.work, r.Work) && c.envelopeSHA256 == r.EnvelopeSHA256 && c.planReceiptSHA256 == r.PlanReceiptSHA256 && reflect.DeepEqual(c.parent, r.Parent) && c.preparation == r.Preparation
}

func mediaProbeCanonical(raw []byte, value any) error {
	if len(raw) == 0 || !utf8.Valid(raw) || json.Unmarshal(raw, value) != nil || !bytes.Equal(raw, scheduleJSON(value)) {
		return media.ErrValidation
	}
	return nil
}

func mediaProbeHash(domain string, raw []byte) string {
	return hex.EncodeToString(hashBytes(append([]byte(domain+"\x00"), raw...)))
}
func mediaProbeRawHash(raw []byte) string { return hex.EncodeToString(hashBytes(raw)) }
func mediaProbeHex(s string) bool {
	if len(s) != 64 {
		return false
	}
	b, e := hex.DecodeString(s)
	return e == nil && hex.EncodeToString(b) == s
}
func mediaProbeDecimal(s string, positive bool) (int64, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || positive && n == 0 || strconv.FormatInt(n, 10) != s {
		return 0, media.ErrValidation
	}
	return n, nil
}

func mediaProbeDescriptor(kind, domain string, raw []byte) mediaProbeWireChunks {
	c := mediaProbeWireChunks{kind, strconv.Itoa(len(raw)), mediaProbeRawHash(raw), mediaProbeHash(domain, raw), []string{}}
	for start := 0; start < len(raw); start += 1 << 20 {
		c.ChunkSHA256 = append(c.ChunkSHA256, mediaProbeRawHash(raw[start:min(start+(1<<20), len(raw))]))
	}
	return c
}

func mediaProbeBinding(b media.Binding) mediaProbeWireBinding {
	return mediaProbeWireBinding{b.Environment, b.RecordingID, b.PartID, b.SourceKey, b.SourceSHA256, strconv.FormatUint(b.SourceGeneration, 10), strconv.FormatUint(b.Generation, 10)}
}

func mediaProbeValidatePreparation(p mediaProbeParent, record mediaProbePreparation) (media.ProbeInput, error) {
	var h mediaProbeWireHeader
	var selected mediaProbeWireSelected
	var presentation mediaProbeWirePresentation
	zero := media.ProbeInput{}
	if len(record.Header) > 64<<10 || len(record.SelectedDelivery) > 8<<20 || len(record.LocalPresentation) > 8<<20 ||
		mediaProbeCanonical(record.Header, &h) != nil || mediaProbeCanonical(record.SelectedDelivery, &selected) != nil || mediaProbeCanonical(record.LocalPresentation, &presentation) != nil {
		return zero, media.ErrValidation
	}
	assetHash, err := media.AssetDigest(p.Asset)
	if err != nil || p.Asset.DurationSeconds == nil {
		return zero, media.ErrValidation
	}
	sourceMS := p.SourceFile.EndsAt.Sub(p.SourceFile.StartsAt).Milliseconds()
	deliveryMS := int64(math.Round(*p.Asset.DurationSeconds * 1000))
	binding := mediaProbeBinding(p.Asset.Binding)
	source := mediaProbeWireReceipt{p.SourceResultOperationID, p.SourceResultSHA256}
	asset := mediaProbeWireReceipt{p.ParentResultOperationID, p.ParentResultSHA256}
	expected := mediaProbeWireHeader{"1", source, asset, binding, strconv.FormatInt(p.Source.Receipt.Size, 10), assetHash, strconv.FormatInt(sourceMS, 10), strconv.FormatInt(deliveryMS, 10), media.ProbePolicyVersion, "stream-h264-aac-single-v1",
		mediaProbeDescriptor("selected_delivery", "selected-delivery-v1", record.SelectedDelivery), mediaProbeDescriptor("local_presentation", "local-presentation-v1", record.LocalPresentation)}
	if !reflect.DeepEqual(h, expected) || selected.SchemaVersion != "1" || selected.Binding != binding || selected.AccountID != p.Asset.AccountID || selected.UID != p.Asset.UID || selected.AssetSHA256 != assetHash ||
		selected.AssetObservedAtNS != strconv.FormatInt(p.Asset.ObservedAt.UnixNano(), 10) || selected.SourceResult != source || selected.AssetResult != asset || selected.SelectionPolicy != h.SelectionPolicy ||
		presentation.SchemaVersion != "1" || presentation.SelectedDeliverySHA256 != h.Selected.DomainSHA256 || presentation.SerializationPolicy != "local-hls-six-decimal-v1" ||
		presentation.Source != (mediaProbeWireFile{"source.mp4", strconv.FormatInt(p.Source.Receipt.Size, 10), p.Source.SHA256, "mp4"}) {
		return zero, media.ErrValidation
	}
	if err = mediaProbeDescriptorGraph(selected, presentation); err != nil {
		return zero, err
	}
	return media.ProbeInput{Binding: p.Asset.Binding, AccountID: p.Asset.AccountID, UID: p.Asset.UID, AssetSHA256: assetHash, ManifestSHA256: h.Selected.DomainSHA256, SourceDurationMillis: sourceMS, DeliveryDurationMillis: deliveryMS, PolicyVersion: media.ProbePolicyVersion}, nil
}

func mediaProbeDescriptorGraph(s mediaProbeWireSelected, p mediaProbeWirePresentation) error {
	if len(s.Manifests) < 1 || len(s.Manifests) > 3 || len(s.Media) < 1 || len(s.Media) > 2 || len(p.Inputs) != len(s.Media) || len(s.Blobs) == 0 || len(s.Blobs) > 16386 {
		return media.ErrValidation
	}
	roles := map[string]int{"master": 0, "muxed": 1, "video": 2, "audio": 3}
	manifests := map[string]mediaProbeWireManifest{}
	receipts := map[string]bool{}
	lastRole := -1
	for _, m := range s.Manifests {
		rank, ok := roles[m.Role]
		n, e := mediaProbeDecimal(m.Bytes, true)
		if !ok || rank <= lastRole || e != nil || n > 1<<20 || !mediaProbeHex(m.SHA256) || !mediaProbeRefID(m.ReceiptID) || receipts[m.ReceiptID] {
			return media.ErrValidation
		}
		if _, exists := manifests[m.SHA256]; exists {
			return media.ErrValidation
		}
		manifests[m.SHA256] = m
		receipts[m.ReceiptID] = true
		lastRole = rank
	}
	c := s.Choice
	if !mediaProbeHex(c.AttributesSHA256) || c.AudioMode != "muxed" && c.AudioMode != "separate" {
		return media.ErrValidation
	}
	if c.Mode == "direct" {
		if len(s.Manifests) != 1 || c.VariantOrdinal != nil || c.AudioOrdinal != nil || c.AudioGroup != nil || c.AudioMode != "muxed" || c.AudioManifestSHA256 != nil {
			return media.ErrValidation
		}
	} else if c.Mode == "master" {
		if s.Manifests[0].Role != "master" || c.VariantOrdinal == nil || len(s.Manifests) != len(s.Media)+1 {
			return media.ErrValidation
		}
		if _, e := mediaProbeDecimal(*c.VariantOrdinal, false); e != nil {
			return e
		}
	} else {
		return media.ErrValidation
	}
	for _, m := range s.Manifests {
		if c.Mode == "direct" || m.Role == "master" {
			if m.ParentSHA256 != nil || m.ReferenceOrdinal != nil {
				return media.ErrValidation
			}
		} else {
			if m.ParentSHA256 == nil || *m.ParentSHA256 != s.Manifests[0].SHA256 || m.ReferenceOrdinal == nil {
				return media.ErrValidation
			}
			if _, e := mediaProbeDecimal(*m.ReferenceOrdinal, false); e != nil {
				return e
			}
		}
	}
	if c.AudioMode == "muxed" && (len(s.Media) != 1 || s.Media[0].Role != "muxed" || c.AudioManifestSHA256 != nil) || c.AudioMode == "separate" && (len(s.Media) != 2 || s.Media[0].Role != "video" || s.Media[1].Role != "audio" || c.AudioManifestSHA256 == nil) {
		return media.ErrValidation
	}
	if s.Media[0].ManifestSHA256 != c.VideoManifestSHA256 || len(s.Media) == 2 && s.Media[1].ManifestSHA256 != *c.AudioManifestSHA256 {
		return media.ErrValidation
	}
	if c.AudioMode == "separate" && (c.Mode != "master" || c.AudioOrdinal == nil || c.AudioGroup == nil || *c.AudioGroup == "") {
		return media.ErrValidation
	}
	if c.AudioOrdinal != nil {
		if ordinal, e := mediaProbeDecimal(*c.AudioOrdinal, false); e != nil || ordinal >= 64 {
			return media.ErrValidation
		}
	}
	referenceLimits := map[string]int{}
	for _, m := range s.Media {
		if _, exists := referenceLimits[m.ManifestSHA256]; exists {
			return media.ErrValidation
		}
		referenceLimits[m.ManifestSHA256] = len(m.Segments)
		if m.Init != nil {
			referenceLimits[m.ManifestSHA256]++
		}
	}
	blobs := map[string]mediaProbeWireBlob{}
	used := map[string]bool{}
	origins := map[string]map[string]bool{}
	acquisitions := map[string]map[string]bool{}
	ordinals := map[string]map[int64]bool{}
	total := int64(0)
	lastID := ""
	for _, b := range s.Blobs {
		a := b.Acquisition
		n, e := mediaProbeDecimal(a.Bytes, true)
		if e != nil || n > 16<<30 || a.ReceiptID <= lastID || !mediaProbeRefID(a.ReceiptID) || !mediaProbeRefID(a.ResourceID) || receipts[a.ReceiptID] ||
			a.AccountID != s.AccountID || a.UID != s.UID || a.SourceGeneration != s.Binding.SourceGeneration || a.StreamGeneration != s.Binding.StreamGeneration || !mediaProbeHex(a.SHA256) {
			return media.ErrValidation
		}
		if _, ok := referenceLimits[a.ParentManifestSHA256]; !ok {
			return media.ErrValidation
		}
		ordinal, e := mediaProbeDecimal(a.ReferenceOrdinal, false)
		if e != nil || ordinal >= int64(referenceLimits[a.ParentManifestSHA256]) || ordinals[a.ParentManifestSHA256][ordinal] {
			return media.ErrValidation
		}
		if ordinals[a.ParentManifestSHA256] == nil {
			ordinals[a.ParentManifestSHA256] = map[int64]bool{}
		}
		ordinals[a.ParentManifestSHA256][ordinal] = true
		if acquisitions[a.ParentManifestSHA256] == nil {
			acquisitions[a.ParentManifestSHA256] = map[string]bool{}
		}
		acquisitions[a.ParentManifestSHA256][a.SHA256] = true
		if _, e = mediaProbeDecimal(a.ObservedAtNS, true); e != nil {
			return e
		}
		if b.Container != "mp4" && b.Container != "fmp4" && b.Container != "mpegts" && b.Container != "adts" {
			return media.ErrValidation
		}
		if old, ok := blobs[a.SHA256]; ok {
			if old.Acquisition.Bytes != a.Bytes || old.Container != b.Container {
				return media.ErrValidation
			}
		} else {
			if total > (16<<30)-n {
				return media.ErrValidation
			}
			total += n
			blobs[a.SHA256] = b
		}
		lastID = a.ReceiptID
	}
	slices := map[mediaProbeWireContent]bool{}
	sliceBytes := int64(0)
	validContent := func(c mediaProbeWireContent, manifest string) bool {
		b, ok := blobs[c.BlobSHA256]
		if !ok || !mediaProbeHex(c.SliceSHA256) || !acquisitions[manifest][c.BlobSHA256] {
			return false
		}
		n, _ := mediaProbeDecimal(b.Acquisition.Bytes, true)
		offset, e := mediaProbeDecimal(c.Offset, false)
		length, e2 := mediaProbeDecimal(c.Length, true)
		if e != nil || e2 != nil || offset > n || length > n-offset || offset == 0 && length == n && c.SliceSHA256 != c.BlobSHA256 {
			return false
		}
		used[c.BlobSHA256] = true
		if origins[manifest] == nil {
			origins[manifest] = map[string]bool{}
		}
		origins[manifest][c.BlobSHA256] = true
		if !slices[c] {
			if sliceBytes > (16<<30)-length {
				return false
			}
			sliceBytes += length
			slices[c] = true
		}
		return true
	}
	files := map[string]mediaProbeWireFile{}
	lastName := ""
	for _, f := range p.Files {
		if f.Name <= lastName || strings.ContainsAny(f.Name, "/\\\x00") || len(f.Name) > 80 || !mediaProbeHex(f.SHA256) {
			return media.ErrValidation
		}
		if _, e := mediaProbeDecimal(f.Bytes, true); e != nil {
			return e
		}
		files[f.Name] = f
		lastName = f.Name
	}
	if files["source.mp4"] != p.Source {
		return media.ErrValidation
	}
	usedFiles := map[string]bool{"source.mp4": true}
	playlistBytes := int64(0)
	for ordinal, m := range s.Media {
		manifest, ok := manifests[m.ManifestSHA256]
		if !ok || manifest.Role != m.Role || len(m.Segments) == 0 || len(m.Segments) > 8192 {
			return media.ErrValidation
		}
		sequence, e := mediaProbeDecimal(m.MediaSequence, false)
		duration, e2 := mediaProbeDecimal(m.DurationUS, true)
		if e != nil || e2 != nil || duration > media.MaximumRecordingDuration.Microseconds() {
			return media.ErrValidation
		}
		input := p.Inputs[ordinal]
		i := input.Preimage
		if input.SHA256 != mediaProbeHash("local-input-v1", scheduleJSON(i)) || i.SchemaVersion != "1" || i.Role != m.Role || i.MediaPlanOrdinal != strconv.Itoa(ordinal) || i.SelectedDeliverySHA256 != p.SelectedDeliverySHA256 ||
			i.Playlist.Name != m.Role+".m3u8" || i.Playlist.Container != "m3u8" || files[i.Playlist.Name] != i.Playlist {
			return media.ErrValidation
		}
		usedFiles[i.Playlist.Name] = true
		playlistSize, e := mediaProbeDecimal(i.Playlist.Bytes, true)
		if e != nil || playlistSize > (2<<20)-playlistBytes {
			return media.ErrValidation
		}
		playlistBytes += playlistSize
		references := []mediaProbeWireReference{}
		at := int64(0)
		for index, segment := range m.Segments {
			seq, e := mediaProbeDecimal(segment.Sequence, false)
			d, e2 := mediaProbeDecimal(segment.DurationUS, true)
			start, e3 := mediaProbeDecimal(segment.DeclaredStartUS, false)
			if e != nil || e2 != nil || e3 != nil || sequence > math.MaxInt64-int64(index) || seq != sequence+int64(index) || start != at || d > duration-at || !validContent(segment.Content, m.ManifestSHA256) || !reflect.DeepEqual(segment.Init, m.Init) {
				return media.ErrValidation
			}
			at += d
			indexString := strconv.Itoa(index)
			if index == 0 && segment.Init != nil {
				if !validContent(*segment.Init, m.ManifestSHA256) {
					return media.ErrValidation
				}
				references = append(references, mediaProbeWireReference{nil, "init", *segment.Init, ""})
			}
			references = append(references, mediaProbeWireReference{&indexString, "segment", segment.Content, ""})
		}
		if at != duration || len(i.References) != len(references) {
			return media.ErrValidation
		}
		inputFiles := map[string]bool{i.Playlist.Name: true}
		for index, want := range references {
			got := i.References[index]
			if got.Kind != want.Kind || !reflect.DeepEqual(got.SegmentOrdinal, want.SegmentOrdinal) || got.Content != want.Content {
				return media.ErrValidation
			}
			b := blobs[got.Content.BlobSHA256]
			ext := map[string]string{"mp4": "mp4", "fmp4": "m4s", "mpegts": "ts", "adts": "aac"}[b.Container]
			f, exists := files[got.BlobName]
			if !exists || f.Name != "b-"+b.Acquisition.SHA256+"."+ext || f.SHA256 != b.Acquisition.SHA256 || f.Bytes != b.Acquisition.Bytes || f.Container != b.Container {
				return media.ErrValidation
			}
			usedFiles[f.Name] = true
			inputFiles[f.Name] = true
		}
		if len(i.Files) != len(inputFiles) {
			return media.ErrValidation
		}
		last := ""
		for _, f := range i.Files {
			if f.Name <= last || !inputFiles[f.Name] || files[f.Name] != f {
				return media.ErrValidation
			}
			last = f.Name
		}
	}
	if len(used) != len(blobs) || len(usedFiles) != len(files) {
		return media.ErrValidation
	}
	for _, b := range s.Blobs {
		if !origins[b.Acquisition.ParentManifestSHA256][b.Acquisition.SHA256] {
			return media.ErrValidation
		}
	}
	return nil
}

func mediaProbeRefID(s string) bool {
	if len(s) == 0 || len(s) > 256 {
		return false
	}
	for _, c := range []byte(s) {
		if c < 33 || c > 126 {
			return false
		}
	}
	return true
}

type mediaProbeWireBinding struct {
	Environment      string `json:"environment"`
	RecordingID      string `json:"recording_id"`
	PartID           string `json:"part_id"`
	SourceKey        string `json:"source_key"`
	SourceSHA256     string `json:"source_sha256"`
	SourceGeneration string `json:"source_generation"`
	StreamGeneration string `json:"stream_generation"`
}

type mediaProbeWireReceipt struct {
	OperationID string `json:"operation_id"`
	BodySHA256  string `json:"body_sha256"`
}

type mediaProbeWireManifest struct {
	Role             string  `json:"role"`
	ReceiptID        string  `json:"receipt_id"`
	ParentSHA256     *string `json:"parent_sha256"`
	ReferenceOrdinal *string `json:"reference_ordinal"`
	Bytes            string  `json:"bytes"`
	SHA256           string  `json:"sha256"`
}

type mediaProbeWireAcquisition struct {
	ReceiptID            string  `json:"receipt_id"`
	ResourceID           string  `json:"resource_id"`
	ParentManifestSHA256 string  `json:"parent_manifest_sha256"`
	ReferenceOrdinal     string  `json:"reference_ordinal"`
	AccountID            string  `json:"account_id"`
	UID                  string  `json:"uid"`
	SourceGeneration     string  `json:"source_generation"`
	StreamGeneration     string  `json:"stream_generation"`
	Bytes                string  `json:"bytes"`
	SHA256               string  `json:"sha256"`
	ObservedAtNS         string  `json:"observed_at_ns"`
	Validator            *string `json:"validator"`
}

type mediaProbeWireBlob struct {
	Acquisition mediaProbeWireAcquisition `json:"acquisition"`
	Container   string                    `json:"container"`
}

type mediaProbeWireContent struct {
	BlobSHA256  string `json:"blob_sha256"`
	Offset      string `json:"offset"`
	Length      string `json:"length"`
	SliceSHA256 string `json:"slice_sha256"`
}

type mediaProbeWireVariant struct {
	Mode                string  `json:"mode"`
	VariantOrdinal      *string `json:"variant_ordinal"`
	AttributesSHA256    string  `json:"attributes_sha256"`
	VideoManifestSHA256 string  `json:"video_manifest_sha256"`
	AudioMode           string  `json:"audio_mode"`
	AudioOrdinal        *string `json:"audio_ordinal"`
	AudioGroup          *string `json:"audio_group"`
	AudioManifestSHA256 *string `json:"audio_manifest_sha256"`
}

type mediaProbeWireSegment struct {
	Sequence        string                 `json:"sequence"`
	DurationUS      string                 `json:"duration_us"`
	DeclaredStartUS string                 `json:"declared_start_us"`
	Content         mediaProbeWireContent  `json:"content"`
	Init            *mediaProbeWireContent `json:"init"`
}

type mediaProbeWireMediaPlan struct {
	Role           string                  `json:"role"`
	ManifestSHA256 string                  `json:"manifest_sha256"`
	MediaSequence  string                  `json:"media_sequence"`
	DurationUS     string                  `json:"duration_us"`
	Init           *mediaProbeWireContent  `json:"init"`
	Segments       []mediaProbeWireSegment `json:"segments"`
}

type mediaProbeWireSelected struct {
	SchemaVersion     string                    `json:"schema_version"`
	Binding           mediaProbeWireBinding     `json:"binding"`
	AccountID         string                    `json:"account_id"`
	UID               string                    `json:"uid"`
	AssetSHA256       string                    `json:"asset_sha256"`
	AssetObservedAtNS string                    `json:"asset_observed_at_ns"`
	SourceResult      mediaProbeWireReceipt     `json:"source_result"`
	AssetResult       mediaProbeWireReceipt     `json:"asset_result"`
	SelectionPolicy   string                    `json:"selection_policy"`
	Manifests         []mediaProbeWireManifest  `json:"manifests"`
	Choice            mediaProbeWireVariant     `json:"choice"`
	Media             []mediaProbeWireMediaPlan `json:"media"`
	Blobs             []mediaProbeWireBlob      `json:"blobs"`
}

type mediaProbeWireFile struct {
	Name      string `json:"name"`
	Bytes     string `json:"bytes"`
	SHA256    string `json:"sha256"`
	Container string `json:"container"`
}

type mediaProbeWireReference struct {
	SegmentOrdinal *string               `json:"segment_ordinal"`
	Kind           string                `json:"kind"`
	Content        mediaProbeWireContent `json:"content"`
	BlobName       string                `json:"blob_name"`
}

type mediaProbeWireInput struct {
	SchemaVersion          string                    `json:"schema_version"`
	Role                   string                    `json:"role"`
	SelectedDeliverySHA256 string                    `json:"selected_delivery_sha256"`
	MediaPlanOrdinal       string                    `json:"media_plan_ordinal"`
	Playlist               mediaProbeWireFile        `json:"playlist"`
	References             []mediaProbeWireReference `json:"references"`
	Files                  []mediaProbeWireFile      `json:"files"`
}

type mediaProbeWireInputCommit struct {
	SHA256   string              `json:"sha256"`
	Preimage mediaProbeWireInput `json:"preimage"`
}

type mediaProbeWirePresentation struct {
	SchemaVersion          string                      `json:"schema_version"`
	SelectedDeliverySHA256 string                      `json:"selected_delivery_sha256"`
	Source                 mediaProbeWireFile          `json:"source"`
	Inputs                 []mediaProbeWireInputCommit `json:"inputs"`
	Files                  []mediaProbeWireFile        `json:"files"`
	SerializationPolicy    string                      `json:"serialization_policy"`
}

type mediaProbeWireChunks struct {
	Kind           string   `json:"kind"`
	PreimageBytes  string   `json:"preimage_bytes"`
	PreimageSHA256 string   `json:"preimage_sha256"`
	DomainSHA256   string   `json:"domain_sha256"`
	ChunkSHA256    []string `json:"chunk_sha256"`
}

type mediaProbeWireHeader struct {
	SchemaVersion      string                `json:"schema_version"`
	SourceResult       mediaProbeWireReceipt `json:"source_result"`
	AssetResult        mediaProbeWireReceipt `json:"asset_result"`
	Binding            mediaProbeWireBinding `json:"binding"`
	SourceBytes        string                `json:"source_bytes"`
	AssetSHA256        string                `json:"asset_sha256"`
	SourceDurationMS   string                `json:"source_duration_ms"`
	DeliveryDurationMS string                `json:"delivery_duration_ms"`
	ProbePolicy        string                `json:"probe_policy"`
	SelectionPolicy    string                `json:"selection_policy"`
	Selected           mediaProbeWireChunks  `json:"selected"`
	Presentation       mediaProbeWireChunks  `json:"presentation"`
}

type mediaProbeWireRational struct {
	Numerator   string `json:"numerator"`
	Denominator string `json:"denominator"`
}

type mediaProbeWireFrame struct {
	PTS           string `json:"pts"`
	Samples       string `json:"samples"`
	WindowOrdinal string `json:"window_ordinal"`
}

type mediaProbeWireTrack struct {
	Index    string                 `json:"index"`
	Kind     string                 `json:"kind"`
	TimeBase mediaProbeWireRational `json:"time_base"`
	StartPTS string                 `json:"start_pts"`
	Frames   []mediaProbeWireFrame  `json:"frames"`
}

type mediaProbeWireClock struct {
	InputSHA256   string                 `json:"input_sha256"`
	OriginSeconds mediaProbeWireRational `json:"origin_seconds"`
	Tracks        []mediaProbeWireTrack  `json:"tracks"`
}

type mediaProbeWireProof struct {
	SchemaVersion            string                `json:"schema_version"`
	TaskID                   string                `json:"task_id"`
	RequestSHA256            string                `json:"request_sha256"`
	EnvelopeSHA256           string                `json:"envelope_sha256"`
	TaskPlanReceiptSHA256    string                `json:"task_plan_receipt_sha256"`
	PreparationOperationID   string                `json:"preparation_operation_id"`
	PreparationReceiptSHA256 string                `json:"preparation_receipt_sha256"`
	PreparationHeaderSHA256  string                `json:"preparation_header_sha256"`
	EvidenceBytes            string                `json:"evidence_bytes"`
	EvidenceSHA256           string                `json:"evidence_sha256"`
	RuntimeManifestBytes     string                `json:"runtime_manifest_bytes"`
	RuntimeManifestSHA256    string                `json:"runtime_manifest_sha256"`
	ImageSHA256              string                `json:"image_sha256"`
	VerifierVersion          string                `json:"verifier_version"`
	ParserModuleSum          string                `json:"parser_module_sum"`
	ParserGoModSum           string                `json:"parser_go_mod_sum"`
	ParserLicenseSHA256      string                `json:"parser_license_sha256"`
	Clocks                   []mediaProbeWireClock `json:"clocks"`
}
