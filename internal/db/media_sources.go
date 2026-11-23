package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/jackc/pgx/v5"
)

const mediaBodyLimit = 4 << 20

type mediaDiscoverySelection struct {
	Files               []live.RecordingFile
	FinalTaskID, SHA256 string
}

type mediaReconcileIntent struct {
	Purpose string
	UID     *string
	Lookup  media.StreamLookup
}

type mediaCapacityObservation struct {
	AccountID, Environment, CopyOperationID, Resource string
	Limit, Used, Required                             int64
	ObservedAt                                        time.Time
}

func (s *MediaStore) mediaPlanDiscoverySuccessor(ctx context.Context, previousTaskID string) (media.Work, error) {
	task := mediaKey("discovery_page", previousTaskID, nil)
	return s.mediaCommitDerived(ctx, previousTaskID, task, func(ctx context.Context, tx pgx.Tx, parent mediaState, at time.Time) (mediaRequest, error) {
		if err := mediaDiscoveryPrefixAt(ctx, tx, parent.Request, parent.Work.CheckedAt); err != nil {
			return mediaRequest{}, err
		}
		return mediaDiscoveryRequest(parent, task, "discovery_page", at)
	})
}

func (s *MediaStore) mediaPlanDiscoveryFinal(ctx context.Context, scanTaskID string) (media.Work, error) {
	var tail string
	err := s.mediaRead(ctx, scanTaskID, "", func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		scan, e := mediaScanAt(ctx, tx, state.Request, state.Work.CheckedAt)
		if e != nil {
			return e
		}
		if len(scan) < 2 {
			return media.ErrValidation
		}
		tail = scan[len(scan)-1].Request.Work.TaskID
		return nil
	})
	if err != nil {
		return media.Work{}, err
	}
	task := mediaKey("discovery_final", tail, nil)
	return s.mediaCommitDerived(ctx, tail, task, func(ctx context.Context, tx pgx.Tx, parent mediaState, at time.Time) (mediaRequest, error) {
		return mediaDiscoveryRequest(parent, task, "discovery_final", at)
	})
}

func (s *MediaStore) mediaDiscoveryAggregate(ctx context.Context, scanTaskID string) (mediaDiscoverySelection, error) {
	var selected mediaDiscoverySelection
	err := s.mediaRead(ctx, scanTaskID, "", func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		var err error
		selected, err = mediaSelectionAt(ctx, tx, state.Request, state.Work.CheckedAt)
		return err
	})
	if err != nil {
		return mediaDiscoverySelection{}, err
	}
	return selected, nil
}

func (s *MediaStore) mediaPlanEncoding(ctx context.Context, verificationTaskID string) (media.Work, error) {
	task := mediaKey("encoding", verificationTaskID, nil)
	return s.mediaCommitDerived(ctx, verificationTaskID, task, func(ctx context.Context, tx pgx.Tx, parent mediaState, at time.Time) (mediaRequest, error) {
		return s.mediaEncodingRequest(ctx, tx, parent, task, at)
	})
}

func (s *MediaStore) mediaPlanReconciliation(ctx context.Context, originTaskID, predecessorTaskID string, intent mediaReconcileIntent) (media.Work, error) {
	parent := predecessorTaskID
	if parent == "" {
		parent = originTaskID
	}
	task := mediaKey("reconciliation", originTaskID, struct {
		Previous string
		Intent   mediaReconcileIntent
	}{predecessorTaskID, intent})
	return s.mediaCommitDerived(ctx, parent, task, func(ctx context.Context, tx pgx.Tx, previous mediaState, at time.Time) (mediaRequest, error) {
		origin := previous
		if previous.Work.TaskID != originTaskID {
			if previous.Origin == nil || previous.Origin.Work.TaskID != originTaskID {
				return mediaRequest{}, media.ErrRecovery
			}
			origin = *previous.Origin
		}
		return mediaReconciliationRequest(origin, previous, task, intent, at)
	})
}

func (s *MediaStore) mediaRecordCapacity(ctx context.Context, taskID string, observation mediaCapacityObservation) (string, error) {
	own := mediaKey("capacity", taskID, observation)
	body := scheduleJSON(observation)
	var request mediaRequest
	var evidence mediaEvidence
	err := s.mediaRead(ctx, taskID, own, func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if e := mediaValidateCapacity(state.Request, observation, state.Work.CheckedAt); e != nil {
			return e
		}
		request = state.Request
		evidence = mediaBoundEvidence(request, nil, "", body)
		return nil
	})
	if err != nil {
		return "", err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return "", mediaError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		state, e := s.mediaStateAt(ctx, tx, taskID, own, learning)
		if e != nil {
			return live.Authority{}, e
		}
		if state.Request.Plan != request.Plan || mediaValidateCapacity(state.Request, observation, state.Work.CheckedAt) != nil {
			return live.Authority{}, media.ErrRecovery
		}
		return state.Work.Authority, nil
	}
	_, err = s.live.critical(ctx, liveCommand{ID: own, Kind: "media_capacity", ActorID: request.Work.Authority.AccountID, ResourceKind: "media_task", ResourceID: taskID, Payload: evidence}, auth,
		func(ctx context.Context, tx pgx.Tx) error {
			return mediaInsertObservation(ctx, tx, request, nil, "capacity", own, body, observation.ObservedAt)
		},
		func(context.Context, pgx.Tx) (any, error) { return evidence, nil })
	if err != nil {
		return "", mediaError(err)
	}
	return own, nil
}

type mediaDerivedBuilder func(context.Context, pgx.Tx, mediaState, time.Time) (mediaRequest, error)

