package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
)

func preparedSourceFixture(t *testing.T) discoveryFixture {
	t.Helper()
	f := newDiscoveryFixture(t)
	if _, err := f.owner.Exec(f.ctx, "TRUNCATE pgmq.q_live_media_ingest,pgmq.a_live_media_ingest"); err != nil {
		t.Fatal(err)
	}
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 1); err != nil {
		t.Fatal(err)
	}
	msg, delivery := f.next(t)
	if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CompleteLiveDelivery(delivery); err != nil {
		t.Fatal(err)
	}
	if err := f.queue().Archive(f.ctx, msg); err != nil {
		t.Fatal(err)
	}
	f.media.options.SourceInventory = true
	return f
}

func TestDisposableSourceAdmissionRecovery(t *testing.T) {
	for _, stage := range []string{"intent", "applied"} {
		t.Run(stage, func(t *testing.T) {
			f := preparedSourceFixture(t)
			f.journal.fail = stage
			if err := f.media.EnqueueSourceSteps(f.ctx, 1); err == nil {
				t.Fatal("unconfirmed admission accepted")
			}
			var before []byte
			if err := f.owner.QueryRow(f.ctx, "SELECT body FROM app.media_ingest_episodes").Scan(&before); err != nil {
				t.Fatal(err)
			}
			if msg, err := f.media.ReadSource(f.ctx); err == nil || msg != nil {
				t.Fatal("pending admission consumable", msg, err)
			}
			f.journal.fail = ""
			if err := f.media.EnqueueSourceSteps(f.ctx, 1); err != nil {
				t.Fatal("resume original admission", err)
			}
			var after []byte
			if err := f.owner.QueryRow(f.ctx, "SELECT body FROM app.media_ingest_episodes").Scan(&after); err != nil || !bytes.Equal(before, after) {
				t.Fatal("admission anchors changed", err)
			}
			if msg, err := f.media.ReadSource(f.ctx); err != nil || msg == nil {
				t.Fatal("confirmed admission not recovered", msg, err)
			}
		})
	}
}

func TestSourceDeliveryRequiresRepositoryCarrier(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, ok := SourceDeliveryDeadline(ctx); ok {
		t.Fatal("ordinary deadline became source authority")
	}
	s := NewMediaStore(nil, MediaOptions{})
	for _, kind := range []string{"", "live_recording", "live_media_prepare", "live_media_ingest"} {
		if _, err := s.BeginSourceDelivery(ctx, jobs.Message{ID: 1, ReadCount: 1, Kind: kind, OperationKey: "cf74892e-a79e-4d42-9e7f-d8d6490ce550"}); err == nil {
			t.Fatal("missing repository accepted source delivery", kind)
		}
	}
}

