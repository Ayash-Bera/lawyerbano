package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
)

type MediaAssetReader interface {
	ReadAsset(context.Context, string) (media.StreamAsset, error)
}

type MediaPublications struct {
	store  *MediaStore
	assets MediaAssetReader
}

func NewMediaPublications(store *MediaStore, assets MediaAssetReader) *MediaPublications {
	return &MediaPublications{store: store, assets: assets}
}

type mediaPublicationPart struct {
	Sequence      int
	Before, After MediaPlaybackResource
	Publication   media.PlaybackPublication
}

type mediaPublicationBody struct {
	Version                  int
	OperationID, RecordingID string
	Epoch                    uint64
	Title                    string
	Change                   media.ChangeRequest
	Parts                    []mediaPublicationPart
}

type mediaPreparedPublication struct {
	owner *MediaPublications
	proof liveProof
	body  mediaPublicationBody
	part  mediaPublicationPart
}

func (p *mediaPreparedPublication) SourceReference() media.SourceVerificationReference {
	return p.part.Publication.Source
}

func (p *mediaPreparedPublication) ReadPublicationAt(ctx context.Context, tx pgx.Tx) (MediaPlaybackPublicationRead, error) {
	if err := p.owner.store.live.checkProof(ctx, tx, p.proof); err != nil {
		return MediaPlaybackPublicationRead{}, err
	}
	body, op, err := mediaPublicationAt(ctx, tx, p.body.OperationID)
	if err != nil || !reflect.DeepEqual(body, p.body) {
		return MediaPlaybackPublicationRead{}, media.ErrRecovery
	}
	current, err := mediaPlaybackResourceAt(ctx, tx, p.body.RecordingID, p.part.After.PartID)
	if err != nil || current != p.part.After {
		return MediaPlaybackPublicationRead{}, media.ErrConflict
	}
	now, err := scheduleClock(ctx, tx)
	publication := p.part.Publication
	publication.Confirmed = true
	publication.ResultSHA256 = hex.EncodeToString(hashBytes(liveReceipt(op)))
	return MediaPlaybackPublicationRead{Publication: publication, Current: current, Epoch: body.Epoch, CheckedAt: now}, err
}

func (s *MediaPublications) PreparePlaybackPublication(ctx context.Context, recording, part string) (MediaPlaybackPublicationPrepared, error) {
	if s == nil || s.store == nil || !s.store.available() {
		return nil, media.ErrUnavailable
	}
	if !canonicalID(recording) || !canonicalID(part) {
		return nil, media.ErrValidation
	}
	proof, err := s.store.live.proof(ctx, "", "")
	if err != nil {
		return nil, err
	}
	return withTx(ctx, s.store.live.pool, func(ctx context.Context, tx pgx.Tx) (MediaPlaybackPublicationPrepared, error) {
		if err := s.store.live.checkProof(ctx, tx, proof); err != nil {
			return nil, err
		}
		current, err := mediaPlaybackResourceAt(ctx, tx, recording, part)
		if err != nil {
			return nil, err
		}
		if !current.Visible || current.Removed {
			return nil, media.ErrNotFound
		}
		body, _, err := mediaPublicationAt(ctx, tx, current.RecordingChangeID)
		if err != nil || body.Epoch != uint64(proof.History.Epoch) {
			return nil, media.ErrRecovery
		}
		for _, p := range body.Parts {
			if p.After == current {
				return &mediaPreparedPublication{owner: s, proof: proof, body: body, part: p}, nil
			}
		}
		return nil, media.ErrRecovery
	})
}

func mediaPublicationAt(ctx context.Context, tx pgx.Tx, id string) (mediaPublicationBody, liveOperation, error) {
	var body mediaPublicationBody
	var recording string
	var epoch uint64
	var raw, hash []byte
	err := tx.QueryRow(ctx, "SELECT recording_id,epoch,body,body_sha256 FROM app.media_publications WHERE operation_id=$1", id).Scan(&recording, &epoch, &raw, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return body, liveOperation{}, media.ErrNotReady
	}
	if err != nil {
		return body, liveOperation{}, err
	}
	if len(raw) > 64<<10 || !bytes.Equal(hash, hashBytes(raw)) || json.Unmarshal(raw, &body) != nil || !bytes.Equal(raw, scheduleJSON(body)) ||
		body.OperationID != id || body.RecordingID != recording || body.Epoch != epoch || validateMediaPublicationBody(body) != nil {
		return body, liveOperation{}, media.ErrRecovery
	}
	kind, err := media.OperationKind(body.Change.Action)
	if err != nil {
		return body, liveOperation{}, media.ErrRecovery
	}
	op, _, err := scheduleOperation(ctx, tx, id, kind, "recording", recording, body)
	if err != nil || op.Epoch != int64(epoch) || op.State != "confirmed" || scheduleApplied(op, body) != nil {
		return body, op, media.ErrRecovery
	}
	return body, op, nil
}

