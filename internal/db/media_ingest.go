package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/jackc/pgx/v5"
)

type sourceContextKey struct{}
type sourceCapability struct {
	issuer           *MediaStore
	root, step, task string
	message          jobs.Message
	epoch            int64
	deadline         time.Time
	internal         bool
}

func SourceDeliveryDeadline(ctx context.Context) (time.Time, bool) {
	if ctx == nil || ctx.Err() != nil {
		return time.Time{}, false
	}
	c, ok := ctx.Value(sourceContextKey{}).(sourceCapability)
	if !ok || c.issuer == nil || c.internal || !canonicalID(c.step) || c.message.Kind != "live_media_ingest" || !time.Now().Before(c.deadline) {
		return time.Time{}, false
	}
	return c.deadline, true
}

func (s *MediaStore) sourceStageContext(ctx context.Context) bool {
	if ctx == nil || ctx.Err() != nil {
		return false
	}
	c, ok := ctx.Value(sourceContextKey{}).(sourceCapability)
	return ok && c.issuer == s && canonicalID(c.root) && (c.internal || time.Now().Before(c.deadline))
}

func (s *MediaStore) sourceAvailable() bool {
	return s != nil && s.options.SourceInventory && s.live != nil && s.live.pool != nil && s.live.accounts != nil && s.live.payments != nil &&
		!mediaNil(s.live.journal) && !mediaNil(s.live.accounts.journal) && !mediaNil(s.live.payments.journal) &&
		s.live.accounts.pool == s.live.pool && s.live.payments.pool == s.live.pool && s.live.payments.accounts == s.live.accounts &&
		mediaEnvironment.MatchString(s.options.Environment) && s.live.options.ProviderAccountID != ""
}

func (s *MediaStore) sourceInternal(ctx context.Context, root string) context.Context {
	return context.WithValue(ctx, sourceContextKey{}, sourceCapability{issuer: s, root: root, internal: true})
}

func (s *MediaStore) sourceAuthorityAt(ctx context.Context, tx pgx.Tx, root string, work media.Work) error {
	var enrolled bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.media_ingest_episodes WHERE discovery_task_id=$1)", root).Scan(&enrolled); err != nil {
		return err
	}
	c, marked := ctx.Value(sourceContextKey{}).(sourceCapability)
	if !enrolled && !marked {
		return nil
	}
	if !marked || c.issuer != s || c.root != root || !s.sourceAvailable() {
		return ErrStaleAttempt
	}
	if work.Stage != media.StageDiscovery && work.Stage != media.StageTransfer && work.Stage != media.StageVerification {
		return media.ErrUnavailable
	}
	if c.internal {
		if work.TaskID != root {
			return ErrStaleAttempt
		}
		return nil
	}
	if work.TaskID != c.task {
		return ErrStaleAttempt
	}
	return s.sourceFenceAt(ctx, tx, c)
}

func (s *MediaStore) sourceFenceAt(ctx context.Context, tx pgx.Tx, c sourceCapability) error {
	if c.issuer != s || c.internal || c.message.Kind != "live_media_ingest" || c.message.OperationKey != c.step || ctx.Err() != nil {
		return ErrStaleAttempt
	}
	deadline, ok := ctx.Deadline()
	if !ok || !time.Now().Before(c.deadline) || deadline.After(c.deadline) {
		return ErrStaleAttempt
	}
	var current bool
	if err := tx.QueryRow(ctx, "SELECT app.check_source_delivery($1,$2,$3)", c.message.ID, c.message.ReadCount, c.step).Scan(&current); err != nil {
		return err
	}
	if !current {
		return ErrStaleAttempt
	}
	var epoch int64
	if err := tx.QueryRow(ctx, "SELECT recovery_epoch FROM app.media_ingest_deliveries WHERE message_id=$1 AND read_count=$2", c.message.ID, c.message.ReadCount).Scan(&epoch); err != nil {
		return err
	}
	if epoch != c.epoch {
		return media.ErrRecovery
	}
	return nil
}