func (s *MediaStore) mediaCommitDerived(ctx context.Context, parentID, task string, build mediaDerivedBuilder) (media.Work, error) {
	own := mediaKey("task_plan", task, nil)
	var request mediaRequest
	_, err := s.mediaReadState(ctx, parentID, own, func(ctx context.Context, tx pgx.Tx, parent mediaState) error {
		at, e := scheduleClock(ctx, tx)
		if e != nil {
			return e
		}
		old, found := mediaRequestAt(ctx, tx, task)
		if found == nil {
			at = old.Work.CheckedAt
		} else if !errors.Is(found, pgx.ErrNoRows) {
			return found
		}
		request, e = build(ctx, tx, parent, at)
		if e != nil {
			return e
		}
		if request.Work.TaskID != task || request.Plan.PlanReceiptID != own {
			return media.ErrRecovery
		}
		if found == nil && (old.Plan != request.Plan || !bytes.Equal(old.Raw, request.Raw)) {
			return media.ErrConflict
		}
		return nil
	}, task)
	if err != nil {
		return media.Work{}, err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return media.Work{}, mediaError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		parent, e := s.mediaStateAt(ctx, tx, parentID, own, learning, task)
		if e != nil {
			return live.Authority{}, e
		}
		expected, e := build(ctx, tx, parent, request.Work.CheckedAt)
		if e != nil {
			return live.Authority{}, e
		}
		if expected.Plan != request.Plan || !bytes.Equal(expected.Raw, request.Raw) {
			return live.Authority{}, media.ErrRecovery
		}
		return s.mediaPlanAuthority(ctx, tx, request.Plan, request.Work, learning)
	}
	_, err = s.live.critical(ctx, liveCommand{ID: own, Kind: "media_task_plan", ActorID: request.Work.Authority.AccountID, ResourceKind: "media_task", ResourceID: task, Payload: request.Plan}, auth,
		func(ctx context.Context, tx pgx.Tx) error {
			if request.Work.Encoding != nil {
				e := request.Work.Encoding
				tag, err := tx.Exec(ctx, "UPDATE app.media_recording_parts SET stream_generation=$2 WHERE id=$1 AND (stream_generation IS NULL OR stream_generation=$2)", e.Binding.PartID, e.Binding.Generation)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return media.ErrRecovery
				}
			}
			return mediaInsertRequest(ctx, tx, request)
		}, func(context.Context, pgx.Tx) (any, error) { return request.Plan, nil })
	if err != nil {
		return media.Work{}, mediaError(err)
	}
	return s.LoadWork(ctx, task)
}

func mediaChildWork(parent mediaRequest, task string, stage media.Stage, at time.Time) media.Work {
	return media.Work{TaskID: task, OperationID: parent.Work.OperationID, MutationOperationID: mediaKey("dispatch", task, nil),
		ClassID: parent.Work.ClassID, BatchID: parent.Work.BatchID, ClassRevision: parent.Work.ClassRevision, Revision: 1, Authority: parent.Work.Authority, CheckedAt: at, Stage: stage}
}

func mediaChildContext(parent mediaState, task, purpose string) mediaTaskContext {
	return mediaTaskContext{Purpose: purpose, PlanReceiptID: mediaKey("task_plan", task, nil), SourcePlanID: parent.Work.OperationID,
		PredecessorKind: "confirmed_result", PredecessorEnvelopeSHA256: parent.Request.Plan.BodySHA256, PredecessorReceiptID: parent.Request.Plan.ResultID}
}

func mediaDiscoveryRequest(parent mediaState, task, purpose string, at time.Time) (mediaRequest, error) {
	if parent.Request.Work.Discovery == nil || parent.Result == nil || parent.Result.Outcome != media.OutcomeObserved || parent.Result.Discovery == nil || at.Before(parent.Result.ObservedAt) {
		return mediaRequest{}, media.ErrRecovery
	}
	page := parent.Result.Discovery
	d := *parent.Request.Work.Discovery
	c := mediaChildContext(parent, task, purpose)
	c.ReadKind = "occurrence"
	c.ScanID = parent.Work.TaskID
	if parent.Request.Context != nil {
		if parent.Request.Context.Purpose != "discovery_page" {
			return mediaRequest{}, media.ErrRecovery
		}
		c.ScanID = parent.Request.Context.ScanID
		c.Page = parent.Request.Context.Page
	}
	if purpose == "discovery_page" {
		if page.Terminal || page.NextPageToken == "" || !at.Before(page.ObservedAt.Add(15*time.Minute)) || c.Page >= 15 || task != mediaKey("discovery_page", parent.Work.TaskID, nil) {
			return mediaRequest{}, media.ErrRecovery
		}
		c.Page++
		d.Cursor = page.NextPageToken
		observed := page.ObservedAt
		d.CursorObservedAt = &observed
	} else if purpose == "discovery_final" {
		if !page.Terminal || page.NextPageToken != "" || c.Page == 0 || task != mediaKey("discovery_final", parent.Work.TaskID, nil) {
			return mediaRequest{}, media.ErrRecovery
		}
		d.Cursor = ""
		d.CursorObservedAt = nil
	} else {
		return mediaRequest{}, media.ErrValidation
	}
	w := mediaChildWork(parent.Request, task, media.StageDiscovery, at)
	w.Discovery = &d
	var err error
	w.RequestSHA256, err = media.WorkRequestDigest(w)
	if err != nil {
		return mediaRequest{}, err
	}
	return mediaMakePrivateRequest(w, parent.Request.Plan.EventReceiptID, parent.Request.Plan.RootID, parent.Work.TaskID, parent.Request.Plan.ResultID, c)
}

type mediaPrivateResult struct {
	Version              int
	Result               media.Result
	Cursor               string
	Probe                *mediaProbeDecodeReceipt `json:",omitempty"`
	RuntimeManifestBytes int                      `json:",omitempty"`
}

func mediaResultBody(result media.Result) ([]byte, error) {
	v := mediaPrivateResult{Version: 1, Result: result}
	if result.Discovery != nil {
		v.Cursor = result.Discovery.NextPageToken
	}
	body, err := json.Marshal(v)
	if err != nil || len(body) > mediaBodyLimit {
		return nil, media.ErrValidation
	}
	return body, nil
}

func mediaResultFromBody(body []byte) (media.Result, error) {
	var v mediaPrivateResult
	if len(body) == 0 || len(body) > mediaBodyLimit || !utf8.Valid(body) || json.Unmarshal(body, &v) != nil || v.Version != 1 && v.Version != 2 || v.Result.Discovery == nil && v.Cursor != "" {
		return media.Result{}, media.ErrRecovery
	}
	if v.Version == 2 {
		if v.Result.Stage != media.StageProbe || v.Result.Outcome != media.OutcomeObserved || v.Result.Probe == nil || v.Probe == nil || v.RuntimeManifestBytes <= 0 || v.RuntimeManifestBytes > 1<<20 || !bytes.Equal(body, scheduleJSON(v)) {
			return media.Result{}, media.ErrRecovery
		}
		return v.Result, nil
	}
	if v.Probe != nil || v.RuntimeManifestBytes != 0 {
		return media.Result{}, media.ErrRecovery
	}
	if v.Result.Discovery != nil {
		v.Result.Discovery.NextPageToken = v.Cursor
	}
	canonical, err := mediaResultBody(v.Result)
	if err != nil || !bytes.Equal(body, canonical) {
		return media.Result{}, media.ErrRecovery
	}
	return v.Result, nil
}

type mediaSourceBody struct {
	Object          media.ObjectSpec
	File            live.RecordingFile
	DiscoveryTaskID string
}

func mediaTransferTask(discovery media.Work, object media.ObjectSpec) string {
	return mediaKey("transfer", object.SourceKey, struct {
		Class                string
		Revision, Generation uint64
	}{discovery.ClassID, discovery.ClassRevision, object.Generation})
}

