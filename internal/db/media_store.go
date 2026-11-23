package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var mediaEnvironment = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type MediaOptions struct {
	Environment, StreamAccountID    string
	DiscoveryPlanning               bool
	SourceInventory, SourceTransfer bool
	SourceBucket, SourceAccountID   string
	SourceCapacity                  *media.SourceCapacityLimits
}

type MediaStore struct {
	live    *LiveStore
	options MediaOptions
}

func NewMediaStore(store *LiveStore, options MediaOptions) *MediaStore {
	return &MediaStore{live: store, options: options}
}

type mediaPlan struct {
	Version                                                             int
	TaskID, OperationID, EventReceiptID, RequestSHA256, BodySHA256      string
	BodySize                                                            int
	RootID, PredecessorID, PredecessorResultID, ResultID, NaturalSHA256 string
	PlanReceiptID                                                       string `json:",omitempty"`
	PredecessorClaimID                                                  string `json:",omitempty"`
}

type mediaTaskContext struct {
	Purpose, PlanReceiptID, SourcePlanID                                  string
	PredecessorKind, PredecessorEnvelopeSHA256, PredecessorReceiptID      string
	OriginTaskID, OriginEnvelopeSHA256, OriginClaimID, VerificationTaskID string
	ScanID, ReadKind                                                      string
	Page                                                                  int
	PreparationID, PreparationSHA256, PreparationReceiptSHA256            string `json:",omitempty"`
}

type mediaTaskEnvelope struct {
	Version int
	Work    media.Work
	Context mediaTaskContext
}

type mediaRequest struct {
	Plan                       mediaPlan
	Work                       media.Work
	Context                    *mediaTaskContext
	Raw, ClaimBody, ResultBody []byte
}

type mediaState struct {
	Request  mediaRequest
	Work     media.Work
	Claim    *mediaClaim
	Result   *media.Result
	Readback *mediaReadback
	Origin   *mediaState
}

func mediaKey(kind, id string, value any) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, append([]byte("media:"+kind+":v1|"+id+"|"), hashBytes(scheduleJSON(value))...)).String()
}

func mediaDigest(value any) string { return hex.EncodeToString(hashBytes(scheduleJSON(value))) }