func mediaPublicationOriginal(o liveOperation) (mediaPublicationBody, bool, error) {
	var body mediaPublicationBody
	var intent liveIntent
	var result liveResult
	if o.State != "confirmed" || (o.Kind != "media_visibility" && o.Kind != "media_remove") || o.ResourceKind != "recording" ||
		recovery.DecodeCanonical(o.Intent, &intent, 128<<10) != nil || recovery.DecodeCanonical(intent.Request, &body, 64<<10) != nil ||
		validateMediaPublicationBody(body) != nil || body.OperationID != o.ID || body.RecordingID != o.ResourceID || o.Epoch != int64(body.Epoch) ||
		recovery.DecodeCanonical(o.Result, &result, 128<<10) != nil || (result.Error == "") == (len(result.Data) == 0) {
		return body, false, identity.ErrRecoveryUnavailable
	}
	if _, err := operationAuthority(o); err != nil {
		return body, false, identity.ErrRecoveryUnavailable
	}
	kind, err := media.OperationKind(body.Change.Action)
	if err != nil || kind != o.Kind || result.Error != "" && result.Error != "operation_aborted" && liveCode(liveCodeError(result.Error)) != result.Error ||
		result.Error == "" && !bytes.Equal(result.Data, intent.Request) {
		return body, false, identity.ErrRecoveryUnavailable
	}
	return body, result.Error == "", nil
}

func mediaPublicationOriginalAt(ctx context.Context, tx pgx.Tx, o liveOperation) error {
	body, succeeded, err := mediaPublicationOriginal(o)
	if err != nil {
		return err
	}
	if !succeeded {
		var exists bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.media_publications WHERE operation_id=$1)", o.ID).Scan(&exists); err != nil || exists {
			return identity.ErrRecoveryUnavailable
		}
		return nil
	}
	retained, original, err := mediaPublicationAt(ctx, tx, o.ID)
	if err != nil || !reflect.DeepEqual(body, retained) || original.ActorID != o.ActorID || !bytes.Equal(original.Intent, o.Intent) || !bytes.Equal(original.Result, o.Result) {
		return identity.ErrRecoveryUnavailable
	}
	return nil
}

func validateMediaPublicationBody(body mediaPublicationBody) error {
	if body.Version != 1 || !canonicalID(body.OperationID) || !canonicalID(body.RecordingID) || body.Epoch == 0 ||
		!utf8.ValidString(body.Title) || len(body.Title) == 0 || len(body.Title) > 4096 || strings.TrimSpace(body.Title) != body.Title ||
		media.ValidateChange(body.RecordingID, body.Change) != nil || (body.Change.Action != "visibility" && body.Change.Action != "remove") ||
		len(body.Parts) == 0 || len(body.Parts) > media.MaximumParts {
		return media.ErrRecovery
	}
	seen := map[string]bool{}
	for i, p := range body.Parts {
		b, a := p.Before, p.After
		if seen[a.PartID] || p.Sequence != i+1 || b.RecordingID != body.RecordingID || !canonicalID(b.PartID) ||
			!canonicalID(b.BatchID) || b.BatchID != body.Parts[0].Before.BatchID || !mediaEnvironment.MatchString(b.Environment) ||
			!canonicalID(b.SourceID) || !canonicalID(b.PartChangeID) || !canonicalID(b.RecordingChangeID) || b.Removed ||
			b.Revision != body.Change.ExpectedRevision || b.Revision >= media.MaximumSafeRevision || b.VisibilityRevision == 0 || b.VisibilityRevision >= media.MaximumSafeRevision ||
			b.PartRevision == 0 || b.PartRevision >= media.MaximumSafeRevision || b.SourceGeneration == 0 || b.HoldRevision == 0 {
			return media.ErrRecovery
		}
		seen[a.PartID] = true
		want := b
		want.Revision++
		want.VisibilityRevision++
		want.RecordingChangeID = body.OperationID
		want.Visible = body.Change.Action == "visibility" && body.Change.Visible != nil && *body.Change.Visible
		want.Removed = body.Change.Action == "remove"
		if want.Visible {
			pub, binding := p.Publication, p.Publication.Input.ExpectedBinding
			if pub.OperationID != body.OperationID || pub.Confirmed || pub.ResultSHA256 != "" ||
				!canonicalID(pub.PreparationOperationID) || !canonicalID(pub.DecodeOperationID) ||
				!canonicalID(pub.Source.TaskID) || !canonicalID(pub.Source.WriteOperationID) || !mediaProbeHex(pub.Source.ResultSHA256) || !mediaProbeHex(pub.Source.WriteReceiptSHA256) ||
				pub.Source.ResultOperationID != b.VerificationID || !canonicalID(b.VerificationID) ||
				binding.Environment != b.Environment || binding.RecordingID != b.RecordingID || binding.PartID != b.PartID ||
				binding.SourceKey != b.SourceKey || binding.SourceGeneration != b.SourceGeneration || binding.Generation < b.StreamGeneration ||
				media.ValidatePostProbeAsset(pub.Input, pub.PostProbe, pub.ProbeConfirmedAt, pub.ReadStartedAt, pub.PublishedAt) != nil {
				return media.ErrRecovery
			}
			want.StreamGeneration = binding.Generation
			want.PartRevision++
		} else if !reflect.DeepEqual(p.Publication, media.PlaybackPublication{}) {
			return media.ErrRecovery
		}
		if a != want {
			return media.ErrRecovery
		}
	}
	return nil
}