func sourceStepAt(ctx context.Context, tx pgx.Tx, id string) (media.IngestStep, error) {
	var step media.IngestStep
	var raw, hash, episode, episodeHash, admittedBody []byte
	var task, action, root, episodeID, admissionID string
	var ordinal int
	var generation, epoch int64
	var started, deadline, admitted, end time.Time
	err := tx.QueryRow(ctx, `SELECT s.body,s.body_sha256,s.task_id,s.action,s.ordinal,s.generation,w.started_at,w.deadline,e.body,e.body_sha256,e.id,e.discovery_task_id,e.recovery_epoch,e.admitted_at,e.deadline,e.admission_operation_id,e.admission_body
 FROM app.media_ingest_steps s JOIN app.media_ingest_work w ON w.task_id=s.task_id JOIN app.media_ingest_episodes e ON e.id=w.episode_id WHERE s.id=$1`, id).Scan(&raw, &hash, &task, &action, &ordinal, &generation, &started, &deadline, &episode, &episodeHash, &episodeID, &root, &epoch, &admitted, &end, &admissionID, &admittedBody)
	if err != nil {
		return step, err
	}
	if json.Unmarshal(raw, &step) != nil || !bytes.Equal(raw, scheduleJSON(step)) || !bytes.Equal(hash, hashBytes(raw)) || !bytes.Equal(episode, scheduleJSON(step.Episode)) || !bytes.Equal(episodeHash, hashBytes(episode)) ||
		step.Version != 1 || step.ID != id || step.Work.TaskID != task || string(step.Action) != action || step.Ordinal != ordinal || step.Generation != generation || !step.WorkStartedAt.Equal(started) || !step.WorkDeadline.Equal(deadline) ||
		step.Episode.ID != episodeID || step.Episode.DiscoveryTaskID != root || step.Episode.RecoveryEpoch != epoch || !step.Episode.AdmittedAt.Equal(admitted) || !step.Episode.Deadline.Equal(end) {
		return media.IngestStep{}, media.ErrRecovery
	}
	op, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", admissionID))
	if err != nil {
		return media.IngestStep{}, err
	}
	authority, err := operationAuthority(op)
	var intent liveIntent
	var parent media.IngestStep
	if err != nil || authority != step.Work.Authority || op.Kind != "media_source_admission" || op.ResourceKind != "media_task" || op.ResourceID != root || op.Epoch != epoch ||
		json.Unmarshal(op.Intent, &intent) != nil || !bytes.Equal(intent.Request, admittedBody) || json.Unmarshal(admittedBody, &parent) != nil || !bytes.Equal(admittedBody, scheduleJSON(parent)) || parent.Action != media.SourceInventory || !bytes.Equal(scheduleJSON(parent.Episode), episode) {
		return media.IngestStep{}, media.ErrRecovery
	}
	if op.State != "prepared" {
		var result liveResult
		if json.Unmarshal(op.Result, &result) != nil || result.Error != "" || !bytes.Equal(result.Data, admittedBody) {
			return media.IngestStep{}, media.ErrRecovery
		}
	}
	switch step.Action {
	case media.SourceInventory:
		if !bytes.Equal(admittedBody, raw) {
			return media.IngestStep{}, media.ErrRecovery
		}
	case media.SourceValidator:
		if err := sourceValidatorEvidenceAt(ctx, tx, parent, step); err != nil {
			return media.IngestStep{}, err
		}
	default:
		return media.IngestStep{}, media.ErrRecovery
	}
	return step, nil
}