func (s *MediaStore) mediaInput(ctx context.Context) error {
	if ctx == nil {
		return media.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !s.available() && !(s.sourceStageContext(ctx) && s.sourceAvailable()) {
		return media.ErrUnavailable
	}
	return nil
}

func mediaMakeRequest(work media.Work, event, root, previous, previousResult string) (mediaRequest, error) {
	if work.Dispatched || work.Reconciliation || work.CurrentRetention != nil || work.Verification != nil && work.Verification.Checkpoint != nil || media.ValidateWork(work, work.CheckedAt) != nil {
		return mediaRequest{}, media.ErrValidation
	}
	raw, err := json.Marshal(work)
	if err != nil || len(raw) > mediaBodyLimit {
		return mediaRequest{}, media.ErrValidation
	}
	plan := mediaPlan{Version: 2, TaskID: work.TaskID, OperationID: work.OperationID, EventReceiptID: event, RequestSHA256: work.RequestSHA256,
		BodySHA256: hex.EncodeToString(hashBytes(raw)), BodySize: len(raw), RootID: root, PredecessorID: previous, PredecessorResultID: previousResult,
		ResultID: mediaKey("result", work.TaskID, nil), NaturalSHA256: mediaDigest(struct{ Root, Previous, Request string }{root, previous, work.RequestSHA256})}
	return mediaRequest{Plan: plan, Work: work, Raw: raw}, nil
}

func mediaWorkFromBody(raw []byte) (media.Work, error) {
	work, _, err := mediaDecodeWork(raw)
	return work, err
}

func mediaDecodeWork(raw []byte) (media.Work, *mediaTaskContext, error) {
	var work media.Work
	var metadata *mediaTaskContext
	if len(raw) == 0 || len(raw) > mediaBodyLimit || !utf8.Valid(raw) || json.Unmarshal(raw, &work) != nil {
		return media.Work{}, nil, media.ErrRecovery
	}
	canonical := scheduleJSON(work)
	if work.TaskID == "" {
		var envelope mediaTaskEnvelope
		if json.Unmarshal(raw, &envelope) != nil || envelope.Version != 3 {
			return media.Work{}, nil, media.ErrRecovery
		}
		work, metadata = envelope.Work, &envelope.Context
		canonical = scheduleJSON(envelope)
	}
	if !bytes.Equal(raw, canonical) || work.Dispatched || work.Reconciliation != (work.Stage == media.StageReconciliation) ||
		work.CurrentRetention != nil || work.Verification != nil && work.Verification.Checkpoint != nil || media.ValidateWork(work, work.CheckedAt) != nil {
		return media.Work{}, nil, media.ErrRecovery
	}
	return work, metadata, nil
}

func mediaMakePrivateRequest(work media.Work, event, root, previous, previousResult string, c mediaTaskContext) (mediaRequest, error) {
	if work.Dispatched || work.Reconciliation != (work.Stage == media.StageReconciliation) || work.CurrentRetention != nil ||
		media.ValidateWork(work, work.CheckedAt) != nil || !canonicalID(c.PlanReceiptID) || c.SourcePlanID != work.OperationID ||
		c.PredecessorKind != "confirmed_result" && c.PredecessorKind != "confirmed_claim" {
		return mediaRequest{}, media.ErrValidation
	}
	raw := scheduleJSON(mediaTaskEnvelope{3, work, c})
	if len(raw) > mediaBodyLimit {
		return mediaRequest{}, media.ErrValidation
	}
	p := mediaPlan{Version: 3, TaskID: work.TaskID, OperationID: work.OperationID, EventReceiptID: event, RequestSHA256: work.RequestSHA256,
		BodySHA256: hex.EncodeToString(hashBytes(raw)), BodySize: len(raw), RootID: root, PredecessorID: previous, PredecessorResultID: previousResult,
		ResultID: mediaKey("result", work.TaskID, nil), NaturalSHA256: mediaDigest(struct{ Task, Purpose string }{work.TaskID, c.Purpose}), PlanReceiptID: c.PlanReceiptID}
	if c.PredecessorKind == "confirmed_claim" {
		if previousResult != "" || !canonicalID(c.OriginClaimID) {
			return mediaRequest{}, media.ErrValidation
		}
		p.PredecessorClaimID = c.OriginClaimID
	} else if !canonicalID(previousResult) {
		return mediaRequest{}, media.ErrValidation
	}
	return mediaRequest{Plan: p, Work: work, Context: &c, Raw: raw}, nil
}

func mediaRequestAt(ctx context.Context, tx pgx.Tx, id string) (mediaRequest, error) {
	var r mediaRequest
	var hash, claimHash, resultHash []byte
	var mutation, class, batch, stage, step, prefix string
	var classRevision, revision, generation uint64
	var first, last int
	var snapshot time.Time
	err := tx.QueryRow(ctx, `SELECT task_id,operation_id,event_receipt_id,request_sha256,body,body_sha256,mutation_id,class_id,class_revision,batch_id,revision,stage,
 root_task_id,coalesce(predecessor_id::text,''),coalesce(predecessor_result_id::text,''),result_operation_id,natural_sha256,snapshot_at,
 coalesce(source_generation,0),coalesce(step,''),coalesce(first_part,0),coalesce(last_part,0),coalesce(prefix_sha256,''),
 claim_body,claim_body_sha256,result_body,result_body_sha256,coalesce(plan_receipt_id::text,''),coalesce(predecessor_claim_id::text,'') FROM app.media_work_requests WHERE task_id=$1`, id).Scan(
		&r.Plan.TaskID, &r.Plan.OperationID, &r.Plan.EventReceiptID, &r.Plan.RequestSHA256, &r.Raw, &hash, &mutation, &class, &classRevision, &batch, &revision, &stage,
		&r.Plan.RootID, &r.Plan.PredecessorID, &r.Plan.PredecessorResultID, &r.Plan.ResultID, &r.Plan.NaturalSHA256, &snapshot,
		&generation, &step, &first, &last, &prefix, &r.ClaimBody, &claimHash, &r.ResultBody, &resultHash, &r.Plan.PlanReceiptID, &r.Plan.PredecessorClaimID)
	if err != nil {
		return r, err
	}
	r.Work, r.Context, err = mediaDecodeWork(r.Raw)
	if err != nil {
		return r, err
	}
	expected, err := mediaMakeRequest(r.Work, r.Plan.EventReceiptID, r.Plan.RootID, r.Plan.PredecessorID, r.Plan.PredecessorResultID)
	version := 2
	if r.Context != nil {
		expected, err = mediaMakePrivateRequest(r.Work, r.Plan.EventReceiptID, r.Plan.RootID, r.Plan.PredecessorID, r.Plan.PredecessorResultID, *r.Context)
		version = 3
	}
	r.Plan.Version, r.Plan.BodySize, r.Plan.BodySHA256 = version, len(r.Raw), hex.EncodeToString(hash)
	w := r.Work
	if err != nil || r.Plan != expected.Plan || !bytes.Equal(hash, hashBytes(r.Raw)) || mutation != w.MutationOperationID || class != w.ClassID ||
		classRevision != w.ClassRevision || batch != w.BatchID || revision != w.Revision || stage != string(w.Stage) || !snapshot.Equal(w.CheckedAt.Truncate(time.Microsecond)) ||
		(len(r.ClaimBody) == 0) != (len(claimHash) == 0) || (len(r.ResultBody) == 0) != (len(resultHash) == 0) ||
		len(r.ClaimBody) > 0 && !bytes.Equal(hashBytes(r.ClaimBody), claimHash) || len(r.ResultBody) > 0 && !bytes.Equal(hashBytes(r.ResultBody), resultHash) {
		return r, media.ErrRecovery
	}
	wantGeneration, wantStep, wantFirst, wantLast, wantPrefix := uint64(0), "", 0, 0, ""
	if w.Transfer != nil {
		wantGeneration, wantStep = w.Transfer.Object.Generation, string(w.Transfer.Step)
		if w.Transfer.Batch != nil {
			wantFirst, wantLast, wantPrefix = w.Transfer.Batch.FirstPart, w.Transfer.Batch.LastPart, w.Transfer.Batch.PrefixSHA256
		}
	} else if w.Verification != nil {
		wantGeneration = w.Verification.Object.Object.Generation
	}
	if generation != wantGeneration || step != wantStep || first != wantFirst || last != wantLast || prefix != wantPrefix {
		return r, media.ErrRecovery
	}
	return r, nil
}

func mediaPlanAt(ctx context.Context, tx pgx.Tx, id string) (mediaPlan, []byte, error) {
	r, err := mediaRequestAt(ctx, tx, id)
	return r.Plan, r.Raw, err
}

func mediaInsertRequest(ctx context.Context, tx pgx.Tx, r mediaRequest) error {
	w, p := r.Work, r.Plan
	var generation, step, first, last, prefix any
	if w.Transfer != nil {
		generation, step = w.Transfer.Object.Generation, string(w.Transfer.Step)
		if w.Transfer.Batch != nil {
			first, last, prefix = w.Transfer.Batch.FirstPart, w.Transfer.Batch.LastPart, w.Transfer.Batch.PrefixSHA256
		}
	} else if w.Verification != nil {
		generation = w.Verification.Object.Object.Generation
	}
	_, err := tx.Exec(ctx, `INSERT INTO app.media_work_requests(task_id,operation_id,mutation_id,class_id,class_revision,batch_id,revision,stage,event_receipt_id,
 request_sha256,body,body_sha256,root_task_id,predecessor_id,predecessor_result_id,result_operation_id,natural_sha256,snapshot_at,
 source_generation,step,first_part,last_part,prefix_sha256,plan_receipt_id,predecessor_claim_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,nullif($14,'')::uuid,nullif($15,'')::uuid,$16,$17,$18,$19,$20,$21,$22,$23,nullif($24,'')::uuid,nullif($25,'')::uuid)`,
		w.TaskID, w.OperationID, w.MutationOperationID, w.ClassID, w.ClassRevision, w.BatchID, w.Revision, string(w.Stage), p.EventReceiptID,
		w.RequestSHA256, r.Raw, hashBytes(r.Raw), p.RootID, p.PredecessorID, p.PredecessorResultID, p.ResultID, p.NaturalSHA256, w.CheckedAt,
		generation, step, first, last, prefix, p.PlanReceiptID, p.PredecessorClaimID)
	return err
}

func mediaChainAt(ctx context.Context, tx pgx.Tx, id string) ([]mediaRequest, error) {
	chain := []mediaRequest{}
	seen := map[string]bool{}
	for id != "" {
		if len(chain) >= 500 || seen[id] {
			return nil, media.ErrRecovery
		}
		seen[id] = true
		r, err := mediaRequestAt(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		chain = append(chain, r)
		id = r.Plan.PredecessorID
	}
	if len(chain) == 0 || chain[len(chain)-1].Work.Stage != media.StageDiscovery {
		return nil, media.ErrRecovery
	}
	return chain, nil
}

func (s *MediaStore) mediaRead(ctx context.Context, task, own string, fn func(context.Context, pgx.Tx, mediaState) error) error {
	_, err := s.mediaReadState(ctx, task, own, fn)
	return err
}

func (s *MediaStore) mediaReadState(ctx context.Context, task, own string, fn func(context.Context, pgx.Tx, mediaState) error, extraTasks ...string) (mediaState, error) {
	return s.mediaReadStateFinal(ctx, task, own, fn, nil, extraTasks...)
}

func (s *MediaStore) mediaReadStateFinal(ctx context.Context, task, own string, fn, final func(context.Context, pgx.Tx, mediaState) error, extraTasks ...string) (mediaState, error) {
	if ctx == nil {
		return mediaState{}, media.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return mediaState{}, err
	}
	if !canonicalID(task) || own != "" && !canonicalID(own) {
		return mediaState{}, media.ErrValidation
	}
	if err := s.mediaInput(ctx); err != nil {
		return mediaState{}, err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return mediaState{}, mediaError(err)
	}
	proof, err := s.live.proof(ctx, own, "")
	if err != nil {
		return mediaState{}, mediaError(err)
	}
	state, err := withTx(ctx, s.live.pool, func(ctx context.Context, tx pgx.Tx) (mediaState, error) {
		if err := s.live.checkProof(ctx, tx, proof); err != nil {
			return mediaState{}, err
		}
		state, err := s.mediaStateAt(ctx, tx, task, own, learning, extraTasks...)
		if err != nil {
			return mediaState{}, err
		}
		if fn != nil {
			if err = fn(ctx, tx, state); err != nil {
				return mediaState{}, err
			}
		}
		if _, err = s.mediaPlanAuthority(ctx, tx, state.Request.Plan, state.Request.Work, learning, extraTasks...); err != nil {
			return mediaState{}, err
		}
		now, err := scheduleClock(ctx, tx)
		state.Work.CheckedAt = now
		if state.Work.Stage == media.StageDiscovery {
			var retained bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.media_discovery_requests WHERE task_id=$1)", state.Work.TaskID).Scan(&retained); err != nil {
				return mediaState{}, err
			}
			if retained {
				state.Work.CheckedAt = state.Request.Work.CheckedAt
			}
		}
		if err != nil || media.ValidateWork(state.Work, now) != nil {
			return mediaState{}, media.ErrRecovery
		}
		if err = checkLiveDelivery(ctx, tx); err != nil {
			return mediaState{}, err
		}
		if final != nil {
			if err = final(ctx, tx, state); err != nil {
				return mediaState{}, err
			}
		}
		return state, nil
	})
	if err != nil {
		return mediaState{}, mediaError(err)
	}
	return state, nil
}

