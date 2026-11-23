package db

import (
	"bytes"
	"context"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/jackc/pgx/v5"
)

func sourceRecordingID(w media.Work) string {
	d := w.Discovery
	return mediaKey("recording", w.ClassID, struct{ Environment, Account, Occurrence string }{d.Environment, d.AccountID, d.OccurrenceID})
}

func sourceValidatorStep(parent media.IngestStep, member media.SourceSelectionMember) media.IngestStep {
	next := parent
	next.ID, next.Action, next.Ordinal = member.ValidatorStepID, media.SourceValidator, member.SourceSequence
	file := member.File
	next.File = &file
	return next
}

func sourceOriginalResultAt(ctx context.Context, tx pgx.Tx, r mediaRequest, own string) (media.Result, error) {
	result, err := mediaResultFromBody(r.ResultBody)
	if err != nil || result.SourceInventory == nil || mediaValidateResult(r, nil, result, result.ObservedAt) != nil {
		return media.Result{}, media.ErrRecovery
	}
	evidence := mediaBoundEvidence(r, nil, "", r.ResultBody)
	op, authority, err := scheduleOperation(ctx, tx, r.Plan.ResultID, "media_result", "media_task", r.Work.TaskID, evidence)
	if err != nil || authority != r.Work.Authority || op.State != "confirmed" && op.ID != own || op.State != "prepared" && scheduleApplied(op, evidence) != nil {
		return media.Result{}, media.ErrRecovery
	}
	var raw, hash []byte
	var operation string
	if err = tx.QueryRow(ctx, "SELECT operation_id,body,body_sha256 FROM app.media_work_results WHERE task_id=$1", r.Work.TaskID).Scan(&operation, &raw, &hash); err != nil || operation != r.Plan.ResultID || !bytes.Equal(raw, r.ResultBody) || !bytes.Equal(hash, hashBytes(raw)) {
		return media.Result{}, media.ErrRecovery
	}
	return result, nil
}

