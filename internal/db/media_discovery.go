package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/jackc/pgx/v5"
)

type discoverySemantic struct {
	Version                                                        int
	Environment, Account, Owner, Meeting, Occurrence, Class, Batch string
	ClassRevision                                                  uint64
	Files                                                          []string
	Layout                                                         string
}

type discoveryRequest struct {
	ID, ApplyID, StreamAccount string
	Generation                 int64
	Semantic                   discoverySemantic
	Event                      liveAppliedEvent
	Snapshot                   []byte
	Request                    mediaRequest
}

func discoveryMeaning(environment string, a liveAppliedEvent, r scheduleRequest, layout string) (discoverySemantic, error) {
	e := a.Event
	if e.Event != "recording.completed" || e.StartedAt == nil || len(e.RecordingFileIDs) == 0 || len(e.RecordingFileIDs) > 256 {
		return discoverySemantic{}, media.ErrRecovery
	}
	files := slices.Clone(e.RecordingFileIDs)
	slices.Sort(files)
	for i, id := range files {
		if !accessText(id, 1, 256) || i > 0 && id == files[i-1] {
			return discoverySemantic{}, media.ErrRecovery
		}
	}
	return discoverySemantic{1, environment, e.AccountID, e.OwnerID, e.MeetingID, e.OccurrenceID, a.ClassID, r.Mutation.BatchID, a.ClassRevision, files, layout}, nil
}

func discoveryBuild(a liveAppliedEvent, r scheduleRequest, meaning discoverySemantic, apply, stream string, generation int64) (discoveryRequest, error) {
	key := mediaDigest(meaning)
	id := mediaKey("discovery-request", key, nil)
	start := a.Event.StartedAt.UTC()
	from := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	w := media.Work{TaskID: mediaKey("discovery-task", id, nil), OperationID: mediaKey("discovery-plan", id, nil), MutationOperationID: mediaKey("discovery-mutation", id, nil),
		ClassID: meaning.Class, ClassRevision: meaning.ClassRevision, BatchID: meaning.Batch, Revision: uint64(generation), Authority: r.Mutation.Work.Authority,
		CheckedAt: a.Event.EventAt, Stage: media.StageDiscovery,
		Discovery: &media.DiscoveryWork{Environment: meaning.Environment, AccountID: meaning.Account, OwnerID: meaning.Owner, MeetingID: meaning.Meeting, OccurrenceID: meaning.Occurrence,
			Window: live.RecordingWindow{From: from, Until: from.AddDate(0, 0, 1)}, LayoutPolicy: meaning.Layout}}
	var err error
	w.RequestSHA256, err = media.WorkRequestDigest(w)
	if err != nil {
		return discoveryRequest{}, err
	}
	request, err := mediaMakeRequest(w, a.Event.ReceiptID, w.TaskID, "", "")
	return discoveryRequest{id, apply, stream, generation, meaning, a, scheduleJSON(r.Mutation), request}, err
}