func TestDisposableSourceAdmissionDelivery(t *testing.T) {
	f := newDiscoveryFixture(t)
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 1); err != nil {
		t.Fatal(err)
	}
	original := f.retained(t, 1)
	msg, delivery := f.next(t)
	if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CompleteLiveDelivery(delivery); err != nil {
		t.Fatal(err)
	}
	if err := f.queue().Archive(f.ctx, msg); err != nil {
		t.Fatal(err)
	}
	f.media.options.SourceInventory = true
	for range 2 {
		if err := f.media.EnqueueSourceSteps(f.ctx, 10); err != nil {
			t.Fatal("admit confirmed original discovery", err)
		}
	}
	var episodes, steps, queued int
	if err := f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.media_ingest_episodes),(SELECT count(*) FROM app.media_ingest_steps),(SELECT count(*) FROM pgmq.q_live_media_ingest q JOIN app.media_ingest_outbox o ON o.message_id=q.msg_id)").Scan(&episodes, &steps, &queued); err != nil || episodes != 1 || steps != 1 || queued != 1 {
		t.Fatal("one original admission and atomic outbox", episodes, steps, queued, err)
	}
	next, err := f.media.ReadSource(f.ctx)
	if err != nil || next == nil || next.Kind != "live_media_ingest" || next.ReadCount != 1 || next.OperationKey == original.Request.Work.TaskID {
		t.Fatal("dedicated task step message", next, err)
	}
	if _, err := f.media.LoadSourceStep(f.ctx, next.OperationKey); err == nil {
		t.Fatal("unmarked context loaded source work")
	}
	ctx, cancel := context.WithTimeout(f.ctx, media.SourceDeliveryDuration)
	defer cancel()
	wrong := *next
	wrong.Kind = "live_recording"
	if _, err := f.media.BeginSourceDelivery(ctx, wrong); err == nil {
		t.Fatal("alert capability became source authority")
	}
	source, err := f.media.BeginSourceDelivery(ctx, *next)
	if err != nil {
		t.Fatal("claim source step", err)
	}
	step, err := f.media.LoadSourceStep(source, next.OperationKey)
	if err != nil || step.Episode.DiscoveryTaskID != original.Request.Work.TaskID || step.Episode.EventReceiptID != f.receipt || step.Action != media.SourceInventory {
		t.Fatal("original source association", step, err)
	}
	if step.Episode.AdmittedAt.Equal(original.Event.Event.EventAt) || step.Episode.Deadline.Sub(step.Episode.AdmittedAt) != media.SourceEpisodeDuration || step.WorkDeadline.Sub(step.WorkStartedAt) != media.SourceWorkDuration {
		t.Fatal("original admission clocks", step.Episode, step.WorkStartedAt, step.WorkDeadline)
	}
	deadline, ok := SourceDeliveryDeadline(source)
	if !ok || deadline.After(time.Now().Add(media.SourceDeliveryDuration)) {
		t.Fatal("source deadline", deadline, ok)
	}
	if err := f.media.CompleteSourceDelivery(source); err == nil {
		t.Fatal("unfinished step completed")
	}
	if err := f.media.ArchiveSource(f.ctx, *next); err == nil {
		t.Fatal("unfinished source archived")
	}
	var generic bool
	if err := f.owner.QueryRow(f.ctx, "SELECT app.archive_job($1,$2)", next.ID, next.ReadCount).Scan(&generic); err != nil || generic {
		t.Fatal("generic queue archived source", generic, err)
	}
	if _, err := f.media.LoadWork(f.ctx, step.Work.TaskID); err == nil {
		t.Fatal("legacy work path bypassed source capability")
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_live_media_ingest SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", next.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.media.RecheckSourceStep(source, step); err == nil {
		t.Fatal("expired queue lease accepted")
	}
}

func TestDisposableSourceStepOriginalEvidence(t *testing.T) {
	f := preparedSourceFixture(t)
	if err := f.media.EnqueueSourceSteps(f.ctx, 1); err != nil {
		t.Fatal(err)
	}
	msg, err := f.media.ReadSource(f.ctx)
	if err != nil || msg == nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, time.Minute)
	defer cancel()
	ctx, err = f.media.BeginSourceDelivery(ctx, *msg)
	if err != nil {
		t.Fatal(err)
	}
	step, err := f.media.LoadSourceStep(ctx, msg.OperationKey)
	if err != nil {
		t.Fatal(err)
	}
	changed := step
	discovery := *step.Work.Discovery
	discovery.OccurrenceID = "foreign-occurrence"
	changed.Work.Discovery = &discovery
	if err := f.media.RecheckSourceStep(ctx, changed); err == nil {
		t.Error("caller changed original work accepted")
	}
	err = func() error {
		tx, err := f.owner.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		var body []byte
		if err := tx.QueryRow(ctx, "SELECT body FROM app.media_ingest_steps WHERE id=$1", msg.OperationKey).Scan(&body); err != nil {
			return err
		}
		var stored media.IngestStep
		if err := json.Unmarshal(body, &stored); err != nil {
			return err
		}
		stored.Ordinal = 1
		body = scheduleJSON(stored)
		if _, err := tx.Exec(ctx, "ALTER TABLE app.media_ingest_steps DISABLE TRIGGER USER"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE app.media_ingest_steps SET ordinal=1,body=$2,body_sha256=$3 WHERE id=$1", msg.OperationKey, body, hashBytes(body)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "ALTER TABLE app.media_ingest_steps ENABLE TRIGGER USER"); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.media.LoadSourceStep(ctx, msg.OperationKey); err == nil {
		t.Fatal("self-consistent restored step overrode independent original admission")
	}
}