func sourceSelectionHistoryAt(ctx context.Context, tx pgx.Tx, r mediaRequest) ([]media.SourceInventoryEvidence, error) {
	rows, err := tx.Query(ctx, "SELECT id,discovery_task_id,coalesce(previous_id::text,''),result_operation_id,body,body_sha256 FROM app.media_ingest_selections WHERE recording_id=$1", sourceRecordingID(r.Work))
	if err != nil {
		return nil, err
	}
	type row struct {
		id, task, previous, operation string
		body, hash                    []byte
	}
	var saved []row
	storedBytes := 0
	for rows.Next() {
		var v row
		if err = rows.Scan(&v.id, &v.task, &v.previous, &v.operation, &v.body, &v.hash); err != nil {
			rows.Close()
			return nil, err
		}
		saved = append(saved, v)
		storedBytes += len(v.body)
		if len(saved) > 256 || storedBytes > mediaBodyLimit {
			rows.Close()
			return nil, media.ErrRecovery
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	byPrevious := map[string]media.SourceInventoryEvidence{}
	resultBytes := 0
	for _, v := range saved {
		previous, err := mediaRequestAt(ctx, tx, v.task)
		if err != nil || previous.Work.Discovery == nil || previous.Work.ClassID != r.Work.ClassID || previous.Work.ClassRevision != r.Work.ClassRevision || previous.Work.BatchID != r.Work.BatchID || previous.Work.Authority != r.Work.Authority || sourceRecordingID(previous.Work) != sourceRecordingID(r.Work) {
			return nil, media.ErrRecovery
		}
		resultBytes += len(previous.ResultBody)
		if resultBytes > mediaBodyLimit {
			return nil, media.ErrRecovery
		}
		result, err := sourceOriginalResultAt(ctx, tx, previous, r.Plan.ResultID)
		if err != nil {
			return nil, err
		}
		e := *result.SourceInventory
		selection := e.Selection
		if selection.ID != v.id || selection.DiscoveryTaskID != v.task || selection.PreviousID != v.previous || selection.ResultOperationID != v.operation || selection.EventReceiptID != previous.Plan.EventReceiptID || !bytes.Equal(v.body, scheduleJSON(selection)) || !bytes.Equal(v.hash, hashBytes(v.body)) {
			return nil, media.ErrRecovery
		}
		if _, exists := byPrevious[v.previous]; exists {
			return nil, media.ErrRecovery
		}
		byPrevious[v.previous] = e
	}
	var history []media.SourceInventoryEvidence
	previous := ""
	for len(history) < len(saved) {
		e, ok := byPrevious[previous]
		if !ok {
			return nil, media.ErrRecovery
		}
		history = append(history, e)
		delete(byPrevious, previous)
		previous = e.Selection.ID
	}
	return history, nil
}

func sourceSelectionAt(ctx context.Context, tx pgx.Tx, r mediaRequest, inventory live.OccurrenceInventory) (media.SourceSelectionRevision, error) {
	files, err := media.ValidateSourceInventory(inventory, *r.Work.Discovery, inventory.ObservedAt)
	if err != nil {
		return media.SourceSelectionRevision{}, err
	}
	retained, err := discoveryRequestAt(ctx, tx, r.Work.TaskID)
	if err != nil || retained.Request.Plan != r.Plan {
		return media.SourceSelectionRevision{}, media.ErrRecovery
	}
	raw := map[string]live.RecordingInventoryFact{}
	for _, fact := range inventory.Facts {
		if fact.File.Source.FileID != "" {
			raw[fact.File.Source.FileID] = fact
		}
	}
	confirmed := map[string]bool{}
	for _, id := range retained.Semantic.Files {
		if _, ok := raw[id]; !ok {
			return media.SourceSelectionRevision{}, media.ErrConflict
		}
		confirmed[id] = true
	}
	for _, file := range files {
		if !confirmed[file.Source.FileID] {
			return media.SourceSelectionRevision{}, media.ErrConflict
		}
	}
	history, err := sourceSelectionHistoryAt(ctx, tx, r)
	if err != nil {
		return media.SourceSelectionRevision{}, err
	}
	selection := media.SourceSelectionRevision{Version: 1, ID: mediaKey("source-selection", r.Work.TaskID, nil), RecordingID: sourceRecordingID(r.Work), DiscoveryTaskID: r.Work.TaskID, EventReceiptID: r.Plan.EventReceiptID, ResultOperationID: r.Plan.ResultID, Members: []media.SourceSelectionMember{}}
	members := map[string]media.SourceSelectionMember{}
	sequence := 0
	for _, old := range history {
		if old.Selection.ID == selection.ID {
			break
		}
		for _, fact := range old.Inventory.Facts {
			id := fact.File.Source.FileID
			current, ok := raw[id]
			if id == "" || !ok {
				continue
			}
			current.File.ObservedAt = fact.File.ObservedAt
			if current != fact {
				return media.SourceSelectionRevision{}, media.ErrConflict
			}
		}
		for _, member := range old.Selection.Members {
			members[member.File.Source.FileID] = member
			sequence = max(sequence, member.SourceSequence)
		}
		selection.PreviousID = old.Selection.ID
	}
	for _, file := range files {
		member, found := members[file.Source.FileID]
		if found {
			current := file
			current.ObservedAt = member.File.ObservedAt
			if current != member.File {
				return media.SourceSelectionRevision{}, media.ErrConflict
			}
			delete(members, file.Source.FileID)
		} else {
			sequence++
			member = media.SourceSelectionMember{File: file, DiscoveryTaskID: r.Work.TaskID, ValidatorStepID: mediaKey("source-validator", r.Work.TaskID, file.Source), SourceSequence: sequence, Generation: 1}
		}
		selection.Members = append(selection.Members, member)
	}
	if len(members) != 0 || sequence > media.MaximumParts {
		return media.SourceSelectionRevision{}, media.ErrConflict
	}
	return selection, nil
}

func (s *MediaStore) RecordSourceInventory(ctx context.Context, step media.IngestStep, inventory live.OccurrenceInventory) error {
	if ctx == nil || step.Action != media.SourceInventory || step.Work.Discovery == nil {
		return media.ErrValidation
	}
	c, ok := ctx.Value(sourceContextKey{}).(sourceCapability)
	if !ok || c.issuer != s || c.internal || c.step != step.ID || c.task != step.Work.TaskID {
		return ErrStaleAttempt
	}
	var result media.Result
	_, err := s.mediaReadState(ctx, step.Work.TaskID, mediaKey("result", step.Work.TaskID, nil), func(ctx context.Context, tx pgx.Tx, state mediaState) error {
		if err := mediaCallerWork(step.Work, state); err != nil {
			return err
		}
		stored, err := sourceStepAt(ctx, tx, step.ID)
		if err != nil {
			return err
		}
		input := step
		input.Work = stored.Work
		if !bytes.Equal(scheduleJSON(stored), scheduleJSON(input)) {
			return media.ErrConflict
		}
		if len(state.Request.ResultBody) > 0 {
			result, err = mediaResultFromBody(state.Request.ResultBody)
			if err != nil || result.SourceInventory == nil || !bytes.Equal(scheduleJSON(result.SourceInventory.Inventory), scheduleJSON(inventory)) {
				return media.ErrConflict
			}
			return nil
		}
		selection, err := sourceSelectionAt(ctx, tx, state.Request, inventory)
		if err != nil {
			return err
		}
		files, err := media.ValidateSourceInventory(inventory, *state.Work.Discovery, state.Work.CheckedAt)
		if err != nil {
			return err
		}
		total := inventory.RawCount
		result = media.Result{TaskID: state.Work.TaskID, OperationID: state.Work.OperationID, MutationOperationID: state.Work.MutationOperationID, RequestSHA256: state.Work.RequestSHA256, Stage: media.StageDiscovery, Outcome: media.OutcomeObserved, ObservedAt: inventory.ObservedAt,
			Discovery: &live.RecordingPage{Files: files, Total: &total, Terminal: true, ObservedAt: inventory.ObservedAt}, SourceInventory: &media.SourceInventoryEvidence{Inventory: inventory, Selection: selection}}
		return nil
	})
	if err != nil {
		return err
	}
	return s.RecordResult(ctx, step.Work, result)
}

func sourceCheckInventoryAt(ctx context.Context, tx pgx.Tx, r mediaRequest, result media.Result) error {
	var enrolled bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.media_ingest_episodes WHERE discovery_task_id=$1)", r.Work.TaskID).Scan(&enrolled); err != nil {
		return err
	}
	if !enrolled {
		if result.SourceInventory != nil {
			return media.ErrValidation
		}
		return nil
	}
	if result.SourceInventory == nil || media.ValidateSourceInventoryResult(r.Work, result) != nil {
		return media.ErrValidation
	}
	selection, err := sourceSelectionAt(ctx, tx, r, result.SourceInventory.Inventory)
	if err != nil {
		return err
	}
	if !bytes.Equal(scheduleJSON(selection), scheduleJSON(result.SourceInventory.Selection)) {
		return media.ErrRecovery
	}
	return nil
}