func discoveryRequestAt(ctx context.Context, tx pgx.Tx, task string) (discoveryRequest, error) {
	var d discoveryRequest
	var semantic, event, body, bodyHash, snapshotHash []byte
	var semanticHash, filesHash, receipt, class, batch, environment, account, owner, meeting, occurrence, layout, operation, mutation string
	var files []string
	var revision uint64
	var checked, from, until time.Time
	err := tx.QueryRow(ctx, `SELECT id,apply_operation_id,stream_account_id,generation,semantic_body,semantic_sha256,primary_receipt_id,
 class_id,class_revision,batch_id,environment,provider_account_id,owner_id,meeting_id,occurrence_id,file_ids,file_ids_sha256,layout_policy,
 event_body,snapshot_body,snapshot_sha256,body,body_sha256,operation_id,mutation_id,checked_at,window_from,window_until
 FROM app.media_discovery_requests WHERE task_id=$1`, task).Scan(&d.ID, &d.ApplyID, &d.StreamAccount, &d.Generation, &semantic, &semanticHash, &receipt,
		&class, &revision, &batch, &environment, &account, &owner, &meeting, &occurrence, &files, &filesHash, &layout,
		&event, &d.Snapshot, &snapshotHash, &body, &bodyHash, &operation, &mutation, &checked, &from, &until)
	if err != nil {
		return d, err
	}
	var snapshot scheduleMutation
	if json.Unmarshal(semantic, &d.Semantic) != nil || json.Unmarshal(event, &d.Event) != nil || json.Unmarshal(d.Snapshot, &snapshot) != nil ||
		!bytes.Equal(semantic, scheduleJSON(d.Semantic)) || !bytes.Equal(event, scheduleJSON(d.Event)) || !bytes.Equal(d.Snapshot, scheduleJSON(snapshot)) ||
		!bytes.Equal(hashBytes(body), bodyHash) || !bytes.Equal(hashBytes(d.Snapshot), snapshotHash) || mediaDigest(d.Semantic) != semanticHash {
		return d, media.ErrRecovery
	}
	meaning, err := discoveryMeaning(environment, d.Event, scheduleRequest{Mutation: snapshot}, layout)
	if err != nil || !bytes.Equal(scheduleJSON(meaning), semantic) || mediaDigest(files) != filesHash || !slices.Equal(files, meaning.Files) {
		return d, media.ErrRecovery
	}
	expected, err := discoveryBuild(d.Event, scheduleRequest{Mutation: snapshot}, meaning, d.ApplyID, d.StreamAccount, d.Generation)
	if err != nil || d.ID != expected.ID || !bytes.Equal(body, expected.Request.Raw) || receipt != d.Event.Event.ReceiptID ||
		class != meaning.Class || revision != meaning.ClassRevision || batch != meaning.Batch || account != meaning.Account || owner != meaning.Owner || meeting != meaning.Meeting || occurrence != meaning.Occurrence ||
		operation != expected.Request.Work.OperationID || mutation != expected.Request.Work.MutationOperationID || task != expected.Request.Work.TaskID ||
		!checked.Equal(expected.Request.Work.CheckedAt) || !from.Equal(expected.Request.Work.Discovery.Window.From) || !until.Equal(expected.Request.Work.Discovery.Window.Until) {
		return d, media.ErrRecovery
	}
	d.Request = expected.Request
	return d, nil
}

func (s *MediaStore) discoveryOriginalAt(ctx context.Context, tx pgx.Tx, d discoveryRequest) error {
	if d.Semantic.Environment != s.options.Environment || d.StreamAccount != s.options.StreamAccountID {
		return media.ErrRecovery
	}
	return s.live.discoveryOriginalAt(ctx, tx, d)
}

func (s *LiveStore) discoveryOriginalAt(ctx context.Context, tx pgx.Tx, d discoveryRequest) error {
	r, err := s.liveEventSchedule(ctx, tx, d.Event)
	if err != nil || !bytes.Equal(scheduleJSON(r.Mutation), d.Snapshot) {
		return media.ErrRecovery
	}
	return s.discoveryAliasAt(ctx, tx, d, d.Event)
}