func TestDisposableSourceFailureRequiresClaim(t *testing.T) {
	f := preparedSourceFixture(t)
	if err := f.media.EnqueueSourceSteps(f.ctx, 1); err != nil {
		t.Fatal(err)
	}
	msg, err := f.media.ReadSource(f.ctx)
	if err != nil || msg == nil {
		t.Fatal(err)
	}
	if err := f.media.FailSource(f.ctx, *msg, "handler_failed", true); err == nil {
		t.Fatal("unclaimed queue message granted source failure authority")
	}
}

func TestDisposableSourceSchema(t *testing.T) {
	f := newLiveTestFixture(t)
	for _, table := range []string{"live_capacity_reservations", "live_capacity_charges", "media_ingest_episodes", "media_ingest_work", "media_ingest_steps", "media_ingest_outbox", "media_ingest_deliveries", "media_ingest_failures", "media_ingest_selections"} {
		var enabled, forced, canDelete, publicRead bool
		err := f.owner.QueryRow(f.ctx, `SELECT c.relrowsecurity,c.relforcerowsecurity,has_table_privilege('lawyerbano_runtime',c.oid,'DELETE'),
 EXISTS(SELECT 1 FROM aclexplode(coalesce(c.relacl,acldefault('r',c.relowner))) a WHERE a.grantee=0 AND a.privilege_type='SELECT')
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='app' AND c.relname=$1`, table).Scan(&enabled, &forced, &canDelete, &publicRead)
		if err != nil || !enabled || !forced || canDelete || publicRead {
			t.Fatal("source schema grants", table, enabled, forced, canDelete, publicRead, err)
		}
	}
	for _, table := range []string{"q_live_media_ingest", "a_live_media_ingest"} {
		if _, err := f.store.pool.Exec(f.ctx, "SELECT * FROM pgmq."+table); err == nil {
			t.Fatal("runtime bypassed source queue function", table)
		}
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	for _, file := range []string{"migrations/000035_media_ingest.down.sql", "migrations/000035_media_ingest.up.sql"} {
		body, err := migrations.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(f.ctx, string(body)); err != nil {
			t.Fatal("source migration recreation", file, err)
		}
	}
	var count int
	if err := tx.QueryRow(f.ctx, "SELECT count(*) FROM app.media_ingest_steps").Scan(&count); err != nil || count != 0 {
		t.Fatal("recreated source steps", count, err)
	}
}

func sourceInventoryDelivery(t *testing.T, f discoveryFixture) (context.Context, media.IngestStep) {
	t.Helper()
	if err := f.media.EnqueueSourceSteps(f.ctx, 1); err != nil {
		t.Fatal(err)
	}
	msg, err := f.media.ReadSource(f.ctx)
	if err != nil || msg == nil {
		t.Fatal("source inventory message", msg, err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, time.Minute)
	t.Cleanup(cancel)
	ctx, err = f.media.BeginSourceDelivery(ctx, *msg)
	if err != nil {
		t.Fatal(err)
	}
	step, err := f.media.LoadSourceStep(ctx, msg.OperationKey)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, step
}

func TestDisposableSourceInventoryRequiresRawEvidence(t *testing.T) {
	f := preparedSourceFixture(t)
	ctx, step := sourceInventoryDelivery(t, f)
	at := time.Now().UTC()
	d := step.Work.Discovery
	file := live.RecordingFile{Source: live.RecordingIdentity{AccountID: d.AccountID, OwnerID: d.OwnerID, MeetingID: d.MeetingID, OccurrenceID: d.OccurrenceID, FileID: "video"}, Type: "MP4", Layout: media.DefaultLayout, Status: "completed", Size: 1024, StartsAt: at.Add(-time.Hour), EndsAt: at.Add(-time.Minute), ObservedAt: at}
	result := media.Result{TaskID: step.Work.TaskID, OperationID: step.Work.OperationID, MutationOperationID: step.Work.MutationOperationID, RequestSHA256: step.Work.RequestSHA256, Stage: media.StageDiscovery, Outcome: media.OutcomeObserved, ObservedAt: at, Discovery: &live.RecordingPage{Files: []live.RecordingFile{file}, Terminal: true, ObservedAt: at}}
	if err := f.media.RecordResult(ctx, step.Work, result); err == nil {
		t.Fatal("filtered page accepted without complete raw occurrence evidence")
	}
}

func TestDisposableSourceCompletionOriginalOutcome(t *testing.T) {
	for _, kind := range []string{"admission", "other_task_result", "foreign_epoch"} {
		t.Run(kind, func(t *testing.T) {
			f := preparedSourceFixture(t)
			ctx, step := sourceInventoryDelivery(t, f)
			operation := mediaKey("source-admission", step.Work.TaskID, nil)
			if kind == "foreign_epoch" {
				if err := f.media.RecordSourceInventory(ctx, step, sourceFixtureInventory(f, step, "file-a", "file-b")); err != nil {
					t.Fatal(err)
				}
				operation = mediaKey("result", step.Work.TaskID, nil)
				if _, err := f.owner.Exec(ctx, `ALTER TABLE app.live_operations DISABLE TRIGGER USER; UPDATE app.live_operations SET epoch=epoch+1 WHERE id='`+operation+`'; ALTER TABLE app.live_operations ENABLE TRIGGER USER`); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "other_task_result" {
				if err := f.media.RecordSourceInventory(ctx, step, sourceFixtureInventory(f, step, "file-a", "file-b")); err != nil {
					t.Fatal(err)
				}
				operation = mediaKey("result", step.Work.TaskID, nil)
				f.recording(t, []string{"file-a", "file-b", "file-c"}, "different-result-task")
				if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
					t.Fatal(err)
				}
				msg, delivery := f.next(t)
				if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
					t.Fatal(err)
				}
				if err := f.store.CompleteLiveDelivery(delivery); err != nil {
					t.Fatal(err)
				}
				if err := f.queue().Archive(f.ctx, msg); err != nil {
					t.Fatal(err)
				}
				ctx, step = sourceNextInventory(t, f)
			}
			if kind != "foreign_epoch" {
				if _, err := f.store.pool.Exec(ctx, `UPDATE app.media_ingest_steps SET state='done',outcome_operation_id=$2 WHERE id=$1`, step.ID, operation); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.media.CompleteSourceDelivery(ctx); err == nil {
				t.Error("unrelated confirmed operation authorized completion")
			}
			c := ctx.Value(sourceContextKey{}).(sourceCapability)
			if err := f.media.ArchiveSource(ctx, c.message); err == nil {
				t.Error("unrelated confirmed operation authorized archive")
			}
			for _, function := range []string{"complete_source_delivery", "archive_source_delivery"} {
				var accepted bool
				if err := f.store.pool.QueryRow(ctx, "SELECT app."+function+"($1,$2,$3)", c.message.ID, c.message.ReadCount, step.ID).Scan(&accepted); err != nil || accepted {
					t.Error("SQL accepted unrelated confirmed outcome", function, accepted, err)
				}
			}
			var completed, archived bool
			if err := f.owner.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.media_ingest_deliveries WHERE message_id=$1 AND completed_at IS NOT NULL),EXISTS(SELECT 1 FROM pgmq.a_live_media_ingest WHERE msg_id=$1)`, c.message.ID).Scan(&completed, &archived); err != nil || completed || archived {
				t.Fatal("refused outcome changed delivery", completed, archived, err)
			}
		})
	}
}

func TestDisposableSourceInventoryInvalidEvidence(t *testing.T) {
	f := preparedSourceFixture(t)
	ctx, step := sourceInventoryDelivery(t, f)
	v := sourceFixtureInventory(f, step, "file-a", "file-b")
	for _, tc := range []struct {
		name   string
		change func(*live.OccurrenceInventory)
	}{
		{"filtered_count", func(v *live.OccurrenceInventory) { v.RawCount = 2 }},
		{"nonterminal", func(v *live.OccurrenceInventory) { v.Terminal = false }},
		{"unconfirmed_file", func(v *live.OccurrenceInventory) { v.Facts[0].File.Source.FileID = "unconfirmed" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := v
			bad.Facts = append([]live.RecordingInventoryFact(nil), v.Facts...)
			tc.change(&bad)
			if err := f.media.RecordSourceInventory(ctx, step, bad); err == nil {
				t.Fatal("invalid inventory accepted")
			}
		})
	}
	c := ctx.Value(sourceContextKey{}).(sourceCapability)
	if _, err := f.owner.Exec(ctx, "UPDATE pgmq.q_live_media_ingest SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1", c.message.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.media.RecordSourceInventory(ctx, step, v); err == nil {
		t.Fatal("expired original delivery committed inventory")
	}
	var count int
	if err := f.owner.QueryRow(ctx, "SELECT count(*) FROM app.media_work_results WHERE task_id=$1", step.Work.TaskID).Scan(&count); err != nil || count != 0 {
		t.Fatal("invalid evidence retained result", count, err)
	}
}

func sourceFixtureInventory(f discoveryFixture, step media.IngestStep, ids ...string) live.OccurrenceInventory {
	at := time.Now().UTC()
	d := step.Work.Discovery
	identity := live.RecordingIdentity{AccountID: d.AccountID, OwnerID: d.OwnerID, MeetingID: d.MeetingID, OccurrenceID: d.OccurrenceID}
	count := len(ids) + 1
	v := live.OccurrenceInventory{Version: 1, Source: identity, CountUnit: "recording_files_and_participant_audio_files", RawCount: count, RecordingCount: count, ReportedCount: &count, Terminal: true, ObservedAt: at}
	for i, id := range ids {
		file := live.RecordingFile{Source: identity, Type: "MP4", Layout: media.DefaultLayout, Status: "completed", Size: 1024, StartsAt: f.start.Add(time.Duration(i) * time.Minute), EndsAt: f.start.Add(time.Duration(i+1) * time.Minute), ObservedAt: at}
		file.Source.FileID = id
		v.Facts = append(v.Facts, live.RecordingInventoryFact{Category: "recording_files", File: file})
	}
	caption := live.RecordingFile{Source: identity, Type: "CC", ObservedAt: at}
	caption.Source.FileID = "caption"
	v.Facts = append(v.Facts, live.RecordingInventoryFact{Category: "recording_files", File: caption, Exclusion: "captions"})
	return v
}

func TestDisposableSourceInventoryContinuation(t *testing.T) {
	f := preparedSourceFixture(t)
	ctx, step := sourceInventoryDelivery(t, f)
	v := sourceFixtureInventory(f, step, "file-a", "file-b")
	for range 2 {
		if err := f.media.RecordSourceInventory(ctx, step, v); err != nil {
			t.Fatal("record original inventory", err)
		}
	}
	var selections, validators, outbox int
	var state string
	if err := f.owner.QueryRow(ctx, `SELECT (SELECT count(*) FROM app.media_ingest_selections),(SELECT count(*) FROM app.media_ingest_steps WHERE action='validator'),(SELECT count(*) FROM app.media_ingest_outbox WHERE message_id IS NULL),(SELECT state FROM app.media_ingest_steps WHERE id=$1)`, step.ID).Scan(&selections, &validators, &outbox, &state); err != nil || selections != 1 || validators != 2 || outbox != 2 || state != "done" {
		t.Fatal("atomic selection and continuation", selections, validators, outbox, state, err)
	}
	var body []byte
	if err := f.owner.QueryRow(ctx, "SELECT result_body FROM app.media_work_requests WHERE task_id=$1", step.Work.TaskID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	result, err := mediaResultFromBody(body)
	if err != nil || result.SourceInventory == nil || result.SourceInventory.Inventory.RawCount != 3 || len(result.Discovery.Files) != 2 || *result.Discovery.Total != 3 {
		t.Fatal("raw versus selected evidence", err)
	}
	for range 2 {
		if err = f.media.CompleteSourceDelivery(ctx); err != nil {
			t.Fatal("complete confirmed inventory", err)
		}
	}
	c := ctx.Value(sourceContextKey{}).(sourceCapability)
	for range 2 {
		if err = f.media.ArchiveSource(ctx, c.message); err != nil {
			t.Fatal("archive confirmed inventory", err)
		}
	}
	if err = f.media.EnqueueSourceSteps(ctx, 10); err != nil {
		t.Fatal("recover confirmed outbox", err)
	}
	msg, err := f.media.ReadSource(ctx)
	if err != nil || msg == nil || msg.ReadCount != 1 {
		t.Fatal("new continuation message", msg, err)
	}
	nextCtx, err := f.media.BeginSourceDelivery(ctx, *msg)
	if err != nil {
		t.Fatal(err)
	}
	next, err := f.media.LoadSourceStep(nextCtx, msg.OperationKey)
	if err != nil || next.Action != media.SourceValidator || next.ID == step.ID || next.File == nil || !next.WorkDeadline.Equal(step.WorkDeadline) || !next.Episode.AdmittedAt.Equal(step.Episode.AdmittedAt) {
		t.Fatal("original validator continuation", next, err)
	}
}

func TestDisposableSourceInventoryConfirmationRecovery(t *testing.T) {
	for _, failure := range []string{"intent", "applied"} {
		t.Run(failure, func(t *testing.T) {
			f := preparedSourceFixture(t)
			ctx, step := sourceInventoryDelivery(t, f)
			v := sourceFixtureInventory(f, step, "file-a", "file-b")
			f.journal.fail = failure
			if err := f.media.RecordSourceInventory(ctx, step, v); err == nil {
				t.Fatal("unconfirmed inventory accepted")
			}
			if err := f.media.CompleteSourceDelivery(ctx); err == nil {
				t.Fatal("unconfirmed inventory completed")
			}
			if msg, err := f.media.ReadSource(ctx); msg != nil || err == nil {
				t.Fatal("pending source result consumable", msg, err)
			}
			f.journal.fail = ""
			if err := f.media.RecordSourceInventory(ctx, step, v); err != nil {
				t.Fatal("resume original result", err)
			}
			if err := f.media.EnqueueSourceSteps(ctx, 10); err != nil {
				t.Fatal("confirmed successor catch-up", err)
			}
		})
	}
}

func sourceNextInventory(t *testing.T, f discoveryFixture) (context.Context, media.IngestStep) {
	t.Helper()
	if err := f.media.EnqueueSourceSteps(f.ctx, 100); err != nil {
		t.Fatal(err)
	}
	for range 10 {
		msg, err := f.media.ReadSource(f.ctx)
		if err != nil || msg == nil {
			t.Fatal("next inventory", msg, err)
		}
		ctx, cancel := context.WithTimeout(f.ctx, time.Minute)
		t.Cleanup(cancel)
		ctx, err = f.media.BeginSourceDelivery(ctx, *msg)
		if err != nil {
			t.Fatal(err)
		}
		step, err := f.media.LoadSourceStep(ctx, msg.OperationKey)
		if err != nil {
			t.Fatal(err)
		}
		if step.Action == media.SourceInventory {
			return ctx, step
		}
	}
	t.Fatal("inventory step missing")
	return nil, media.IngestStep{}
}

func TestDisposableSourceInventorySelectionRevisions(t *testing.T) {
	f := preparedSourceFixture(t)
	ctx, step := sourceInventoryDelivery(t, f)
	v := sourceFixtureInventory(f, step, "file-a", "file-b")
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- f.media.RecordSourceInventory(ctx, step, v) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil && !errors.Is(err, media.ErrRecovery) {
			t.Fatal("concurrent inventory", err)
		}
	}
	if err := f.media.RecordSourceInventory(ctx, step, v); err != nil {
		t.Fatal("converge duplicate inventory", err)
	}
	var original []byte
	if err := f.owner.QueryRow(ctx, "SELECT body FROM app.media_ingest_selections WHERE discovery_task_id=$1", step.Work.TaskID).Scan(&original); err != nil {
		t.Fatal(err)
	}
	var first media.SourceSelectionRevision
	if json.Unmarshal(original, &first) != nil {
		t.Fatal("selection decoding")
	}
	f.recording(t, []string{"file-b", "file-a"}, "same-inventory-alias")
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	var roots int
	if err := f.owner.QueryRow(ctx, "SELECT count(*) FROM app.media_discovery_requests").Scan(&roots); err != nil || roots != 1 {
		t.Fatal("unchanged receipt split source work", roots, err)
	}
	f.recording(t, []string{"file-a", "file-b", "file-c"}, "added-inventory-file")
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	msg, delivery := f.next(t)
	if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CompleteLiveDelivery(delivery); err != nil {
		t.Fatal(err)
	}
	if err := f.queue().Archive(f.ctx, msg); err != nil {
		t.Fatal(err)
	}
	nextCtx, next := sourceNextInventory(t, f)
	added := sourceFixtureInventory(f, next, "file-a", "file-b", "file-c")
	added.Facts[2].File.StartsAt = f.start.Add(-time.Minute)
	added.Facts[2].File.EndsAt = f.start
	changed := added
	changed.Facts = append([]live.RecordingInventoryFact(nil), added.Facts...)
	changed.Facts[0].File.Size++
	if err := f.media.RecordSourceInventory(nextCtx, next, changed); err == nil {
		t.Fatal("changed facts silently replaced original generation")
	}
	if err := f.media.RecordSourceInventory(nextCtx, next, added); err != nil {
		t.Fatal("admit confirmed new file", err)
	}
	var raw, unchanged []byte
	var validators int
	if err := f.owner.QueryRow(nextCtx, "SELECT body FROM app.media_ingest_selections WHERE discovery_task_id=$1", next.Work.TaskID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var revision media.SourceSelectionRevision
	if json.Unmarshal(raw, &revision) != nil || revision.PreviousID != first.ID || len(revision.Members) != 3 || revision.Members[1] != first.Members[0] || revision.Members[2] != first.Members[1] || revision.Members[0].SourceSequence != 3 || revision.Members[0].DiscoveryTaskID != next.Work.TaskID {
		t.Fatal("original members or append sequence changed", revision)
	}
	if err := f.owner.QueryRow(nextCtx, "SELECT body FROM app.media_ingest_selections WHERE discovery_task_id=$1", step.Work.TaskID).Scan(&unchanged); err != nil || !bytes.Equal(original, unchanged) {
		t.Fatal("rewritten original selection", err)
	}
	if err := f.owner.QueryRow(nextCtx, "SELECT count(*) FROM app.media_ingest_steps WHERE action='validator'").Scan(&validators); err != nil || validators != 3 {
		t.Fatal("duplicate original transfer work", validators, err)
	}
	tx, err := f.owner.Begin(nextCtx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(nextCtx)
	r, err := mediaRequestAt(nextCtx, tx, next.Work.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := sourceOriginalResultAt(nextCtx, tx, r, "")
	if err != nil {
		t.Fatal(err)
	}
	sequence, originalResult, err := sourceMemberProvenanceAt(nextCtx, tx, r, result, added.Facts[2].File)
	if err != nil || sequence != 3 || originalResult != first.ResultOperationID {
		t.Fatal("new source projection lost original recording provenance", sequence, originalResult, err)
	}
	if _, _, err = sourceMemberProvenanceAt(nextCtx, tx, r, result, added.Facts[0].File); err == nil {
		t.Fatal("alias admitted replacement source for unchanged file")
	}
}