func sourceInsertStep(ctx context.Context, tx pgx.Tx, step media.IngestStep, operation string) error {
	body := scheduleJSON(step)
	_, err := tx.Exec(ctx, `INSERT INTO app.media_ingest_work(task_id,episode_id,started_at,deadline) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, step.Work.TaskID, step.Episode.ID, step.WorkStartedAt, step.WorkDeadline)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.media_ingest_steps(id,task_id,action,ordinal,generation,body,body_sha256) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, step.ID, step.Work.TaskID, string(step.Action), step.Ordinal, step.Generation, body, hashBytes(body))
	if err != nil {
		return err
	}
	stored, err := sourceStepAt(ctx, tx, step.ID)
	if err != nil || !bytes.Equal(scheduleJSON(stored), body) {
		return media.ErrRecovery
	}
	_, err = tx.Exec(ctx, `INSERT INTO app.media_ingest_outbox(step_id,operation_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, step.ID, operation)
	return err
}

func (s *MediaStore) admitSource(ctx context.Context, task string) error {
	ctx = s.sourceInternal(ctx, task)
	operation := mediaKey("source-admission", task, nil)
	var step media.IngestStep
	_, err := s.mediaReadState(ctx, task, operation, func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if state.Work.Stage != media.StageDiscovery || state.Result != nil {
			return media.ErrUnavailable
		}
		retained, err := discoveryRequestAt(ctx, tx, task)
		if err != nil || retained.Request.Plan != state.Request.Plan {
			return media.ErrRecovery
		}
		id := mediaKey("source-step", task, struct {
			Action  string
			Ordinal int
		}{"inventory", 0})
		old, err := sourceStepAt(ctx, tx, id)
		if err == nil {
			step = old
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var candidate, hash []byte
		err = tx.QueryRow(ctx, "SELECT admission_body,admission_sha256 FROM app.media_ingest_episodes WHERE discovery_task_id=$1", task).Scan(&candidate, &hash)
		if err == nil {
			if json.Unmarshal(candidate, &step) != nil || !bytes.Equal(candidate, scheduleJSON(step)) || !bytes.Equal(hash, hashBytes(candidate)) || step.ID != id || step.Episode.BodySHA256 != state.Request.Plan.BodySHA256 || !bytes.Equal(scheduleJSON(step.Work), state.Request.Raw) {
				return media.ErrRecovery
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return err
		}
		var epoch int64
		if err = tx.QueryRow(ctx, "SELECT epoch FROM app.recovery_barrier WHERE singleton").Scan(&epoch); err != nil {
			return err
		}
		d := state.Work.Discovery
		e := media.SourceEpisode{Version: 1, ID: mediaKey("source-episode", task, nil), DiscoveryTaskID: task, EventReceiptID: state.Request.Plan.EventReceiptID, RequestSHA256: state.Request.Plan.RequestSHA256, BodySHA256: state.Request.Plan.BodySHA256,
			ClassID: state.Work.ClassID, BatchID: state.Work.BatchID, ClassRevision: state.Work.ClassRevision, Environment: d.Environment, AccountID: d.AccountID, OwnerID: d.OwnerID, MeetingID: d.MeetingID, OccurrenceID: d.OccurrenceID, AdmittedAt: now, Deadline: now.Add(media.SourceEpisodeDuration), RecoveryEpoch: epoch}
		step = media.IngestStep{Version: 1, ID: id, Episode: e, Work: state.Request.Work, Action: media.SourceInventory, Generation: 1, WorkStartedAt: now, WorkDeadline: now.Add(media.SourceWorkDuration)}
		return nil
	})
	if err != nil {
		return err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return err
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		state, err := s.mediaStateAt(ctx, tx, task, operation, learning)
		if err != nil {
			return live.Authority{}, err
		}
		if state.Request.Plan.BodySHA256 != step.Episode.BodySHA256 || state.Request.Plan.EventReceiptID != step.Episode.EventReceiptID {
			return live.Authority{}, media.ErrRecovery
		}
		return state.Work.Authority, nil
	}
	_, err = s.live.critical(ctx, liveCommand{ID: operation, Kind: "media_source_admission", ActorID: step.Work.Authority.AccountID, ResourceKind: "media_task", ResourceID: task, Payload: step}, auth,
		func(ctx context.Context, tx pgx.Tx) error {
			body := scheduleJSON(step.Episode)
			candidate := scheduleJSON(step)
			_, err := tx.Exec(ctx, `INSERT INTO app.media_ingest_episodes(id,discovery_task_id,admission_operation_id,recovery_epoch,admitted_at,deadline,body,body_sha256,admission_body,admission_sha256) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, step.Episode.ID, task, operation, step.Episode.RecoveryEpoch, step.Episode.AdmittedAt, step.Episode.Deadline, body, hashBytes(body), candidate, hashBytes(candidate))
			return err
		}, func(ctx context.Context, tx pgx.Tx) (any, error) {
			return step, sourceInsertStep(ctx, tx, step, operation)
		})
	return mediaError(err)
}

func (s *MediaStore) EnqueueSourceSteps(ctx context.Context, limit int) error {
	if ctx == nil || limit < 1 || limit > 100 {
		return media.ErrValidation
	}
	if !s.sourceAvailable() {
		return media.ErrUnavailable
	}
	rows, err := s.live.pool.Query(ctx, `SELECT r.task_id FROM app.media_work_requests r JOIN app.media_discovery_requests d ON d.task_id=r.task_id
 JOIN app.live_operations o ON o.id=r.operation_id LEFT JOIN app.media_ingest_episodes e ON e.discovery_task_id=r.task_id
 LEFT JOIN app.live_operations a ON a.id=e.admission_operation_id
 WHERE r.stage='discovery' AND r.task_id=r.root_task_id AND o.state='confirmed' AND (e.id IS NULL OR a.state<>'confirmed') ORDER BY r.task_id LIMIT $1`, limit)
	if err != nil {
		return err
	}
	var tasks []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		tasks = append(tasks, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, task := range tasks {
		if err = s.admitSource(ctx, task); err != nil {
			return err
		}
	}
	rows, err = s.live.pool.Query(ctx, `SELECT o.step_id FROM app.media_ingest_outbox o WHERE o.message_id IS NULL ORDER BY o.step_id LIMIT $1`, limit)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		proof, e := s.live.proof(ctx, "", "")
		if e != nil {
			return e
		}
		learning, e := s.live.learningProof(ctx)
		if e != nil {
			return e
		}
		err = withTxErr(ctx, s.live.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := s.live.checkProof(ctx, tx, proof); err != nil {
				return err
			}
			step, err := sourceStepAt(ctx, tx, id)
			if err != nil {
				return err
			}
			internal := s.sourceInternal(ctx, step.Episode.DiscoveryTaskID)
			if _, err = s.mediaStateAt(internal, tx, step.Episode.DiscoveryTaskID, "", learning); err != nil {
				return err
			}
			var message *int64
			return tx.QueryRow(ctx, "SELECT app.enqueue_source_step($1)", id).Scan(&message)
		})
		if err != nil {
			return mediaError(err)
		}
	}
	return nil
}

func (s *MediaStore) ReadSource(ctx context.Context) (*jobs.Message, error) {
	if ctx == nil {
		return nil, media.ErrValidation
	}
	if !s.sourceAvailable() {
		return nil, media.ErrUnavailable
	}
	proof, err := s.live.proof(ctx, "", "")
	if err != nil {
		return nil, err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return nil, err
	}
	return withTx(ctx, s.live.pool, func(ctx context.Context, tx pgx.Tx) (*jobs.Message, error) {
		if err := s.live.checkProof(ctx, tx, proof); err != nil {
			return nil, err
		}
		if err := s.live.checkLearningProof(ctx, tx, learning); err != nil {
			return nil, err
		}
		var msg jobs.Message
		var body []byte
		err := tx.QueryRow(ctx, "SELECT msg_id,read_count,message FROM app.read_source_step()").Scan(&msg.ID, &msg.ReadCount, &body)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&msg) != nil || decoder.Decode(new(any)) != io.EOF || msg.Kind != "live_media_ingest" || !canonicalID(msg.OperationKey) {
			return nil, jobs.ErrInvalidContract
		}
		return &msg, nil
	})
}

func (s *MediaStore) BeginSourceDelivery(ctx context.Context, msg jobs.Message) (context.Context, error) {
	if ctx == nil || !s.sourceAvailable() || msg.ID < 1 || msg.ReadCount < 1 || msg.ReadCount > jobs.MaxDeliveries || msg.Kind != "live_media_ingest" || !canonicalID(msg.OperationKey) {
		return nil, jobs.ErrInvalidContract
	}
	parent, ok := ctx.Deadline()
	if !ok || parent.After(time.Now().Add(media.SourceDeliveryDuration)) {
		return nil, ErrStaleAttempt
	}
	proof, err := s.live.proof(ctx, "", "")
	if err != nil {
		return nil, err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return nil, err
	}
	var capability sourceCapability
	err = withTxErr(ctx, s.live.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.live.checkProof(ctx, tx, proof); err != nil {
			return err
		}
		var deadline *time.Time
		if err := tx.QueryRow(ctx, "SELECT app.claim_source_delivery($1,$2,$3)", msg.ID, msg.ReadCount, msg.OperationKey).Scan(&deadline); err != nil {
			return err
		}
		if deadline == nil {
			return ErrStaleAttempt
		}
		step, err := sourceStepAt(ctx, tx, msg.OperationKey)
		if err != nil {
			return err
		}
		capability = sourceCapability{issuer: s, root: step.Episode.DiscoveryTaskID, step: step.ID, task: step.Work.TaskID, message: msg, epoch: step.Episode.RecoveryEpoch, deadline: *deadline}
		if parent.Before(capability.deadline) {
			capability.deadline = parent
		}
		internal := s.sourceInternal(ctx, step.Episode.DiscoveryTaskID)
		_, err = s.mediaStateAt(internal, tx, step.Episode.DiscoveryTaskID, "", learning)
		return err
	})
	if err != nil {
		return nil, mediaError(err)
	}
	return context.WithValue(ctx, sourceContextKey{}, capability), nil
}

func (s *MediaStore) LoadSourceStep(ctx context.Context, id string) (media.IngestStep, error) {
	if ctx == nil || !canonicalID(id) {
		return media.IngestStep{}, media.ErrValidation
	}
	c, ok := ctx.Value(sourceContextKey{}).(sourceCapability)
	if !ok || c.issuer != s || c.internal || c.step != id {
		return media.IngestStep{}, ErrStaleAttempt
	}
	var step media.IngestStep
	_, err := s.mediaReadState(ctx, c.task, "", func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		var err error
		step, err = sourceStepAt(ctx, tx, id)
		if err != nil {
			return err
		}
		if step.Episode.DiscoveryTaskID != c.root || step.Episode.RecoveryEpoch != c.epoch || step.Work.RequestSHA256 != state.Request.Work.RequestSHA256 {
			return media.ErrRecovery
		}
		step.Work = state.Work
		return s.sourceFenceAt(ctx, tx, c)
	})
	return step, err
}

func (s *MediaStore) RecheckSourceStep(ctx context.Context, step media.IngestStep) error {
	current, err := s.LoadSourceStep(ctx, step.ID)
	if err != nil {
		return err
	}
	digest, err := media.WorkRequestDigest(step.Work)
	if err != nil || digest != current.Work.RequestSHA256 || digest != step.Work.RequestSHA256 {
		return media.ErrConflict
	}
	current.Work = media.Work{}
	step.Work = media.Work{}
	if !bytes.Equal(scheduleJSON(current), scheduleJSON(step)) {
		return media.ErrConflict
	}
	return nil
}

func (s *MediaStore) CompleteSourceDelivery(ctx context.Context) error {
	if ctx == nil {
		return ErrStaleAttempt
	}
	c, ok := ctx.Value(sourceContextKey{}).(sourceCapability)
	if !ok || c.issuer != s || c.internal {
		return ErrStaleAttempt
	}
	return s.sourceDeliveryTransition(ctx, c.message, "complete_source_delivery")
}

func (s *MediaStore) ArchiveSource(ctx context.Context, msg jobs.Message) error {
	return s.sourceDeliveryTransition(ctx, msg, "archive_source_delivery")
}

func (s *MediaStore) sourceDeliveryTransition(ctx context.Context, msg jobs.Message, function string) error {
	if ctx == nil || !s.sourceAvailable() || msg.Kind != "live_media_ingest" || !canonicalID(msg.OperationKey) || msg.ID < 1 || msg.ReadCount < 1 {
		return ErrStaleAttempt
	}
	proof, err := s.live.proof(ctx, "", "")
	if err != nil {
		return err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.live.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.live.checkProof(ctx, tx, proof); err != nil {
			return err
		}
		step, err := sourceStepAt(ctx, tx, msg.OperationKey)
		if err != nil {
			return err
		}
		internal := s.sourceInternal(ctx, step.Episode.DiscoveryTaskID)
		if _, err = s.mediaStateAt(internal, tx, step.Episode.DiscoveryTaskID, "", learning); err != nil {
			return err
		}
		var done bool
		query := "SELECT app.complete_source_delivery($1,$2,$3)"
		if function == "archive_source_delivery" {
			query = "SELECT app.archive_source_delivery($1,$2,$3)"
		}
		if err = sourceOutcomeAt(ctx, tx, step); err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, query, msg.ID, msg.ReadCount, msg.OperationKey).Scan(&done); err != nil {
			return err
		}
		if !done {
			return ErrStaleAttempt
		}
		return nil
	})
}

func (s *MediaStore) FailSource(ctx context.Context, msg jobs.Message, code string, terminal bool) error {
	if ctx == nil || !s.sourceAvailable() || msg.Kind != "live_media_ingest" || !canonicalID(msg.OperationKey) {
		return ErrStaleAttempt
	}
	proof, err := s.live.proof(ctx, "", "")
	if err != nil {
		return err
	}
	learning, err := s.live.learningProof(ctx)
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.live.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.live.checkProof(ctx, tx, proof); err != nil {
			return err
		}
		step, err := sourceStepAt(ctx, tx, msg.OperationKey)
		if err != nil {
			return err
		}
		internal := s.sourceInternal(ctx, step.Episode.DiscoveryTaskID)
		if _, err = s.mediaStateAt(internal, tx, step.Episode.DiscoveryTaskID, "", learning); err != nil {
			return err
		}
		var done bool
		if err := tx.QueryRow(ctx, "SELECT app.fail_source_delivery($1,$2,$3,$4,$5)", msg.ID, msg.ReadCount, msg.OperationKey, code, terminal).Scan(&done); err != nil {
			return err
		}
		if !done {
			return ErrStaleAttempt
		}
		return nil
	})
}
