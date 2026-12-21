package db

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/jackc/pgx/v5"
)

type MediaReadOptions struct{ Available bool }

type MediaRepository struct {
	store        *MediaStore
	options      MediaReadOptions
	publications *MediaPublications
}

func NewMediaRepository(store *MediaStore, options MediaReadOptions) *MediaRepository {
	return &MediaRepository{store: store, options: options}
}

func NewReleasedMediaRepository(store *MediaStore, publications *MediaPublications) *MediaRepository {
	return &MediaRepository{store: store, options: MediaReadOptions{Available: publications != nil && publications.store == store}, publications: publications}
}

var _ media.Repository = (*MediaRepository)(nil)

func (r *MediaRepository) input(ctx context.Context, session identity.Session) error {
	if ctx == nil {
		return media.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !canonicalID(session.ID) || !canonicalID(session.Account.ID) {
		return identity.ErrSessionStale
	}
	if r == nil || !r.options.Available || r.store == nil || r.store.live == nil {
		return media.ErrUnavailable
	}
	s := r.store.live
	if s.pool == nil || s.accounts == nil || s.payments == nil || s.accounts.pool != s.pool || s.payments.pool != s.pool ||
		s.payments.accounts != s.accounts || mediaNil(s.journal) || mediaNil(s.accounts.journal) || mediaNil(s.payments.journal) ||
		!mediaEnvironment.MatchString(r.store.options.Environment) || s.options.ProviderAccountID == "" {
		return media.ErrUnavailable
	}
	return nil
}

func (r *MediaRepository) List(ctx context.Context, session identity.Session, filter media.Filter) (media.Page, error) {
	if !canonicalID(filter.BatchID) {
		return media.Page{}, media.ErrValidation
	}
	page, err := r.read(ctx, session, "", filter, false)
	out := media.Page{Recordings: []media.Recording{}, NextCursor: page.NextCursor, ServerNow: page.ServerNow}
	for _, item := range page.Recordings {
		out.Recordings = append(out.Recordings, item.Recording)
	}
	return out, err
}

func (r *MediaRepository) Get(ctx context.Context, session identity.Session, id string) (media.Recording, error) {
	if !canonicalID(id) {
		return media.Recording{}, media.ErrValidation
	}
	page, err := r.read(ctx, session, id, media.Filter{Limit: 1}, false)
	if err != nil {
		return media.Recording{}, err
	}
	if len(page.Recordings) != 1 {
		return media.Recording{}, media.ErrNotFound
	}
	return page.Recordings[0].Recording, nil
}

func (r *MediaRepository) StaffList(ctx context.Context, session identity.Session, filter media.Filter) (media.StaffPage, error) {
	return r.read(ctx, session, "", filter, true)
}

func (r *MediaRepository) StaffGet(ctx context.Context, session identity.Session, id string) (media.StaffRecording, error) {
	if !canonicalID(id) {
		return media.StaffRecording{}, media.ErrValidation
	}
	page, err := r.read(ctx, session, id, media.Filter{Limit: 1}, true)
	if err != nil {
		return media.StaffRecording{}, err
	}
	if len(page.Recordings) != 1 {
		return media.StaffRecording{}, media.ErrNotFound
	}
	return page.Recordings[0], nil
}

type mediaMetadataRow struct {
	id, class, batch, source, change    string
	revision, classRevision, visibility uint64
	visible, removed                    bool
}

type mediaMetadataScope struct{ expires *time.Time }

const mediaMetadataColumns = `r.id,r.class_id,r.class_revision,r.batch_id,r.revision,r.visibility_revision,r.visible,r.removed,r.source_operation_id,r.change_operation_id`

func scanMediaMetadata(row pgx.Row) (mediaMetadataRow, error) {
	var v mediaMetadataRow
	err := row.Scan(&v.id, &v.class, &v.classRevision, &v.batch, &v.revision, &v.visibility, &v.visible, &v.removed, &v.source, &v.change)
	return v, err
}

func (r *MediaRepository) read(ctx context.Context, session identity.Session, id string, filter media.Filter, staff bool) (media.StaffPage, error) {
	empty := media.StaffPage{Recordings: []media.StaffRecording{}}
	if filter.Limit < 1 || filter.Limit > media.MaximumPageSize || filter.BatchID != "" && !canonicalID(filter.BatchID) ||
		filter.ClassID != "" && !canonicalID(filter.ClassID) || filter.Cursor != "" && !canonicalID(filter.Cursor) {
		return empty, media.ErrValidation
	}
	if err := r.input(ctx, session); err != nil {
		return empty, err
	}
	s := r.store.live
	proof, err := s.captureLiveViewProof(ctx)
	if err != nil {
		return empty, mediaError(err)
	}
	ctx = withLiveAuthorityAnchors(ctx, session.Account.ID)
	out, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (media.StaffPage, error) {
		out := media.StaffPage{Recordings: []media.StaffRecording{}}
		if err := s.checkLiveViewProof(ctx, tx, proof); err != nil {
			return out, err
		}
		actor, authority, err := s.browserActor(ctx, tx, session)
		if err != nil {
			return out, err
		}
		if staff && actor.Role != "admin" && actor.Role != "super_admin" && actor.Role != "instructor" {
			return out, identity.ErrForbidden
		}
		batches := map[string]bool{}
		if filter.BatchID != "" {
			batches[filter.BatchID] = true
			if _, err = r.scope(ctx, tx, session, actor, filter.BatchID, staff, proof.Learning); err != nil {
				return out, err
			}
		}
		rows, err := r.candidates(ctx, tx, session, actor, id, filter, staff)
		if err != nil {
			return out, err
		}
		keys := []string{}
		for _, row := range rows {
			keys = append(keys, "media_batch:"+row.batch, "media_recording:"+row.id)
			batches[row.batch] = true
		}
		if err = scheduleLocks(ctx, tx, keys...); err != nil {
			return out, err
		}
		for _, row := range rows {
			locked, err := scanMediaMetadata(tx.QueryRow(ctx, "SELECT "+mediaMetadataColumns+" FROM app.media_recordings r WHERE r.id=$1 FOR SHARE", row.id))
			if err != nil || locked != row {
				return out, media.ErrRecovery
			}
			if _, err = r.scope(ctx, tx, session, actor, row.batch, staff, proof.Learning); err != nil {
				return out, err
			}
			if len(out.Recordings) == filter.Limit {
				last := out.Recordings[len(out.Recordings)-1].ID
				out.NextCursor = &last
				break
			}
			item, err := r.project(ctx, tx, row)
			if err != nil {
				return out, err
			}
			out.Recordings = append(out.Recordings, item)
		}
		batchIDs := make([]string, 0, len(batches))
		for batch := range batches {
			batchIDs = append(batchIDs, batch)
		}
		sort.Strings(batchIDs)
		access := map[string]mediaMetadataScope{}
		for _, batch := range batchIDs {
			access[batch], err = r.scope(ctx, tx, session, actor, batch, staff, proof.Learning)
			if err != nil {
				return out, err
			}
		}
		current, fresh, err := s.browserActor(ctx, tx, session)
		if err != nil {
			return out, err
		}
		if fresh != authority || current.Role != actor.Role || current.Revision != actor.Revision {
			return out, identity.ErrForbidden
		}
		currentSession, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1", session.ID))
		if err != nil || pending || currentSession.Rotating || currentSession.Account.ID != session.Account.ID ||
			currentSession.Generation != session.Generation || currentSession.AccessHash != session.AccessHash ||
			currentSession.Key.Issuer != authority.Issuer || currentSession.Key.Subject != authority.Subject || currentSession.PasswordResetBaseline != authority.PasswordReset {
			return out, identity.ErrSessionStale
		}
		out.ServerNow, err = scheduleClock(ctx, tx)
		if err != nil {
			return out, err
		}
		if !liveSession(currentSession, out.ServerNow) {
			return out, identity.ErrSessionStale
		}
		for _, scope := range access {
			if scope.expires != nil && !scope.expires.After(out.ServerNow) {
				return out, identity.ErrForbidden
			}
		}
		for i := range out.Recordings {
			item := &out.Recordings[i]
			item.ServerNow = out.ServerNow
			if !staff {
				item.ExpiresAt = access[item.BatchID].expires
			}
		}
		return out, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return empty, ctx.Err()
		}
		return empty, mediaError(err)
	}
	return out, nil
}