// Current probes are authenticated before a fresh provider observation is recorded.
func (s *MediaPublications) Change(parent context.Context, session identity.Session, recording, key string, in media.ChangeRequest) (live.Operation, error) {
	if s == nil || s.store == nil || !s.store.available() || mediaNil(s.assets) {
		return live.Operation{}, media.ErrUnavailable
	}
	if parent == nil || !canonicalID(key) || media.ValidateChange(recording, in) != nil {
		return live.Operation{}, media.ErrValidation
	}
	if in.Action != "visibility" && in.Action != "remove" {
		return live.Operation{}, media.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	ctx = mediaPlaybackActorContext(ctx, session.Account.ID)
	kind, _ := media.OperationKind(in.Action)
	result := live.Operation{OperationID: key, Kind: kind, Status: "confirmed", ResourceID: &recording}
	resourceKind := "recording"
	result.ResourceKind = &resourceKind
	proof, err := s.store.live.proof(ctx, key, "")
	if err != nil {
		return live.Operation{}, err
	}
	learning, err := s.store.live.learningProof(ctx)
	if err != nil {
		return live.Operation{}, err
	}
	body := mediaPublicationBody{Version: 1, OperationID: key, RecordingID: recording, Epoch: uint64(proof.History.Epoch), Change: in}
	retained, replayed := false, false
	err = withTxErr(ctx, s.store.live.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.store.live.checkProof(ctx, tx, proof); err != nil {
			return err
		}
		if _, _, err := s.store.live.browserActor(ctx, tx, session, "super_admin"); err != nil {
			return err
		}
		op, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", key))
		if err == nil {
			var intent liveIntent
			var old mediaPublicationBody
			if json.Unmarshal(op.Intent, &intent) != nil || json.Unmarshal(intent.Request, &old) != nil || !bytes.Equal(intent.Request, scheduleJSON(old)) || validateMediaPublicationBody(old) != nil {
				return media.ErrRecovery
			}
			if old.OperationID != key || old.Epoch != body.Epoch || old.RecordingID != recording || !reflect.DeepEqual(old.Change, in) || op.ActorID != session.Account.ID || op.Kind != kind || op.ResourceID != recording || op.ResourceKind != "recording" {
				return media.ErrConflict
			}
			body, retained = old, true
			if op.State == "confirmed" {
				_, err = decodeLive(op)
				replayed = true
				return err
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		row, err := scanMediaMetadata(tx.QueryRow(ctx, "SELECT "+mediaMetadataColumns+" FROM app.media_recordings r WHERE r.id=$1", recording))
		if err != nil {
			return media.ErrNotFound
		}
		metadata, err := NewReleasedMediaRepository(s.store, s).project(ctx, tx, row)
		if err != nil {
			return fmt.Errorf("authenticate original recording metadata: %w", err)
		}
		body.Title = metadata.Title
		rows, err := tx.Query(ctx, "SELECT id FROM app.media_recording_parts WHERE recording_id=$1 ORDER BY sequence LIMIT 257", recording)
		if err != nil {
			return err
		}
		var ids []string
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				break
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err != nil {
			return err
		}
		if err = rows.Err(); err != nil {
			return err
		}
		if len(ids) == 0 || len(ids) > media.MaximumParts {
			return media.ErrNotReady
		}
		for i, id := range ids {
			before, err := mediaPlaybackResourceAt(ctx, tx, recording, id)
			if err != nil {
				return err
			}
			if before.Revision != in.ExpectedRevision || before.Removed || before.Environment != s.store.options.Environment {
				return media.ErrConflict
			}
			p := mediaPublicationPart{Sequence: i + 1, Before: before, After: before}
			p.After.Revision++
			p.After.VisibilityRevision++
			p.After.RecordingChangeID = key
			p.After.Visible = in.Action == "visibility" && in.Visible != nil && *in.Visible
			p.After.Removed = in.Action == "remove"
			if p.After.Visible {
				p.Publication, err = s.probePublicationAt(ctx, tx, before, learning, body.Epoch)
				if err != nil {
					return fmt.Errorf("authenticate probe publication: %w", err)
				}
				p.Publication.OperationID = key
				p.After.StreamGeneration = p.Publication.Input.ExpectedBinding.Generation
				p.After.PartRevision++
			}
			body.Parts = append(body.Parts, p)
		}
		return nil
	})
	if err != nil || replayed {
		return result, err
	}
	for i := range body.Parts {
		p := &body.Parts[i]
		if retained || !p.After.Visible {
			continue
		}
		p.Publication.ReadStartedAt = time.Now().UTC()
		p.Publication.PostProbe, err = s.assets.ReadAsset(ctx, p.Publication.Input.ExpectedUID)
		if err != nil {
			return live.Operation{}, err
		}
		p.Publication.PublishedAt = time.Now().UTC()
		if media.ValidatePostProbeAsset(p.Publication.Input, p.Publication.PostProbe, p.Publication.ProbeConfirmedAt, p.Publication.ReadStartedAt, p.Publication.PublishedAt) != nil {
			return live.Operation{}, media.ErrNotReady
		}
	}
	if len(scheduleJSON(body)) > 64<<10 {
		return live.Operation{}, media.ErrCapacity
	}
	if err = validateMediaPublicationBody(body); err != nil {
		return live.Operation{}, err
	}
	auth := func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
		_, a, err := s.store.live.browserActor(ctx, tx, session, "super_admin")
		if err != nil {
			return a, err
		}
		for _, p := range body.Parts {
			current, err := mediaPlaybackResourceAt(ctx, tx, recording, p.Before.PartID)
			if err != nil {
				return a, err
			}
			if current != p.Before && current != p.After {
				return a, media.ErrConflict
			}
		}
		return a, nil
	}
	_, err = s.store.live.critical(ctx, liveCommand{ID: key, Kind: kind, ActorID: session.Account.ID, ResourceKind: "recording", ResourceID: recording, Payload: body}, auth, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		first := body.Parts[0].After
		if _, err := tx.Exec(ctx, "UPDATE app.media_recordings SET revision=$2,visibility_revision=$3,visible=$4,removed=$5,change_operation_id=$6 WHERE id=$1", recording, first.Revision, first.VisibilityRevision, first.Visible, first.Removed, key); err != nil {
			return nil, err
		}
		for _, p := range body.Parts {
			if p.After.Visible {
				// The source-change reference remains bound to the original transfer.
				if _, err := tx.Exec(ctx, "UPDATE app.media_recording_parts SET revision=$2,stream_generation=$3 WHERE id=$1", p.After.PartID, p.After.PartRevision, p.After.StreamGeneration); err != nil {
					return nil, err
				}
			}
		}
		raw := scheduleJSON(body)
		_, err := tx.Exec(ctx, "INSERT INTO app.media_publications(operation_id,recording_id,epoch,body,body_sha256) VALUES($1,$2,$3,$4,$5)", key, recording, body.Epoch, raw, hashBytes(raw))
		return body, err
	})
	return result, err
}