func sourceApplyInventory(ctx context.Context, tx pgx.Tx, r mediaRequest, result media.Result) error {
	if err := sourceCheckInventoryAt(ctx, tx, r, result); err != nil {
		return err
	}
	if result.SourceInventory == nil {
		return nil
	}
	c, ok := ctx.Value(sourceContextKey{}).(sourceCapability)
	if !ok || c.internal || c.task != r.Work.TaskID {
		return ErrStaleAttempt
	}
	step, err := sourceStepAt(ctx, tx, c.step)
	if err != nil || step.Action != media.SourceInventory {
		return media.ErrRecovery
	}
	selection := result.SourceInventory.Selection
	body := scheduleJSON(selection)
	_, err = tx.Exec(ctx, `INSERT INTO app.media_ingest_selections(id,recording_id,discovery_task_id,previous_id,result_operation_id,body,body_sha256) VALUES($1,$2,$3,nullif($4,'')::uuid,$5,$6,$7)`, selection.ID, selection.RecordingID, selection.DiscoveryTaskID, selection.PreviousID, selection.ResultOperationID, body, hashBytes(body))
	if err != nil {
		return err
	}
	for _, member := range selection.Members {
		if member.DiscoveryTaskID == r.Work.TaskID {
			if err = sourceInsertStep(ctx, tx, sourceValidatorStep(step, member), r.Plan.ResultID); err != nil {
				return err
			}
		}
	}
	tag, err := tx.Exec(ctx, "UPDATE app.media_ingest_steps SET state='done',outcome_operation_id=$2 WHERE id=$1 AND state='pending'", step.ID, r.Plan.ResultID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return media.ErrRecovery
	}
	return nil
}