func (r *MediaRepository) scope(ctx context.Context, tx pgx.Tx, session identity.Session, actor models.Account, batch string, staff bool, proof learningProof) (mediaMetadataScope, error) {
	if !staff {
		access, err := r.store.live.learningAt(ctx, tx, session, batch, true, proof)
		return mediaMetadataScope{expires: &access.ExpiresAt}, err
	}
	var scope mediaMetadataScope
	course, err := scheduleCatalogue(ctx, tx, batch)
	if err == nil && actor.Role == "instructor" {
		err = discussionAssignment(ctx, tx, actor.ID, course, batch)
		if err == nil {
			var unlimited bool
			err = tx.QueryRow(ctx, `SELECT coalesce(bool_or(i.expires_at IS NULL),false),max(i.expires_at)
 FROM app.instructor_assignments i JOIN app.security_operations o ON o.id=i.operation_id AND o.state='confirmed' AND o.kind='catalogue_assignment_create'
 JOIN app.accounts g ON g.id=i.grantor_id AND g.role='super_admin' AND NOT g.blocked AND g.security_pending IS NULL
 WHERE i.account_id=$1 AND i.course_id=$2 AND i.batch_id=$3 AND i.revoked_at IS NULL AND i.starts_at<=clock_timestamp()
 AND (i.expires_at IS NULL OR i.expires_at>clock_timestamp())`, actor.ID, course, batch).Scan(&unlimited, &scope.expires)
			if err == nil && !unlimited && scope.expires == nil {
				err = identity.ErrForbidden
			}
			if unlimited {
				scope.expires = nil
			}
		}
	}
	return scope, err
}