func (s *MediaStore) LoadWork(ctx context.Context, id string) (media.Work, error) {
	state, err := s.mediaReadState(ctx, id, "", nil)
	if err != nil {
		return media.Work{}, err
	}
	return state.Work, nil
}

func (s *MediaStore) mediaPlanWork(ctx context.Context, work media.Work, receipt string) error {
	if err := s.mediaInput(ctx); err != nil {
		return err
	}
	if !canonicalID(receipt) || media.ValidateWork(work, time.Now().UTC()) != nil {
		return media.ErrValidation
	}
	if work.Stage != media.StageDiscovery || work.Discovery.Cursor != "" {
		return media.ErrUnavailable
	}
	request, err := mediaMakeRequest(work, receipt, work.TaskID, "", "")
	if err != nil {
		return err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return mediaError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		retained, err := discoveryRequestAt(ctx, tx, work.TaskID)
		if err == nil {
			if !s.options.DiscoveryPlanning {
				return live.Authority{}, media.ErrUnavailable
			}
			bound, err := discoveryDeliveryAt(ctx, tx, work.ClassID)
			if err != nil || bound.ID != retained.ID {
				return live.Authority{}, ErrStaleAttempt
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return live.Authority{}, err
		}
		return s.mediaPlanAuthority(ctx, tx, request.Plan, work, learning)
	}
	_, err = s.live.critical(ctx, liveCommand{ID: work.OperationID, Kind: "media_plan", ActorID: work.Authority.AccountID, ResourceKind: "media_task", ResourceID: work.TaskID, Payload: request.Plan}, auth,
		func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "INSERT INTO app.media_retention_batches(batch_id) VALUES($1) ON CONFLICT DO NOTHING", work.BatchID); err != nil {
				return err
			}
			return mediaInsertRequest(ctx, tx, request)
		}, func(ctx context.Context, tx pgx.Tx) (any, error) {
			stored, err := mediaRequestAt(ctx, tx, work.TaskID)
			if err != nil || stored.Plan != request.Plan || !bytes.Equal(stored.Raw, request.Raw) {
				return nil, media.ErrRecovery
			}
			return request.Plan, nil
		})
	return mediaError(err)
}