func (s *LiveStore) discoveryAliasAt(ctx context.Context, tx pgx.Tx, d discoveryRequest, event liveAppliedEvent) error {
	var request, apply string
	var body, hash []byte
	if err := tx.QueryRow(ctx, "SELECT request_id,apply_operation_id,event_body,event_sha256 FROM app.media_discovery_receipts WHERE receipt_id=$1", event.Event.ReceiptID).Scan(&request, &apply, &body, &hash); err != nil {
		return media.ErrRecovery
	}
	if request != d.ID || !bytes.Equal(body, scheduleJSON(event)) || !bytes.Equal(hash, hashBytes(body)) ||
		event.Event.ReceiptID == d.Event.Event.ReceiptID && (apply != d.ApplyID || !bytes.Equal(body, scheduleJSON(d.Event))) {
		return media.ErrRecovery
	}
	var snapshot scheduleMutation
	if json.Unmarshal(d.Snapshot, &snapshot) != nil {
		return media.ErrRecovery
	}
	meaning, err := discoveryMeaning(d.Semantic.Environment, event, scheduleRequest{Mutation: snapshot}, d.Semantic.Layout)
	if err != nil || !bytes.Equal(scheduleJSON(meaning), scheduleJSON(d.Semantic)) {
		return media.ErrRecovery
	}
	chain, frozen, err := s.liveEventChainAt(ctx, tx, event.Event)
	if err != nil || chain.ID != apply || frozen == nil || !bytes.Equal(scheduleJSON(*frozen), body) {
		return media.ErrRecovery
	}
	op, authority, err := scheduleOperation(ctx, tx, apply, "webhook_apply", "webhook", event.Event.ReceiptID, event)
	if err != nil || op.State != "confirmed" || authority != snapshot.Work.Authority || scheduleApplied(op, event) != nil {
		return media.ErrRecovery
	}
	return liveEventReceiptAt(ctx, tx, event.Event, nil)
}