func (r *MediaRepository) candidates(ctx context.Context, tx pgx.Tx, session identity.Session, actor models.Account, id string, filter media.Filter, staff bool) ([]mediaMetadataRow, error) {
	rows, err := tx.Query(ctx, `SELECT `+mediaMetadataColumns+`
 FROM app.media_recordings r JOIN app.batches b ON b.id=r.batch_id
 WHERE r.environment=$1 AND ($2='' OR r.id=nullif($2,'')::uuid) AND ($3='' OR r.batch_id=nullif($3,'')::uuid)
 AND ($4='' OR r.class_id=nullif($4,'')::uuid) AND ($5='' OR r.id>nullif($5,'')::uuid)
 AND ($6 OR (r.visible AND NOT r.removed))
 AND (NOT $7 OR EXISTS(SELECT 1 FROM app.instructor_assignments a WHERE a.account_id=$8 AND a.batch_id=r.batch_id
 AND a.course_id=b.course_id AND a.revoked_at IS NULL AND a.starts_at<=clock_timestamp() AND (a.expires_at IS NULL OR a.expires_at>clock_timestamp())))
 ORDER BY r.id LIMIT $9`, r.store.options.Environment, id, filter.BatchID, filter.ClassID, filter.Cursor, staff, staff && actor.Role == "instructor", session.Account.ID, filter.Limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []mediaMetadataRow{}
	for rows.Next() {
		v, err := scanMediaMetadata(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (r *MediaRepository) project(ctx context.Context, tx pgx.Tx, row mediaMetadataRow) (media.StaffRecording, error) {
	if row.revision != 1 || row.visibility != 1 || row.visible || row.removed || row.change != row.source {
		if r.publications != nil {
			return r.projectPublication(ctx, tx, row)
		}
		return media.StaffRecording{}, media.ErrUnavailable
	}
	rows, err := tx.Query(ctx, `SELECT s.id,s.environment,s.source_key,s.source_generation,s.size_bytes,s.body,s.body_sha256
 FROM app.media_sources s WHERE s.recording_id=$1 ORDER BY s.id LIMIT 257`, row.id)
	if err != nil {
		return media.StaffRecording{}, err
	}
	var sources []mediaSourceBody
	storedBytes := 0
	for rows.Next() {
		var sourceID, environment, key string
		var generation uint64
		var size int64
		var raw, hash []byte
		var source mediaSourceBody
		if err = rows.Scan(&sourceID, &environment, &key, &generation, &size, &raw, &hash); err != nil {
			break
		}
		storedBytes += len(raw)
		if len(sources) >= media.MaximumParts || storedBytes > mediaBodyLimit || json.Unmarshal(raw, &source) != nil || !bytes.Equal(raw, scheduleJSON(source)) || !bytes.Equal(hash, hashBytes(raw)) ||
			sourceID != mediaKey("source", source.Object.SourceKey, source.Object.Generation) || environment != source.Object.Environment || key != source.Object.SourceKey ||
			generation != source.Object.Generation || size != source.Object.Size {
			err = media.ErrRecovery
			break
		}
		sources = append(sources, source)
	}
	rows.Close()
	if err == nil {
		err = rows.Err()
	}
	if err != nil || len(sources) == 0 {
		return media.StaffRecording{}, media.ErrRecovery
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return media.StaffRecording{}, err
	}
	title := ""
	for _, source := range sources {
		current, err := r.originalSource(ctx, tx, row, source, now)
		if err != nil {
			return media.StaffRecording{}, err
		}
		if title != "" && title != current {
			return media.StaffRecording{}, media.ErrRecovery
		}
		title = current
	}
	blocker := "verified_delivery_unavailable"
	return media.StaffRecording{Recording: media.Recording{ID: row.id, ClassID: row.class, BatchID: row.batch, Revision: row.revision,
		Title: title, State: media.Discovered, Parts: []media.Part{}, OperationID: &row.source,
		AllowedActions: media.Actions{SetVisibility: r.publications != nil, Remove: r.publications != nil}},
		SourceStatus: "original_inventory_confirmed", RecoveryStatus: "held", BlockerCode: &blocker}, nil
}

func (r *MediaRepository) originalSource(ctx context.Context, tx pgx.Tx, row mediaMetadataRow, source mediaSourceBody, now time.Time) (string, error) {
	discovery, err := mediaRequestAt(ctx, tx, source.DiscoveryTaskID)
	if err != nil || discovery.Work.Discovery == nil || discovery.Work.ClassID != row.class || discovery.Work.ClassRevision != row.classRevision || discovery.Work.BatchID != row.batch {
		return "", media.ErrRecovery
	}
	d := discovery.Work.Discovery
	if d.Environment != r.store.options.Environment || d.AccountID != r.store.live.options.ProviderAccountID {
		return "", media.ErrRecovery
	}
	if err = mediaMetadataPlanAt(ctx, tx, discovery); err != nil {
		return "", err
	}
	if err = r.store.discoveryPlanAt(ctx, tx, discovery.Plan, discovery.Work); err != nil {
		return "", err
	}
	result, err := mediaResultAt(ctx, tx, discovery, nil, "", now)
	if err != nil || result == nil || mediaDiscoverySelectableAt(ctx, tx, mediaState{Request: discovery, Work: discovery.Work, Result: result}) != nil {
		return "", media.ErrRecovery
	}
	begin, err := mediaRequestAt(ctx, tx, mediaTransferTask(discovery.Work, source.Object))
	if err != nil {
		return "", err
	}
	expected, err := mediaTransferRequest(discovery, *result, source.Object, begin.Work.CheckedAt)
	if err != nil || expected.Plan != begin.Plan || !bytes.Equal(expected.Raw, begin.Raw) || begin.Work.Transfer == nil ||
		begin.Work.Transfer.RecordingID != row.id || begin.Work.Transfer.File != source.File {
		return "", media.ErrRecovery
	}
	if err = mediaMetadataPlanAt(ctx, tx, begin); err != nil {
		return "", err
	}
	if err = mediaSourceProjectionAt(ctx, tx, begin); err != nil {
		return "", err
	}
	events, err := r.store.live.liveEventRecords(ctx, tx, "")
	if err != nil {
		return "", err
	}
	for _, event := range events {
		if event.Event.ReceiptID != discovery.Plan.EventReceiptID {
			continue
		}
		original, err := r.store.live.liveEventSchedule(ctx, tx, event)
		if err != nil || event.ClassID != row.class || event.ClassRevision != row.classRevision || event.Event.Event != "recording.completed" ||
			original.Mutation.BatchID != row.batch || original.Mutation.Work.Authority != discovery.Work.Authority ||
			event.Event.AccountID != d.AccountID || event.Event.OwnerID != d.OwnerID || event.Event.MeetingID != d.MeetingID || event.Event.OccurrenceID != d.OccurrenceID {
			return "", media.ErrRecovery
		}
		return original.Mutation.Work.Proposal.Title, nil
	}
	return "", media.ErrRecovery
}

func mediaMetadataPlanAt(ctx context.Context, tx pgx.Tx, request mediaRequest) error {
	if request.Context != nil {
		return mediaPrivatePlanAt(ctx, tx, request)
	}
	op, authority, err := scheduleOperation(ctx, tx, request.Work.OperationID, "media_plan", "media_task", request.Work.TaskID, request.Plan)
	if err != nil || op.State != "confirmed" || authority != request.Work.Authority || scheduleApplied(op, request.Plan) != nil {
		return media.ErrRecovery
	}
	return nil
}

func (r *MediaRepository) projectPublication(ctx context.Context, tx pgx.Tx, row mediaMetadataRow) (media.StaffRecording, error) {
	body, _, err := mediaPublicationAt(ctx, tx, row.change)
	if err != nil || body.RecordingID != row.id {
		return media.StaffRecording{}, media.ErrRecovery
	}
	out := media.StaffRecording{Recording: media.Recording{ID: row.id, ClassID: row.class, BatchID: row.batch, Revision: row.revision,
		Title: body.Title, Visible: row.visible, State: media.Ready, Parts: []media.Part{}, OperationID: &row.change,
		AllowedActions: media.Actions{Play: row.visible && !row.removed, SetVisibility: !row.removed, Remove: !row.removed}},
		SourceStatus: "verified", RecoveryStatus: "confirmed"}
	if row.removed {
		out.State = media.Removed
	}
	var count int
	if err := tx.QueryRow(ctx, "SELECT count(*) FROM app.media_recording_parts WHERE recording_id=$1", row.id).Scan(&count); err != nil || count != len(body.Parts) {
		return media.StaffRecording{}, media.ErrRecovery
	}
	var duration float64
	for _, p := range body.Parts {
		current, err := mediaPlaybackResourceAt(ctx, tx, row.id, p.After.PartID)
		var sequence int
		if err == nil {
			err = tx.QueryRow(ctx, "SELECT sequence FROM app.media_recording_parts WHERE id=$1", p.After.PartID).Scan(&sequence)
		}
		if err != nil || current != p.After || current.BatchID != row.batch || current.Revision != row.revision || current.VisibilityRevision != row.visibility ||
			current.Visible != row.visible || current.Removed != row.removed || current.Environment != r.store.options.Environment || sequence != p.Sequence {
			return media.StaffRecording{}, media.ErrRecovery
		}
		part := media.Part{ID: current.PartID, Sequence: p.Sequence, Generation: current.StreamGeneration, State: out.State,
			AllowedActions: media.PartActions{Play: out.AllowedActions.Play}}
		if row.visible {
			part.DurationSeconds = p.Publication.PostProbe.DurationSeconds
			duration += *part.DurationSeconds
			if out.AvailableAt == nil || p.Publication.PublishedAt.After(*out.AvailableAt) {
				at := p.Publication.PublishedAt
				out.AvailableAt = &at
			}
		}
		out.Parts = append(out.Parts, part)
	}
	if row.visible {
		out.DurationSeconds = &duration
	}
	return out, nil
}

func (r *MediaRepository) Change(ctx context.Context, session identity.Session, id, key string, request media.ChangeRequest) (live.Operation, error) {
	if !canonicalID(key) || media.ValidateChange(id, request) != nil {
		return live.Operation{}, media.ErrValidation
	}
	if err := r.input(ctx, session); err != nil {
		return live.Operation{}, err
	}
	if r.publications != nil {
		return r.publications.Change(ctx, session, id, key, request)
	}
	return live.Operation{}, media.ErrUnavailable
}

func (r *MediaRepository) Operation(ctx context.Context, session identity.Session, id string) (live.Operation, error) {
	if !canonicalID(id) {
		return live.Operation{}, media.ErrValidation
	}
	if err := r.input(ctx, session); err != nil {
		return live.Operation{}, err
	}
	if r.publications != nil {
		op, err := r.store.live.Operation(ctx, session, id)
		if err != nil {
			return live.Operation{}, err
		}
		if (op.Kind != media.OperationVisibility && op.Kind != media.OperationRemove) || op.ResourceKind == nil || *op.ResourceKind != media.OperationResource {
			return live.Operation{}, media.ErrNotFound
		}
		return op, nil
	}
	return live.Operation{}, media.ErrUnavailable
}