func (s *MediaPublications) probePublicationAt(ctx context.Context, tx pgx.Tx, current MediaPlaybackResource, learning learningProof, epoch uint64) (media.PlaybackPublication, error) {
	var out media.PlaybackPublication
	previous := current
	for depth := 0; depth < 500; depth++ {
		body, _, err := mediaPublicationAt(ctx, tx, previous.RecordingChangeID)
		if errors.Is(err, media.ErrNotReady) {
			break
		}
		if err != nil || body.Epoch != epoch {
			return out, media.ErrRecovery
		}
		found := false
		for _, part := range body.Parts {
			if part.After != previous {
				continue
			}
			found = true
			if part.After.Visible {
				out = part.Publication
				state, err := s.store.mediaStateAt(ctx, tx, out.Source.TaskID, "", learning)
				if err != nil {
					return out, err
				}
				source, err := mediaVerifiedSourceAt(ctx, tx, state, out.Source, int64(epoch))
				binding := out.Input.ExpectedBinding
				if err != nil || source.Object.SHA256 != binding.SourceSHA256 || source.HoldRevision != current.HoldRevision ||
					binding.Environment != current.Environment || binding.RecordingID != current.RecordingID || binding.PartID != current.PartID ||
					binding.SourceKey != current.SourceKey || binding.SourceGeneration != current.SourceGeneration || binding.Generation != current.StreamGeneration ||
					out.Source.ResultOperationID != current.VerificationID {
					return out, media.ErrRecovery
				}
				return out, nil
			}
			previous = part.Before
			break
		}
		if !found || depth == 499 {
			return out, media.ErrRecovery
		}
	}
	var task string
	err := tx.QueryRow(ctx, `SELECT w.task_id FROM app.media_assets a JOIN app.media_work_results w ON w.operation_id=a.probe_operation_id
 WHERE a.part_id=$1 AND a.source_generation=$2 ORDER BY a.generation DESC LIMIT 1`, current.PartID, current.SourceGeneration).Scan(&task)
	if err != nil {
		return out, media.ErrNotReady
	}
	state, err := s.store.mediaStateReadAt(ctx, tx, task, "", learning, true)
	if err != nil {
		return out, fmt.Errorf("load probe state: %w", err)
	}
	if state.Result == nil || state.Result.Probe == nil || state.Work.Probe == nil {
		return out, media.ErrNotReady
	}
	resolved, err := s.store.mediaProbeResolvedAt(ctx, tx, state, "")
	if err != nil || resolved.RetainedDecode == nil || resolved.RetainedDecode.Receipt == nil {
		return out, fmt.Errorf("resolve retained decode: %w", errors.Join(media.ErrRecovery, err))
	}
	p := state.Work.Probe
	if p.Input.Binding.RecordingID != current.RecordingID || p.Input.Binding.PartID != current.PartID || p.Input.Binding.SourceGeneration != current.SourceGeneration || p.Input.Binding.Environment != current.Environment || p.Input.AccountID != s.store.options.StreamAccountID {
		return out, media.ErrRecovery
	}
	out.PreparationOperationID = resolved.Preparation.OperationID
	out.DecodeOperationID = resolved.RetainedDecode.Receipt.OperationID
	out.Input = media.PublicationInput{Asset: p.Asset, ExpectedBinding: p.Input.Binding, ExpectedAccountID: p.Input.AccountID, ExpectedUID: p.Input.UID, ExpectedMarker: p.Asset.Marker, SourceDurationMillis: p.Input.SourceDurationMillis, Evidence: *state.Result.Probe, Visible: true}
	if err = tx.QueryRow(ctx, "SELECT confirmed_at FROM app.live_operations WHERE id=$1 AND state='confirmed'", state.Request.Plan.ResultID).Scan(&out.ProbeConfirmedAt); err != nil {
		return out, media.ErrRecovery
	}
	if media.ValidatePublication(out.Input, out.ProbeConfirmedAt) != nil {
		return out, media.ErrNotReady
	}
	var verificationTask string
	if err = tx.QueryRow(ctx, "SELECT task_id FROM app.media_work_results WHERE operation_id=$1", current.VerificationID).Scan(&verificationTask); err != nil {
		return out, media.ErrRecovery
	}
	verified, err := s.store.mediaStateAt(ctx, tx, verificationTask, "", learning)
	if err != nil || verified.Work.Verification == nil {
		return out, fmt.Errorf("load verified source: %w", errors.Join(media.ErrRecovery, err))
	}
	chain, err := mediaChainAt(ctx, tx, verificationTask)
	if err != nil {
		return out, err
	}
	for _, r := range chain {
		if r.Work.Transfer != nil && r.Work.Transfer.Step == media.TransferBegin {
			v := verified.Work.Verification
			write := media.SourceWriteReceipt{Intent: media.UploadIntent{Version: 1, Object: r.Work.Transfer.Object, DispatchID: r.Work.MutationOperationID}, Receipt: v.Object}
			out.Source = media.SourceVerificationReference{TaskID: verificationTask, ResultOperationID: verified.Request.Plan.ResultID, ResultSHA256: hex.EncodeToString(hashBytes(verified.Request.ResultBody)), WriteOperationID: r.Work.MutationOperationID, WriteReceiptSHA256: mediaDigest(write)}
		}
	}
	source, err := mediaVerifiedSourceAt(ctx, tx, verified, out.Source, int64(epoch))
	if err != nil || source.Object.SHA256 != p.Input.Binding.SourceSHA256 || source.HoldRevision != current.HoldRevision {
		return out, fmt.Errorf("bind verified source: %w", errors.Join(media.ErrRecovery, err))
	}
	return out, nil
}