func (s *MediaStore) EnqueueRecordingDiscovery(ctx context.Context, limit int) error {
	if limit < 1 || limit > 100 {
		return media.ErrValidation
	}
	if err := s.mediaInput(ctx); err != nil {
		return err
	}
	if !s.options.DiscoveryPlanning {
		return media.ErrUnavailable
	}
	proof, err := s.live.proof(ctx, "", "")
	if err != nil {
		return mediaError(err)
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return mediaError(err)
	}
	err = withTxErr(ctx, s.live.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.live.checkProof(ctx, tx, proof); err != nil {
			return err
		}
		if err := s.live.checkLearningProof(ctx, tx, learning); err != nil {
			return err
		}
		events, err := s.live.liveEventRecords(ctx, tx, "")
		if err != nil {
			return err
		}
		processed := 0
		for _, event := range events {
			if event.Event.Event != "recording.completed" {
				continue
			}
			var retained bool
			if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.media_discovery_receipts WHERE receipt_id=$1)", event.Event.ReceiptID).Scan(&retained); err != nil {
				return err
			}
			if retained {
				var task string
				if err = tx.QueryRow(ctx, `SELECT r.task_id FROM app.media_discovery_receipts a JOIN app.media_discovery_requests r ON r.id=a.request_id WHERE a.receipt_id=$1`, event.Event.ReceiptID).Scan(&task); err != nil {
					return media.ErrRecovery
				}
				d, err := discoveryRequestAt(ctx, tx, task)
				if err != nil {
					return media.ErrRecovery
				}
				if err = s.discoveryOriginalAt(ctx, tx, d); err != nil {
					return err
				}
				if err = s.live.discoveryAliasAt(ctx, tx, d, event); err != nil {
					return err
				}
				var scheduled bool
				if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.live_job_schedules WHERE kind='live_media_prepare' AND operation_key=$1 AND generation=$2)", d.Semantic.Class, d.Generation).Scan(&scheduled); err != nil || !scheduled {
					return media.ErrRecovery
				}
				continue
			}
			r, err := s.live.liveEventSchedule(ctx, tx, event)
			if err != nil {
				return err
			}
			meaning, err := discoveryMeaning(s.options.Environment, event, r, media.DefaultLayout)
			if err != nil {
				return err
			}
			anchors, keys, err := scheduleLockPlan(ctx, tx, r.Mutation)
			if err != nil {
				return err
			}
			if err = lockAnchors(ctx, tx, false, anchors...); err != nil {
				return err
			}
			keys = append(keys, "occurrence:"+meaning.Account+":"+meaning.Occurrence, "webhook:"+event.Event.ReceiptID, "media_batch:"+meaning.Batch)
			if err = scheduleLocks(ctx, tx, keys...); err != nil {
				return err
			}
			chain, _, err := s.live.liveEventChainAt(ctx, tx, event.Event)
			if err != nil {
				return err
			}
			var task string
			err = tx.QueryRow(ctx, "SELECT task_id FROM app.media_discovery_requests WHERE semantic_sha256=$1", mediaDigest(meaning)).Scan(&task)
			var d discoveryRequest
			if err == nil {
				d, err = discoveryRequestAt(ctx, tx, task)
				if err != nil || !bytes.Equal(scheduleJSON(d.Semantic), scheduleJSON(meaning)) || !bytes.Equal(d.Snapshot, scheduleJSON(r.Mutation)) {
					return media.ErrRecovery
				}
				if err = s.discoveryOriginalAt(ctx, tx, d); err != nil {
					return err
				}
			} else if errors.Is(err, pgx.ErrNoRows) {
				var generation int64
				if err = tx.QueryRow(ctx, "SELECT coalesce(max(generation),0)+1 FROM app.media_discovery_requests WHERE class_id=$1", meaning.Class).Scan(&generation); err != nil {
					return err
				}
				d, err = discoveryBuild(event, r, meaning, chain.ID, s.options.StreamAccountID, generation)
				if err != nil {
					return err
				}
				if err = discoveryInsert(ctx, tx, d); err != nil {
					return err
				}
			} else {
				return err
			}
			if _, err = tx.Exec(ctx, `INSERT INTO app.media_discovery_receipts(receipt_id,apply_operation_id,request_id,event_body,event_sha256) VALUES($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, event.Event.ReceiptID, chain.ID, d.ID, scheduleJSON(event), hashBytes(scheduleJSON(event))); err != nil {
				return err
			}
			if err = s.discoveryOriginalAt(ctx, tx, d); err != nil {
				return err
			}
			if err = s.live.discoveryAliasAt(ctx, tx, d, event); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "SELECT app.enqueue_live_job('live_media_prepare',$1,$2)", meaning.Class, d.Generation); err != nil {
				return err
			}
			processed++
			if processed == limit {
				break
			}
		}
		return s.live.checkLearningProof(ctx, tx, learning)
	})
	return mediaError(err)
}

func discoveryInsert(ctx context.Context, tx pgx.Tx, d discoveryRequest) error {
	w, m := d.Request.Work, d.Semantic
	_, err := tx.Exec(ctx, `INSERT INTO app.media_discovery_requests(id,task_id,operation_id,mutation_id,primary_receipt_id,apply_operation_id,
 class_id,class_revision,batch_id,generation,environment,stream_account_id,provider_account_id,owner_id,meeting_id,occurrence_id,
 file_ids,file_ids_sha256,layout_policy,semantic_body,semantic_sha256,event_body,snapshot_body,snapshot_sha256,body,body_sha256,checked_at,window_from,window_until)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29)`,
		d.ID, w.TaskID, w.OperationID, w.MutationOperationID, d.Event.Event.ReceiptID, d.ApplyID, m.Class, m.ClassRevision, m.Batch, d.Generation,
		m.Environment, d.StreamAccount, m.Account, m.Owner, m.Meeting, m.Occurrence, m.Files, mediaDigest(m.Files), m.Layout, scheduleJSON(m), mediaDigest(m),
		scheduleJSON(d.Event), d.Snapshot, hashBytes(d.Snapshot), d.Request.Raw, hashBytes(d.Request.Raw), w.CheckedAt, w.Discovery.Window.From, w.Discovery.Window.Until)
	return err
}

func (s *LiveStore) checkLearningProof(ctx context.Context, tx pgx.Tx, p learningProof) error {
	epoch, revision, err := s.payments.lock(ctx, tx)
	if err != nil {
		return err
	}
	if epoch != p.Finance.Epoch || revision != p.Finance.Revision || p.Security.Epoch != epoch {
		return live.ErrRecovery
	}
	if err = exportSecurityCurrent(ctx, tx, p.Security); err != nil {
		return err
	}
	return learningFinanceCurrent(ctx, tx, p.Finance)
}

func discoveryDeliveryAt(ctx context.Context, tx pgx.Tx, class string) (discoveryRequest, error) {
	msg, ok := ctx.Value(liveDeliveryKey{}).(jobs.Message)
	if !ok || msg.Kind != "live_media_prepare" || msg.OperationKey != class {
		return discoveryRequest{}, ErrStaleAttempt
	}
	if err := checkLiveDelivery(ctx, tx); err != nil {
		return discoveryRequest{}, err
	}
	var task string
	err := tx.QueryRow(ctx, `SELECT r.task_id FROM app.media_discovery_requests r JOIN app.live_job_schedules s
 ON s.kind='live_media_prepare' AND s.operation_key=r.class_id AND s.generation=r.generation WHERE s.message_id=$1 AND r.class_id=$2`, msg.ID, class).Scan(&task)
	if err != nil {
		return discoveryRequest{}, media.ErrRecovery
	}
	return discoveryRequestAt(ctx, tx, task)
}

func (s *LiveStore) discoveryConfirmedDeliveryAt(ctx context.Context, tx pgx.Tx, msg jobs.Message) error {
	ctx = context.WithValue(ctx, liveDeliveryKey{}, msg)
	d, err := discoveryDeliveryAt(ctx, tx, msg.OperationKey)
	if err != nil {
		return err
	}
	if err = s.discoveryOriginalAt(ctx, tx, d); err != nil {
		return err
	}
	r, err := mediaRequestAt(ctx, tx, d.Request.Work.TaskID)
	if err != nil || r.Plan != d.Request.Plan || !bytes.Equal(r.Raw, d.Request.Raw) {
		return media.ErrRecovery
	}
	op, authority, err := scheduleOperation(ctx, tx, r.Work.OperationID, "media_plan", "media_task", r.Work.TaskID, r.Plan)
	if err != nil || op.State != "confirmed" || authority != r.Work.Authority || scheduleApplied(op, r.Plan) != nil {
		return media.ErrRecovery
	}
	return nil
}

func (s *MediaStore) PrepareRecordingDiscovery(ctx context.Context, class string) error {
	if !canonicalID(class) {
		return media.ErrValidation
	}
	if err := s.mediaInput(ctx); err != nil {
		return err
	}
	if !s.options.DiscoveryPlanning {
		return media.ErrUnavailable
	}
	d, err := withTx(ctx, s.live.pool, func(ctx context.Context, tx pgx.Tx) (discoveryRequest, error) {
		return discoveryDeliveryAt(ctx, tx, class)
	})
	if err != nil {
		return mediaError(err)
	}
	if err = s.mediaPlanWork(ctx, d.Request.Work, d.Event.Event.ReceiptID); err != nil {
		return err
	}
	work, err := s.LoadWork(ctx, d.Request.Work.TaskID)
	if err != nil {
		return err
	}
	if !bytes.Equal(scheduleJSON(work), d.Request.Raw) {
		return media.ErrRecovery
	}
	return nil
}

func (s *MediaStore) discoveryPlanAt(ctx context.Context, tx pgx.Tx, plan mediaPlan, work media.Work) error {
	d, err := discoveryRequestAt(ctx, tx, work.TaskID)
	if errors.Is(err, pgx.ErrNoRows) {
		if msg, ok := ctx.Value(liveDeliveryKey{}).(jobs.Message); ok && msg.Kind == "live_media_prepare" {
			return media.ErrRecovery
		}
		return nil
	}
	if err != nil {
		return err
	}
	if d.Request.Plan != plan || !bytes.Equal(d.Request.Raw, scheduleJSON(work)) || hex.EncodeToString(hashBytes(d.Request.Raw)) != plan.BodySHA256 {
		return media.ErrRecovery
	}
	if err = s.discoveryOriginalAt(ctx, tx, d); err != nil {
		return err
	}
	if msg, ok := ctx.Value(liveDeliveryKey{}).(jobs.Message); ok && msg.Kind == "live_media_prepare" {
		bound, err := discoveryDeliveryAt(ctx, tx, work.ClassID)
		if err != nil || bound.ID != d.ID {
			return ErrStaleAttempt
		}
	}
	return nil
}