func (s *MediaStore) mediaPlanAuthority(ctx context.Context, tx pgx.Tx, plan mediaPlan, work media.Work, proof learningProof, extraTasks ...string) (live.Authority, error) {
	epoch, stamp, err := s.live.payments.lock(ctx, tx)
	if err != nil {
		return live.Authority{}, err
	}
	if epoch != proof.Finance.Epoch || stamp != proof.Finance.Revision || proof.Security.Epoch != epoch {
		return live.Authority{}, media.ErrRecovery
	}
	if err = exportSecurityCurrent(ctx, tx, proof.Security); err != nil {
		return live.Authority{}, err
	}
	if err = learningFinanceCurrent(ctx, tx, proof.Finance); err != nil {
		return live.Authority{}, err
	}
	events, err := s.live.liveEventRecords(ctx, tx, "")
	if err != nil {
		return live.Authority{}, err
	}
	var bound *liveAppliedEvent
	for i := range events {
		if events[i].Event.ReceiptID == plan.EventReceiptID {
			if bound != nil {
				return live.Authority{}, media.ErrRecovery
			}
			bound = &events[i]
		}
	}
	if bound == nil || bound.Event.Event != "recording.completed" || bound.ClassID != work.ClassID || bound.ClassRevision != work.ClassRevision {
		return live.Authority{}, media.ErrRecovery
	}
	r, err := s.live.liveEventSchedule(ctx, tx, *bound)
	if err != nil {
		return live.Authority{}, err
	}
	if r.Mutation.BatchID != work.BatchID || r.Mutation.Work.Authority != work.Authority {
		return live.Authority{}, media.ErrRecovery
	}
	discovery := work
	var ancestors []mediaRequest
	if plan.PredecessorID != "" {
		ancestors, err = mediaChainAt(ctx, tx, plan.PredecessorID)
		if err != nil {
			return live.Authority{}, err
		}
		discovery = ancestors[len(ancestors)-1].Work
	}
	d := discovery.Discovery
	if d == nil || discovery.Authority != work.Authority || discovery.ClassID != work.ClassID || discovery.ClassRevision != work.ClassRevision || discovery.BatchID != work.BatchID || d.Environment != s.options.Environment || d.AccountID != s.live.options.ProviderAccountID || d.AccountID != bound.Event.AccountID || d.OwnerID != bound.Event.OwnerID || d.MeetingID != bound.Event.MeetingID || d.OccurrenceID != bound.Event.OccurrenceID {
		return live.Authority{}, media.ErrRecovery
	}
	anchors, keys, err := scheduleLockPlan(ctx, tx, r.Mutation)
	if err != nil {
		return live.Authority{}, err
	}
	if err = lockAnchors(ctx, tx, false, anchors...); err != nil {
		return live.Authority{}, err
	}
	keys = append(keys, "media_batch:"+work.BatchID, "media_task:"+work.TaskID, "webhook:"+plan.EventReceiptID)
	for _, task := range extraTasks {
		if !canonicalID(task) {
			return live.Authority{}, media.ErrValidation
		}
		keys = append(keys, "media_task:"+task)
	}
	if work.Transfer != nil {
		keys = append(keys, "media_task:"+mediaSuccessorTask(plan))
	}
	for _, ancestor := range ancestors {
		keys = append(keys, "media_task:"+ancestor.Work.TaskID)
	}
	if err = scheduleLocks(ctx, tx, keys...); err != nil {
		return live.Authority{}, err
	}
	if err = s.discoveryPlanAt(ctx, tx, plan, work); err != nil {
		return live.Authority{}, err
	}
	stored, _, err := mediaPlanAt(ctx, tx, work.TaskID)
	if err == nil && stored != plan {
		return live.Authority{}, media.ErrConflict
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return live.Authority{}, err
	}
	var batch string
	err = tx.QueryRow(ctx, "SELECT batch_id FROM app.media_retention_batches WHERE batch_id=$1 FOR UPDATE", work.BatchID).Scan(&batch)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return live.Authority{}, err
	}
	rows, err := tx.Query(ctx, "SELECT id FROM app.media_retention_anchors WHERE batch_id=$1 ORDER BY id LIMIT 501 FOR UPDATE", work.BatchID)
	if err != nil {
		return live.Authority{}, err
	}
	count := 0
	for rows.Next() {
		count++
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return live.Authority{}, err
	}
	if count > 500 {
		return live.Authority{}, media.ErrRecovery
	}
	if err = liveEventReceiptAt(ctx, tx, bound.Event, nil); err != nil {
		return live.Authority{}, err
	}
	if _, err = s.live.liveEventSchedule(ctx, tx, *bound); err != nil {
		return live.Authority{}, err
	}
	if err = exportSecurityCurrent(ctx, tx, proof.Security); err != nil {
		return live.Authority{}, err
	}
	if err = learningFinanceCurrent(ctx, tx, proof.Finance); err != nil {
		return live.Authority{}, err
	}
	if err = s.sourceAuthorityAt(ctx, tx, discovery.TaskID, work); err != nil {
		return live.Authority{}, err
	}
	work.CheckedAt, err = scheduleClock(ctx, tx)
	if err != nil || media.ValidateWork(work, work.CheckedAt) != nil {
		return live.Authority{}, media.ErrRecovery
	}
	return work.Authority, nil
}

func mediaError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, media.ErrUnavailable) {
		return media.ErrUnavailable
	}
	mapped := scheduleError(err)
	if mapped == live.ErrUnavailable {
		return media.ErrUnavailable
	}
	return mapped
}

func mediaNil(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	}
	return false
}

func (s *MediaStore) available() bool {
	if s == nil || s.live == nil || s.live.pool == nil || s.live.accounts == nil || s.live.payments == nil || mediaNil(s.live.journal) || mediaNil(s.live.accounts.journal) || mediaNil(s.live.payments.journal) {
		return false
	}
	return s.live.accounts.pool == s.live.pool && s.live.payments.pool == s.live.pool && s.live.payments.accounts == s.live.accounts && mediaEnvironment.MatchString(s.options.Environment) && len(s.options.StreamAccountID) <= 256 && accessText(s.options.StreamAccountID, 1, 256) && strings.TrimSpace(s.options.StreamAccountID) != "" && s.live.options.ProviderAccountID != ""
}