func mediaTransferRequest(previous mediaRequest, result media.Result, object media.ObjectSpec, at time.Time) (mediaRequest, error) {
	d := previous.Work.Discovery
	if d == nil || result.Discovery == nil || result.Outcome != media.OutcomeObserved || !result.Discovery.Terminal || result.Discovery.NextPageToken != "" || d.Cursor != "" {
		return mediaRequest{}, media.ErrRecovery
	}
	files, err := media.SelectParts(result.Discovery.Files, d.LayoutPolicy)
	if err != nil {
		return mediaRequest{}, err
	}
	var file *live.RecordingFile
	for i := range files {
		if files[i].Source == object.Source {
			if file != nil {
				return mediaRequest{}, media.ErrConflict
			}
			file = &files[i]
		}
	}
	if file == nil || object.Environment != d.Environment {
		return mediaRequest{}, media.ErrValidation
	}
	key, err := media.SourceKey(d.Environment, file.Source)
	if err != nil || key != object.SourceKey {
		return mediaRequest{}, media.ErrValidation
	}
	recordingID := mediaKey("recording", previous.Work.ClassID, struct{ Environment, Account, Occurrence string }{d.Environment, d.AccountID, d.OccurrenceID})
	partID := mediaKey("part", recordingID, file.Source.FileID)
	task := mediaTransferTask(previous.Work, object)
	w := media.Work{TaskID: task, OperationID: mediaKey("plan", task, nil), MutationOperationID: mediaKey("dispatch", task, nil),
		ClassID: previous.Work.ClassID, BatchID: previous.Work.BatchID, ClassRevision: previous.Work.ClassRevision, Revision: 1, Authority: previous.Work.Authority,
		CheckedAt: at, Stage: media.StageTransfer, Transfer: &media.TransferWork{RecordingID: recordingID, PartID: partID, File: *file, Object: object, Step: media.TransferBegin}}
	w.RequestSHA256, err = media.WorkRequestDigest(w)
	if err != nil {
		return mediaRequest{}, err
	}
	return mediaMakeRequest(w, previous.Plan.EventReceiptID, task, previous.Work.TaskID, previous.Plan.ResultID)
}

func mediaSuccessorTask(plan mediaPlan) string {
	return mediaKey("successor", plan.RootID, struct{ Previous, Result string }{plan.TaskID, plan.ResultID})
}

func mediaSuccessorRequest(previous mediaRequest, result media.Result, at time.Time) (mediaRequest, error) {
	t := previous.Work.Transfer
	if t == nil || result.Transfer == nil || result.Outcome != media.OutcomeObserved {
		return mediaRequest{}, media.ErrRecovery
	}
	cp := result.Transfer
	w := media.Work{OperationID: previous.Work.OperationID, ClassID: previous.Work.ClassID, BatchID: previous.Work.BatchID,
		ClassRevision: previous.Work.ClassRevision, Revision: previous.Work.Revision, Authority: previous.Work.Authority, CheckedAt: at, Stage: media.StageTransfer}
	if t.Step == media.TransferComplete {
		if cp.Completed == nil {
			return mediaRequest{}, media.ErrRecovery
		}
		w.Stage = media.StageVerification
		w.Verification = &media.VerificationWork{RecordingID: t.RecordingID, PartID: t.PartID, Object: *cp.Completed, Parts: append([]media.PartReceipt{}, t.RetainedParts...), ManifestSHA256: cp.ManifestSHA256}
	} else {
		next := *t
		next.RetainedParts = append([]media.PartReceipt{}, t.RetainedParts...)
		next.Upload = &cp.Upload
		if t.Step == media.TransferParts {
			next.RetainedParts = append(next.RetainedParts, cp.Parts...)
		} else if t.Step != media.TransferBegin {
			return mediaRequest{}, media.ErrRecovery
		}
		first := len(next.RetainedParts) + 1
		count := int((next.Object.Size + media.TransferPartBytes - 1) / media.TransferPartBytes)
		next.Step, next.Batch = media.TransferComplete, nil
		if first <= count {
			prefix, err := media.PartPrefixDigest(next.Object, next.RetainedParts)
			if err != nil {
				return mediaRequest{}, err
			}
			next.Step = media.TransferParts
			next.Batch = &media.PartBatch{FirstPart: first, LastPart: min(first+media.MaximumTransferBatchParts-1, count), PrefixSHA256: prefix}
		}
		w.Transfer = &next
	}
	w.TaskID = mediaSuccessorTask(previous.Plan)
	w.MutationOperationID = mediaKey("dispatch", w.TaskID, nil)
	var err error
	w.RequestSHA256, err = media.WorkRequestDigest(w)
	if err != nil {
		return mediaRequest{}, err
	}
	return mediaMakeRequest(w, previous.Plan.EventReceiptID, previous.Plan.RootID, previous.Work.TaskID, previous.Plan.ResultID)
}

func (s *MediaStore) mediaPlanTransfer(ctx context.Context, discoveryTaskID string, object media.ObjectSpec) (media.Work, error) {
	if err := s.mediaInput(ctx); err != nil {
		return media.Work{}, err
	}
	if !canonicalID(discoveryTaskID) {
		return media.Work{}, media.ErrValidation
	}
	var discovery media.Work
	var raw []byte
	err := s.live.pool.QueryRow(ctx, "SELECT body FROM app.media_work_requests WHERE task_id=$1", discoveryTaskID).Scan(&raw)
	if err != nil {
		return media.Work{}, mediaError(err)
	}
	discovery, err = mediaWorkFromBody(raw)
	if err != nil {
		return media.Work{}, err
	}
	task := mediaTransferTask(discovery, object)
	nextTask := mediaSuccessorTask(mediaPlan{RootID: task, TaskID: task, ResultID: mediaKey("result", task, nil)})
	own := mediaKey("plan", task, nil)
	var request mediaRequest
	_, err = s.mediaReadState(ctx, discoveryTaskID, own, func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if state.Result == nil {
			return media.ErrRecovery
		}
		at, err := scheduleClock(ctx, tx)
		if err != nil {
			return err
		}
		existing, e := mediaRequestAt(ctx, tx, task)
		if e == nil {
			at = existing.Work.CheckedAt
		} else if !errors.Is(e, pgx.ErrNoRows) {
			return e
		}
		if err = mediaDiscoverySelectableAt(ctx, tx, state); err != nil {
			return err
		}
		request, err = mediaTransferRequest(state.Request, *state.Result, object, at)
		if err != nil {
			return err
		}
		if e == nil && (existing.Plan != request.Plan || !bytes.Equal(existing.Raw, request.Raw)) {
			return media.ErrConflict
		}
		if e != nil {
			budget, err := media.EstimateTransferBudget(object.Size)
			if err != nil {
				return err
			}
			history, err := liveHistoryAt(ctx, tx)
			if err != nil {
				return err
			}
			if len(history.Operations)+budget.TotalOperations > 500 {
				return media.ErrRecovery
			}
		}
		return nil
	}, task, nextTask)
	if err != nil {
		return media.Work{}, err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return media.Work{}, mediaError(err)
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		state, err := s.mediaStateAt(ctx, tx, discoveryTaskID, own, learning, task, nextTask)
		if err != nil {
			return live.Authority{}, err
		}
		if state.Result == nil {
			return live.Authority{}, media.ErrRecovery
		}
		if err = mediaDiscoverySelectableAt(ctx, tx, state); err != nil {
			return live.Authority{}, err
		}
		expected, err := mediaTransferRequest(state.Request, *state.Result, object, request.Work.CheckedAt)
		if err != nil || expected.Plan != request.Plan || !bytes.Equal(expected.Raw, request.Raw) {
			return live.Authority{}, media.ErrRecovery
		}
		return s.mediaPlanAuthority(ctx, tx, request.Plan, request.Work, learning)
	}
	_, err = s.live.critical(ctx, liveCommand{ID: own, Kind: "media_plan", ActorID: request.Work.Authority.AccountID, ResourceKind: "media_task", ResourceID: task, Payload: request.Plan}, auth,
		func(ctx context.Context, tx pgx.Tx) error { return mediaInsertRequest(ctx, tx, request) },
		func(ctx context.Context, tx pgx.Tx) (any, error) {
			if err := s.mediaInsertSource(ctx, tx, request); err != nil {
				return nil, err
			}
			return request.Plan, nil
		})
	if err != nil {
		return media.Work{}, mediaError(err)
	}
	return s.LoadWork(ctx, task)
}