func sourceValidatorEvidenceAt(ctx context.Context, tx pgx.Tx, parent, step media.IngestStep) error {
	r, err := mediaRequestAt(ctx, tx, parent.Work.TaskID)
	if err != nil {
		return err
	}
	result, err := sourceOriginalResultAt(ctx, tx, r, r.Plan.ResultID)
	if err != nil {
		return err
	}
	for _, member := range result.SourceInventory.Selection.Members {
		if member.DiscoveryTaskID == r.Work.TaskID && member.ValidatorStepID == step.ID {
			if bytes.Equal(scheduleJSON(sourceValidatorStep(parent, member)), scheduleJSON(step)) {
				return nil
			}
		}
	}
	return media.ErrRecovery
}

func sourceMemberProvenanceAt(ctx context.Context, tx pgx.Tx, r mediaRequest, result media.Result, file live.RecordingFile) (int, string, error) {
	if result.SourceInventory == nil {
		return 0, "", nil
	}
	history, err := sourceSelectionHistoryAt(ctx, tx, r)
	if err != nil || len(history) == 0 {
		return 0, "", media.ErrRecovery
	}
	for _, member := range result.SourceInventory.Selection.Members {
		if member.DiscoveryTaskID == r.Work.TaskID && member.File == file {
			return member.SourceSequence, history[0].Selection.ResultOperationID, nil
		}
	}
	return 0, "", media.ErrRecovery
}

func sourceOutcomeAt(ctx context.Context, tx pgx.Tx, step media.IngestStep) error {
	if step.Action != media.SourceInventory {
		return media.ErrRecovery
	}
	r, err := mediaRequestAt(ctx, tx, step.Work.TaskID)
	if err != nil {
		return err
	}
	result, err := sourceOriginalResultAt(ctx, tx, r, "")
	if err != nil {
		return err
	}
	if err = sourceCheckInventoryAt(ctx, tx, r, result); err != nil {
		return err
	}
	var done bool
	if err = tx.QueryRow(ctx, "SELECT app.source_outcome_confirmed($1)", step.ID).Scan(&done); err != nil {
		return err
	}
	if !done {
		return media.ErrRecovery
	}
	for _, member := range result.SourceInventory.Selection.Members {
		if member.DiscoveryTaskID != r.Work.TaskID {
			continue
		}
		next, err := sourceStepAt(ctx, tx, member.ValidatorStepID)
		if err != nil || !bytes.Equal(scheduleJSON(next), scheduleJSON(sourceValidatorStep(step, member))) {
			return media.ErrRecovery
		}
		var operation string
		if err = tx.QueryRow(ctx, "SELECT operation_id FROM app.media_ingest_outbox WHERE step_id=$1", next.ID).Scan(&operation); err != nil || operation != r.Plan.ResultID {
			return media.ErrRecovery
		}
	}
	return nil
}