func (s *MediaStore) mediaPlanSuccessor(ctx context.Context, taskID string) (media.Work, error) {
	var task string
	err := s.mediaRead(ctx, taskID, "", func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if state.Result == nil || state.Result.Outcome != media.OutcomeObserved {
			return media.ErrRecovery
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return err
		}
		next, err := mediaSuccessorRequest(state.Request, *state.Result, now)
		if err != nil {
			return err
		}
		old, e := mediaRequestAt(ctx, tx, next.Work.TaskID)
		if e == nil {
			next, err = mediaSuccessorRequest(state.Request, *state.Result, old.Work.CheckedAt)
			if err != nil || old.Plan != next.Plan || !bytes.Equal(old.Raw, next.Raw) {
				return media.ErrRecovery
			}
		} else if errors.Is(e, pgx.ErrNoRows) {
			if err = mediaInsertRequest(ctx, tx, next); err != nil {
				return err
			}
		} else {
			return e
		}
		task = next.Work.TaskID
		return nil
	})
	if err != nil {
		return media.Work{}, err
	}
	return s.LoadWork(ctx, task)
}

func (s *MediaStore) mediaInsertSource(ctx context.Context, tx pgx.Tx, r mediaRequest) error {
	t := r.Work.Transfer
	if t == nil || t.Step != media.TransferBegin {
		return media.ErrRecovery
	}
	sourceID := mediaKey("source", t.Object.SourceKey, t.Object.Generation)
	previous, err := mediaRequestAt(ctx, tx, r.Plan.PredecessorID)
	if err != nil {
		return err
	}
	result, err := mediaResultAt(ctx, tx, previous, nil, "", r.Work.CheckedAt)
	if err != nil || result == nil || result.Discovery == nil {
		return media.ErrRecovery
	}
	files, err := media.SelectParts(result.Discovery.Files, previous.Work.Discovery.LayoutPolicy)
	if err != nil {
		return err
	}
	sequence := 0
	for i, file := range files {
		if file.Source == t.File.Source {
			sequence = i + 1
		}
	}
	if sequence == 0 {
		return media.ErrRecovery
	}
	originalRecording := r.Plan.PredecessorResultID
	if result.SourceInventory != nil {
		sequence, originalRecording, err = sourceMemberProvenanceAt(ctx, tx, previous, *result, t.File)
		if err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.media_recordings(id,class_id,class_revision,batch_id,environment,provider_account_id,owner_id,meeting_id,occurrence_id,source_operation_id,change_operation_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$10) ON CONFLICT DO NOTHING`,
		t.RecordingID, r.Work.ClassID, r.Work.ClassRevision, r.Work.BatchID, t.Object.Environment, t.File.Source.AccountID, t.File.Source.OwnerID, t.File.Source.MeetingID, t.File.Source.OccurrenceID, originalRecording)
	if err != nil {
		return err
	}
	body := scheduleJSON(mediaSourceBody{t.Object, t.File, r.Plan.PredecessorID})
	_, err = tx.Exec(ctx, `INSERT INTO app.media_sources(id,recording_id,environment,source_key,source_generation,size_bytes,body,body_sha256,discovery_operation_id)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`, sourceID, t.RecordingID, t.Object.Environment, t.Object.SourceKey, t.Object.Generation, t.Object.Size, body, hashBytes(body), r.Plan.PredecessorResultID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.media_recording_parts(id,recording_id,sequence,source_id,source_generation,change_operation_id) VALUES($1,$2,$3,$4,$5,$6)`,
		t.PartID, t.RecordingID, sequence, sourceID, t.Object.Generation, r.Work.OperationID)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.media_retention_anchors(id,batch_id,source_key,generation,hold_revision,obligation_revision,state,change_operation_id)
 SELECT $1,batch_id,$3,$4,hold_revision,obligation_revision,'retained',$5 FROM app.media_retention_batches WHERE batch_id=$2`,
		mediaKey("anchor", t.Object.SourceKey, t.Object.Generation), r.Work.BatchID, t.Object.SourceKey, t.Object.Generation, r.Work.OperationID)
	if err != nil {
		return err
	}
	return mediaSourceProjectionAt(ctx, tx, r)
}

func mediaSourceProjectionAt(ctx context.Context, tx pgx.Tx, r mediaRequest) error {
	t := r.Work.Transfer
	if t == nil || t.Step != media.TransferBegin {
		return media.ErrRecovery
	}
	var class, batch, environment, account, owner, meeting, occurrence, sourceOp, sourceID, partSource, partRecording, change, discovery string
	var revision, generation, partGeneration uint64
	var sequence int
	var size int64
	var body, hash []byte
	err := tx.QueryRow(ctx, `SELECT r.class_id,r.class_revision,r.batch_id,r.environment,r.provider_account_id,r.owner_id,r.meeting_id,r.occurrence_id,r.source_operation_id,
 s.id,s.source_generation,s.size_bytes,s.body,s.body_sha256,s.discovery_operation_id,p.recording_id,p.source_id,p.source_generation,p.change_operation_id,p.sequence
 FROM app.media_recordings r JOIN app.media_sources s ON s.recording_id=r.id JOIN app.media_recording_parts p ON p.source_id=s.id
 WHERE r.id=$1 AND p.id=$2 AND s.environment=$3 AND s.source_key=$4 AND s.source_generation=$5`,
		t.RecordingID, t.PartID, t.Object.Environment, t.Object.SourceKey, t.Object.Generation).Scan(&class, &revision, &batch, &environment, &account, &owner, &meeting, &occurrence, &sourceOp,
		&sourceID, &generation, &size, &body, &hash, &discovery, &partRecording, &partSource, &partGeneration, &change, &sequence)
	expected := scheduleJSON(mediaSourceBody{t.Object, t.File, r.Plan.PredecessorID})
	if err != nil || class != r.Work.ClassID || revision != r.Work.ClassRevision || batch != r.Work.BatchID || environment != t.Object.Environment ||
		account != t.File.Source.AccountID || owner != t.File.Source.OwnerID || meeting != t.File.Source.MeetingID || occurrence != t.File.Source.OccurrenceID ||
		discovery != r.Plan.PredecessorResultID || sourceID != mediaKey("source", t.Object.SourceKey, t.Object.Generation) ||
		generation != t.Object.Generation || size != t.Object.Size || !bytes.Equal(body, expected) || !bytes.Equal(hash, hashBytes(body)) ||
		partRecording != t.RecordingID || partSource != sourceID || partGeneration != generation || change != r.Work.OperationID {
		return media.ErrRecovery
	}
	previous, err := mediaRequestAt(ctx, tx, r.Plan.PredecessorID)
	if err != nil {
		return err
	}
	result, err := mediaResultAt(ctx, tx, previous, nil, "", r.Work.CheckedAt)
	if err != nil || result == nil || result.Discovery == nil || previous.Work.Discovery == nil {
		return media.ErrRecovery
	}
	if result.SourceInventory != nil {
		wantSequence, wantOriginal, err := sourceMemberProvenanceAt(ctx, tx, previous, *result, t.File)
		if err != nil || sequence != wantSequence || sourceOp != wantOriginal {
			return media.ErrRecovery
		}
	} else {
		files, err := media.SelectParts(result.Discovery.Files, previous.Work.Discovery.LayoutPolicy)
		if err != nil || sourceOp != r.Plan.PredecessorResultID || sequence < 1 || sequence > len(files) || !reflect.DeepEqual(files[sequence-1], t.File) {
			return media.ErrRecovery
		}
	}
	var anchorID, anchorSource, state, anchorChange string
	var anchorGeneration, hold, obligation, batchHold, batchObligation uint64
	var claimID, replacement *string
	var claimedAt *time.Time
	err = tx.QueryRow(ctx, `SELECT a.id,a.source_key,a.generation,a.hold_revision,a.obligation_revision,a.state,a.change_operation_id,
 a.claim_operation_id,a.claimed_at,a.replacement_source_key,b.hold_revision,b.obligation_revision
 FROM app.media_retention_anchors a JOIN app.media_retention_batches b ON b.batch_id=a.batch_id
 WHERE a.batch_id=$1 AND a.source_key=$2 AND a.generation=$3`, r.Work.BatchID, t.Object.SourceKey, t.Object.Generation).Scan(
		&anchorID, &anchorSource, &anchorGeneration, &hold, &obligation, &state, &anchorChange, &claimID, &claimedAt, &replacement, &batchHold, &batchObligation)
	if err != nil || anchorID != mediaKey("anchor", t.Object.SourceKey, t.Object.Generation) || anchorSource != t.Object.SourceKey || anchorGeneration != t.Object.Generation ||
		state != "retained" || anchorChange != r.Work.OperationID || claimID != nil || claimedAt != nil || replacement != nil ||
		hold == 0 || obligation == 0 || hold > batchHold || obligation > batchObligation {
		return media.ErrRecovery
	}
	return nil
}

func mediaSameWork(input media.Work, r mediaRequest) bool {
	a, b := input, r.Work
	a.CheckedAt = b.CheckedAt
	a.Dispatched, a.Reconciliation = b.Dispatched, b.Reconciliation
	a.CurrentRetention = nil
	if a.Verification != nil {
		v := *a.Verification
		v.Checkpoint = nil
		a.Verification = &v
	}
	return input.CurrentRetention == nil && reflect.DeepEqual(a, b)
}

func mediaCallerWork(input media.Work, state mediaState) error {
	if err := media.ValidateWork(input, state.Work.CheckedAt); err != nil {
		return err
	}
	if !mediaSameWork(input, state.Request) {
		return media.ErrConflict
	}
	return nil
}

func mediaValidateCapacity(r mediaRequest, o mediaCapacityObservation, now time.Time) error {
	e := r.Work.Encoding
	if e == nil || o.ObservedAt.IsZero() || o.ObservedAt.Before(r.Work.CheckedAt) || o.ObservedAt.After(now) ||
		o.AccountID != e.AccountID || o.Environment != e.Binding.Environment || o.CopyOperationID != r.Work.MutationOperationID ||
		o.Limit <= 0 || o.Used < 0 || o.Required <= 0 {
		return media.ErrValidation
	}
	required := int64(1)
	switch o.Resource {
	case "storage_bytes":
		required = e.Source.Receipt.Size
	case "encoding_slots":
	default:
		return media.ErrValidation
	}
	if o.Required != required {
		return media.ErrValidation
	}
	if mediaAvailableCapacity(o) {
		return nil
	}
	result := media.Result{TaskID: r.Work.TaskID, OperationID: r.Work.OperationID, MutationOperationID: r.Work.MutationOperationID, RequestSHA256: r.Work.RequestSHA256, Stage: r.Work.Stage,
		Outcome: media.OutcomeHeld, ReasonCode: "capacity_blocked", ObservedAt: o.ObservedAt,
		Capacity: &media.CapacityEvidence{AccountID: o.AccountID, Environment: o.Environment, CopyOperationID: o.CopyOperationID, ObservationSHA256: mediaDigest(o), Resource: o.Resource, Limit: o.Limit, Used: o.Used, Required: o.Required, ObservedAt: o.ObservedAt}}
	return media.ValidateResult(r.Work, result, now)
}

func mediaAvailableCapacity(observation mediaCapacityObservation) bool {
	return observation.Limit > 0 && observation.Used >= 0 && observation.Required > 0 &&
		observation.Used < observation.Limit && observation.Required <= observation.Limit-observation.Used
}

func mediaCapacityFresh(observedAt, now time.Time) bool {
	return !observedAt.IsZero() && !observedAt.After(now) && now.Sub(observedAt) <= 30*time.Second
}

type mediaCapacityJoin struct {
	Reference, ReceiptSHA256 string
	Observation              mediaCapacityObservation
}

type mediaCapacityDecision struct {
	Version   int
	Blocked   []mediaCapacityJoin
	Available []mediaCapacityJoin
}

// The complete blocked inventory fences late arrivals, even older provider observations.
func mediaCapacityDecisionAt(ctx context.Context, tx pgx.Tx, r mediaRequest, now time.Time, frozen *mediaCapacityDecision) (*mediaCapacityDecision, error) {
	if r.Work.Encoding == nil {
		if frozen != nil {
			return nil, media.ErrRecovery
		}
		return nil, nil
	}
	rows, err := tx.Query(ctx, "SELECT receipt_operation_id,body FROM app.media_source_progress WHERE task_id=$1 AND kind='capacity' ORDER BY receipt_operation_id LIMIT 33", r.Work.TaskID)
	if err != nil {
		return nil, err
	}
	type item struct {
		id  string
		raw []byte
	}
	items := []item{}
	for rows.Next() {
		var i item
		if err = rows.Scan(&i.id, &i.raw); err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, i)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(items) > 32 {
		return nil, media.ErrRecovery
	}
	d := &mediaCapacityDecision{Version: 1, Blocked: []mediaCapacityJoin{}, Available: []mediaCapacityJoin{}}
	available := map[string][]mediaCapacityJoin{}
	latest := map[string]time.Time{}
	tied := map[string]map[time.Time]mediaCapacityObservation{}
	for _, i := range items {
		var o mediaCapacityObservation
		if json.Unmarshal(i.raw, &o) != nil || !bytes.Equal(i.raw, scheduleJSON(o)) || mediaValidateCapacity(r, o, now) != nil || i.id != mediaKey("capacity", r.Work.TaskID, o) {
			return nil, media.ErrRecovery
		}
		evidence := mediaBoundEvidence(r, nil, "", i.raw)
		op, authority, e := scheduleOperation(ctx, tx, i.id, "media_capacity", "media_task", r.Work.TaskID, evidence)
		if e != nil || authority != r.Work.Authority || op.State != "confirmed" || scheduleApplied(op, evidence) != nil {
			return nil, media.ErrRecovery
		}
		join := mediaCapacityJoin{i.id, hex.EncodeToString(hashBytes(liveReceipt(op))), o}
		if mediaAvailableCapacity(o) {
			available[o.Resource] = append(available[o.Resource], join)
		} else {
			if tied[o.Resource] == nil {
				tied[o.Resource] = map[time.Time]mediaCapacityObservation{}
			}
			stamp := o.ObservedAt.UTC()
			if previous, ok := tied[o.Resource][stamp]; ok && !reflect.DeepEqual(previous, o) {
				return nil, media.ErrRecovery
			}
			tied[o.Resource][stamp] = o
			d.Blocked = append(d.Blocked, join)
			if o.ObservedAt.After(latest[o.Resource]) {
				latest[o.Resource] = o.ObservedAt
			}
		}
	}
	sort.Slice(d.Blocked, func(i, j int) bool {
		a, b := d.Blocked[i], d.Blocked[j]
		if a.Observation.Resource != b.Observation.Resource {
			return a.Observation.Resource < b.Observation.Resource
		}
		return a.Reference < b.Reference
	})
	if frozen != nil && (frozen.Version != 1 || !bytes.Equal(scheduleJSON(frozen.Blocked), scheduleJSON(d.Blocked))) {
		return nil, media.ErrRecovery
	}
	resources := []string{}
	for resource := range latest {
		resources = append(resources, resource)
	}
	sort.Strings(resources)
	now, err = scheduleClock(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, resource := range resources {
		var chosen *mediaCapacityJoin
		for _, candidate := range available[resource] {
			if !candidate.Observation.ObservedAt.After(latest[resource]) || !mediaCapacityFresh(candidate.Observation.ObservedAt, now) {
				continue
			}
			if frozen != nil {
				for _, saved := range frozen.Available {
					if reflect.DeepEqual(candidate, saved) {
						copy := candidate
						chosen = &copy
					}
				}
			} else if chosen == nil || candidate.Observation.ObservedAt.After(chosen.Observation.ObservedAt) {
				copy := candidate
				chosen = &copy
			}
		}
		if chosen == nil {
			return nil, media.ErrUnavailable
		}
		d.Available = append(d.Available, *chosen)
	}
	if frozen != nil && !reflect.DeepEqual(d, frozen) {
		return nil, media.ErrRecovery
	}
	return d, nil
}

func mediaCapacityAt(ctx context.Context, tx pgx.Tx, r mediaRequest, c media.CapacityEvidence) error {
	o := mediaCapacityObservation{AccountID: c.AccountID, Environment: c.Environment, CopyOperationID: c.CopyOperationID, Resource: c.Resource, Limit: c.Limit, Used: c.Used, Required: c.Required, ObservedAt: c.ObservedAt}
	if mediaDigest(o) != c.ObservationSHA256 {
		return media.ErrRecovery
	}
	body := scheduleJSON(o)
	id := mediaKey("capacity", r.Work.TaskID, o)
	var raw, hash []byte
	err := tx.QueryRow(ctx, "SELECT body,body_sha256 FROM app.media_source_progress WHERE task_id=$1 AND kind='capacity' AND receipt_operation_id=$2", r.Work.TaskID, id).Scan(&raw, &hash)
	if err != nil || !bytes.Equal(raw, body) || !bytes.Equal(hash, hashBytes(raw)) {
		return media.ErrRecovery
	}
	evidence := mediaBoundEvidence(r, nil, "", body)
	op, authority, err := scheduleOperation(ctx, tx, id, "media_capacity", "media_task", r.Work.TaskID, evidence)
	if err != nil || authority != r.Work.Authority || op.State != "confirmed" || scheduleApplied(op, evidence) != nil {
		return media.ErrRecovery
	}
	return nil
}

func (s *MediaStore) mediaEncodingRequest(ctx context.Context, tx pgx.Tx, parent mediaState, task string, at time.Time) (mediaRequest, error) {
	v := parent.Request.Work.Verification
	if v == nil || parent.Result == nil || parent.Result.Verification == nil || parent.Readback == nil || !parent.Readback.Confirmed ||
		parent.Readback.Checkpoint.VerifiedOffset != v.Object.Size || at.Before(parent.Result.ObservedAt) || task != mediaKey("encoding", parent.Work.TaskID, nil) {
		return mediaRequest{}, media.ErrRecovery
	}
	source := parent.Result.Verification.Source
	var sourceID, receipt, verification, change string
	var generation, visibility uint64
	var reserved *uint64
	var removed bool
	err := tx.QueryRow(ctx, `SELECT p.source_id,p.source_generation,p.stream_generation,p.change_operation_id,r.visibility_revision,r.removed,s.receipt_operation_id,s.verification_operation_id
 FROM app.media_recording_parts p JOIN app.media_recordings r ON r.id=p.recording_id JOIN app.media_sources s ON s.id=p.source_id
 WHERE p.id=$1 AND r.id=$2 FOR UPDATE OF p,r,s`, v.PartID, v.RecordingID).Scan(&sourceID, &generation, &reserved, &change, &visibility, &removed, &receipt, &verification)
	if err != nil || removed || sourceID != mediaKey("source", source.Receipt.Object.SourceKey, source.Receipt.Object.Generation) || generation != source.Receipt.Object.Generation ||
		change != parent.Work.OperationID || receipt != parent.Request.Plan.PredecessorResultID || verification != parent.Request.Plan.ResultID {
		return mediaRequest{}, media.ErrRecovery
	}
	streamGeneration := uint64(1)
	if reserved != nil {
		stored, e := mediaRequestAt(ctx, tx, task)
		if e != nil || stored.Work.Encoding == nil || stored.Work.Encoding.Binding.Generation != *reserved {
			return mediaRequest{}, media.ErrRecovery
		}
		streamGeneration = *reserved
	}
	w := mediaChildWork(parent.Request, task, media.StageEncoding, at)
	binding := media.Binding{Environment: s.options.Environment, RecordingID: v.RecordingID, PartID: v.PartID, SourceKey: source.Receipt.Object.SourceKey,
		SourceGeneration: generation, SourceSHA256: source.SHA256, Generation: streamGeneration}
	marker, err := media.StreamCopyMarker(s.options.StreamAccountID, binding, w.MutationOperationID)
	if err != nil {
		return mediaRequest{}, err
	}
	w.Encoding = &media.EncodingWork{Binding: binding, Source: source, AccountID: s.options.StreamAccountID, Marker: marker, VisibilityRevision: visibility}
	w.RequestSHA256, err = media.WorkRequestDigest(w)
	if err != nil {
		return mediaRequest{}, err
	}
	c := mediaChildContext(parent, task, "encode")
	c.OriginTaskID = task
	c.VerificationTaskID = parent.Work.TaskID
	return mediaMakePrivateRequest(w, parent.Request.Plan.EventReceiptID, parent.Request.Plan.RootID, parent.Work.TaskID, parent.Request.Plan.ResultID, c)
}

func mediaReconciliationRequest(origin, previous mediaState, task string, intent mediaReconcileIntent, at time.Time) (mediaRequest, error) {
	if origin.Request.Work.Encoding == nil || origin.Request.Context == nil || origin.Claim == nil ||
		len(origin.Request.ResultBody) > 0 && origin.Result == nil ||
		intent.Purpose != "resolve_copy" && intent.Purpose != "poll_asset" {
		return mediaRequest{}, media.ErrRecovery
	}
	c := mediaChildContext(previous, task, intent.Purpose)
	c.OriginTaskID = origin.Work.TaskID
	c.OriginEnvelopeSHA256 = origin.Request.Plan.BodySHA256
	c.OriginClaimID = origin.Claim.MutationID
	c.VerificationTaskID = origin.Request.Context.VerificationTaskID
	previousKey := previous.Work.TaskID
	resultID := previous.Request.Plan.ResultID
	if previous.Work.TaskID == origin.Work.TaskID {
		previousKey = ""
		c.PredecessorKind = "confirmed_claim"
		c.PredecessorReceiptID = origin.Claim.MutationID
		resultID = ""
		if at.Before(origin.Claim.ClaimedAt) {
			return mediaRequest{}, media.ErrRecovery
		}
	} else if previous.Request.Work.Reconcile == nil || previous.Request.Context == nil || previous.Request.Context.OriginTaskID != origin.Work.TaskID ||
		previous.Result == nil || previous.Result.Outcome != media.OutcomeObserved || at.Before(previous.Result.ObservedAt) {
		return mediaRequest{}, media.ErrRecovery
	}
	if task != mediaKey("reconciliation", origin.Work.TaskID, struct {
		Previous string
		Intent   mediaReconcileIntent
	}{previousKey, intent}) {
		return mediaRequest{}, media.ErrRecovery
	}
	if intent.UID != nil {
		var established *media.StreamAsset
		if origin.Result != nil {
			established = origin.Result.Asset
		}
		if previous.Work.TaskID != origin.Work.TaskID && previous.Result.Reconcile != nil {
			r := previous.Result.Reconcile
			if r.Asset != nil {
				established = r.Asset
			} else if r.Search != nil && r.Search.Complete && r.Search.Total != nil && *r.Search.Total == 1 && len(r.Search.Assets) == 1 {
				established = &r.Search.Assets[0]
			}
		}
		if established == nil || established.UID != *intent.UID {
			return mediaRequest{}, media.ErrRecovery
		}
	}
	w := mediaChildWork(origin.Request, task, media.StageReconciliation, at)
	w.Reconciliation = true
	w.MutationOperationID = origin.Work.MutationOperationID
	w.Reconcile = &media.ReconciliationWork{Encoding: *origin.Request.Work.Encoding, UID: intent.UID, Lookup: intent.Lookup}
	var err error
	w.RequestSHA256, err = media.WorkRequestDigest(w)
	if err != nil {
		return mediaRequest{}, err
	}
	return mediaMakePrivateRequest(w, origin.Request.Plan.EventReceiptID, origin.Request.Plan.RootID, previous.Work.TaskID, resultID, c)
}

func mediaPrivatePlanAt(ctx context.Context, tx pgx.Tx, r mediaRequest) error {
	if r.Context == nil || r.Plan.PlanReceiptID != r.Context.PlanReceiptID {
		return media.ErrRecovery
	}
	op, authority, err := scheduleOperation(ctx, tx, r.Plan.PlanReceiptID, "media_task_plan", "media_task", r.Work.TaskID, r.Plan)
	if err != nil || authority != r.Work.Authority || op.State != "confirmed" || scheduleApplied(op, r.Plan) != nil {
		return media.ErrRecovery
	}
	return nil
}

func mediaScanAt(ctx context.Context, tx pgx.Tx, root mediaRequest, now time.Time) ([]mediaState, error) {
	if root.Work.Discovery == nil || root.Context != nil || root.Plan.PredecessorID != "" {
		return nil, media.ErrValidation
	}
	var states []mediaState
	seenCursor := map[string]bool{}
	seenFiles := map[live.RecordingIdentity]bool{}
	entries, size := 0, 0
	var knownTotal *int
	r := root
	for {
		result, err := mediaResultAt(ctx, tx, r, nil, "", now)
		if err != nil || result == nil || result.Discovery == nil || result.Outcome != media.OutcomeObserved {
			return nil, media.ErrRecovery
		}
		page := result.Discovery
		if page.Total != nil {
			if knownTotal != nil && *knownTotal != *page.Total {
				return nil, media.ErrRecovery
			}
			t := *page.Total
			knownTotal = &t
		}
		for _, file := range page.Files {
			if seenFiles[file.Source] {
				return nil, media.ErrRecovery
			}
			seenFiles[file.Source] = true
		}
		entries += len(page.Files)
		size += len(scheduleJSON(page.Files))
		if len(states) >= 16 || entries > 256 || size > mediaBodyLimit {
			return nil, media.ErrRecovery
		}
		state := mediaState{Request: r, Work: r.Work, Result: result}
		states = append(states, state)
		if page.Terminal {
			return states, nil
		}
		if page.NextPageToken == "" || seenCursor[page.NextPageToken] {
			return nil, media.ErrRecovery
		}
		seenCursor[page.NextPageToken] = true
		next, err := mediaRequestAt(ctx, tx, mediaKey("discovery_page", r.Work.TaskID, nil))
		if err != nil {
			return nil, media.ErrRecovery
		}
		expected, err := mediaDiscoveryRequest(state, next.Work.TaskID, "discovery_page", next.Work.CheckedAt)
		if err != nil || expected.Plan != next.Plan || !bytes.Equal(expected.Raw, next.Raw) || mediaPrivatePlanAt(ctx, tx, next) != nil {
			return nil, media.ErrRecovery
		}
		r = next
	}
}

func mediaSelectionAt(ctx context.Context, tx pgx.Tx, root mediaRequest, now time.Time) (mediaDiscoverySelection, error) {
	scan, err := mediaScanAt(ctx, tx, root, now)
	if err != nil {
		return mediaDiscoverySelection{}, err
	}
	var files []live.RecordingFile
	var receipts []string
	for _, state := range scan {
		files = append(files, state.Result.Discovery.Files...)
		receipts = append(receipts, state.Request.Plan.ResultID, hex.EncodeToString(hashBytes(state.Request.ResultBody)))
	}
	last := scan[len(scan)-1]
	if len(scan) > 1 {
		final, err := mediaRequestAt(ctx, tx, mediaKey("discovery_final", last.Work.TaskID, nil))
		if err != nil {
			return mediaDiscoverySelection{}, media.ErrRecovery
		}
		expected, err := mediaDiscoveryRequest(last, final.Work.TaskID, "discovery_final", final.Work.CheckedAt)
		if err != nil || expected.Plan != final.Plan || !bytes.Equal(expected.Raw, final.Raw) || mediaPrivatePlanAt(ctx, tx, final) != nil {
			return mediaDiscoverySelection{}, media.ErrRecovery
		}
		result, err := mediaResultAt(ctx, tx, final, nil, "", now)
		if err != nil || result == nil || result.Discovery == nil || !result.Discovery.Terminal || result.Discovery.NextPageToken != "" {
			return mediaDiscoverySelection{}, media.ErrRecovery
		}
		if result.Discovery.Total != nil {
			for _, page := range scan {
				if page.Result.Discovery.Total != nil && *page.Result.Discovery.Total != *result.Discovery.Total {
					return mediaDiscoverySelection{}, media.ErrRecovery
				}
			}
		}
		if !mediaSameFileSet(files, result.Discovery.Files) {
			return mediaDiscoverySelection{}, media.ErrRecovery
		}
		files = result.Discovery.Files
		last = mediaState{Request: final, Work: final.Work, Result: result}
		receipts = append(receipts, final.Plan.ResultID, hex.EncodeToString(hashBytes(final.ResultBody)))
	}
	selected, err := media.SelectParts(files, root.Work.Discovery.LayoutPolicy)
	if err != nil {
		return mediaDiscoverySelection{}, err
	}
	return mediaDiscoverySelection{Files: selected, FinalTaskID: last.Work.TaskID, SHA256: mediaDigest(struct {
		Receipts []string
		Files    []live.RecordingFile
	}{receipts, selected})}, nil
}

func mediaSameFileSet(a, b []live.RecordingFile) bool {
	if len(a) != len(b) {
		return false
	}
	byID := map[live.RecordingIdentity]live.RecordingFile{}
	for _, file := range a {
		file.ObservedAt = time.Time{}
		if _, ok := byID[file.Source]; ok {
			return false
		}
		byID[file.Source] = file
	}
	for _, file := range b {
		file.ObservedAt = time.Time{}
		if original, ok := byID[file.Source]; !ok || !reflect.DeepEqual(original, file) {
			return false
		}
		delete(byID, file.Source)
	}
	return len(byID) == 0
}

func mediaDiscoveryPrefixAt(ctx context.Context, tx pgx.Tx, last mediaRequest, now time.Time) error {
	chain, err := mediaChainAt(ctx, tx, last.Work.TaskID)
	if err != nil || len(chain) > 16 {
		return media.ErrRecovery
	}
	seenCursor := map[string]bool{}
	seenFiles := map[live.RecordingIdentity]bool{}
	entries, size := 0, 0
	var total *int
	for _, r := range chain {
		if r.Work.Discovery == nil || r.Context != nil && r.Context.Purpose != "discovery_page" {
			return media.ErrRecovery
		}
		if r.Work.Discovery.Cursor != "" {
			if seenCursor[r.Work.Discovery.Cursor] {
				return media.ErrRecovery
			}
			seenCursor[r.Work.Discovery.Cursor] = true
		}
		result, e := mediaResultAt(ctx, tx, r, nil, "", now)
		if e != nil || result == nil || result.Discovery == nil {
			return media.ErrRecovery
		}
		page := result.Discovery
		if page.Total != nil {
			if total != nil && *total != *page.Total {
				return media.ErrRecovery
			}
			value := *page.Total
			total = &value
		}
		for _, file := range page.Files {
			if seenFiles[file.Source] {
				return media.ErrRecovery
			}
			seenFiles[file.Source] = true
		}
		entries += len(page.Files)
		size += len(scheduleJSON(page.Files))
		if entries > 256 || size > mediaBodyLimit {
			return media.ErrRecovery
		}
	}
	result, err := mediaResultAt(ctx, tx, last, nil, "", now)
	if err != nil || result == nil || result.Discovery == nil {
		return media.ErrRecovery
	}
	if next := result.Discovery.NextPageToken; next != "" && seenCursor[next] {
		return media.ErrRecovery
	}
	return nil
}

func mediaDiscoverySelectableAt(ctx context.Context, tx pgx.Tx, state mediaState) error {
	if state.Request.Work.Discovery == nil || state.Result == nil || state.Result.Discovery == nil {
		return media.ErrRecovery
	}
	if state.Request.Context == nil {
		if !state.Result.Discovery.Terminal || state.Result.Discovery.NextPageToken != "" {
			return media.ErrRecovery
		}
		return nil
	}
	c := state.Request.Context
	if c.Purpose != "discovery_final" {
		return media.ErrRecovery
	}
	root, err := mediaRequestAt(ctx, tx, c.ScanID)
	if err != nil {
		return err
	}
	selection, err := mediaSelectionAt(ctx, tx, root, state.Work.CheckedAt)
	if err != nil || selection.FinalTaskID != state.Work.TaskID {
		return media.ErrRecovery
	}
	return nil
}
