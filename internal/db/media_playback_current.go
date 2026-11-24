package db

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/jackc/pgx/v5"
)

type mediaVerifiedSourceTransaction interface {
	WithVerifiedSourceRead(context.Context, media.SourceVerificationReference, func(context.Context, pgx.Tx, media.SourceVerifiedReader) error) error
}

// Preparation verifies external journals before entry; ReadPublicationAt uses only
// the borrowed transaction to authenticate original receipts and current revisions.
type MediaPlaybackPublicationReader interface {
	PreparePlaybackPublication(context.Context, string, string) (MediaPlaybackPublicationPrepared, error)
}

type MediaPlaybackPublicationPrepared interface {
	SourceReference() media.SourceVerificationReference
	ReadPublicationAt(context.Context, pgx.Tx) (MediaPlaybackPublicationRead, error)
}

type MediaPlaybackPublicationRead struct {
	Publication media.PlaybackPublication
	Current     MediaPlaybackResource
	Epoch       uint64
	Held        bool
	CheckedAt   time.Time
}

type MediaPlaybackResource struct {
	RecordingID, PartID, BatchID, Environment                 string
	RecordingChangeID, PartChangeID, SourceID, VerificationID string
	SourceKey                                                 string
	Revision, VisibilityRevision, PartRevision                uint64
	SourceGeneration, StreamGeneration, HoldRevision          uint64
	Visible, Removed                                          bool
}

type MediaPlaybackReadStore struct {
	store        *MediaStore
	publications MediaPlaybackPublicationReader
	options      MediaReadOptions
}

func NewMediaPlaybackReadStore(store *MediaStore, publications MediaPlaybackPublicationReader, options MediaReadOptions) *MediaPlaybackReadStore {
	return &MediaPlaybackReadStore{store: store, publications: publications, options: options}
}

var _ media.PlaybackReadStore = (*MediaPlaybackReadStore)(nil)

func (s *MediaPlaybackReadStore) WithPlaybackRead(ctx context.Context, session identity.Session, recording, part string, read func(media.PlaybackReadTx) error) error {
	if ctx == nil || read == nil || !canonicalID(recording) || !canonicalID(part) {
		return media.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || !s.options.Available || mediaNil(s.publications) {
		return media.ErrUnavailable
	}
	if err := NewMediaRepository(s.store, s.options).input(ctx, session); err != nil {
		return err
	}
	// Only this exact store may supply the source transaction, never another pool.
	source, ok := any(s.store).(mediaVerifiedSourceTransaction)
	if !ok {
		return media.ErrUnavailable
	}
	prepared, err := s.publications.PreparePlaybackPublication(ctx, recording, part)
	if err != nil {
		return mediaError(err)
	}
	if mediaNil(prepared) {
		return media.ErrUnavailable
	}
	ref := prepared.SourceReference()
	if !canonicalID(ref.TaskID) || !canonicalID(ref.ResultOperationID) || !canonicalID(ref.WriteOperationID) ||
		!mediaProbeHex(ref.ResultSHA256) || !mediaProbeHex(ref.WriteReceiptSHA256) {
		return media.ErrRecovery
	}
	proof, err := s.store.live.learningProof(ctx)
	if err != nil {
		return mediaError(err)
	}
	ctx = mediaPlaybackActorContext(ctx, session.Account.ID)
	var current *mediaPlaybackTransaction
	err = mediaPlaybackSourceTransaction(ctx, source, ref, func(bound context.Context, tx pgx.Tx, reader media.SourceVerifiedReader) error {
		current = &mediaPlaybackTransaction{ctx: bound, tx: tx, source: reader, store: s.store, session: session,
			recording: recording, part: part, reference: ref, publication: prepared, proof: proof}
		defer current.close()
		if err := read(current); err != nil {
			return err
		}
		_, err := current.ReadPlayback(bound)
		return err
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return mediaError(err)
	}
	now := time.Now()
	if current == nil || current.checkedAt.IsZero() || now.Before(current.checkedAt) || !now.Before(current.validUntil) {
		return media.ErrPlayback
	}
	return nil
}

func mediaPlaybackActorContext(ctx context.Context, actor string) context.Context {
	anchors := []string{actor}
	if original, ok := ctx.Value(liveAuthorityAnchorKey{}).(liveAuthorityAnchorPlan); ok {
		anchors = append(anchors, original.ids...)
	}
	return withLiveAuthorityAnchors(ctx, anchors...)
}

func mediaPlaybackSourceTransaction(ctx context.Context, source mediaVerifiedSourceTransaction, ref media.SourceVerificationReference,
	read func(context.Context, pgx.Tx, media.SourceVerifiedReader) error) error {
	if ctx == nil || mediaNil(source) || read == nil {
		return media.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	calls := 0
	var rejected error
	var deadline time.Time
	err := source.WithVerifiedSourceRead(ctx, ref, func(bound context.Context, tx pgx.Tx, reader media.SourceVerifiedReader) error {
		calls++
		if calls != 1 || bound == nil || mediaNil(tx) || mediaNil(reader) {
			rejected = media.ErrRecovery
			return rejected
		}
		var finite bool
		deadline, finite = bound.Deadline()
		parentEnd, parentFinite := ctx.Deadline()
		if !finite || parentFinite && deadline.After(parentEnd) {
			rejected = media.ErrRecovery
			return rejected
		}
		if rejected = bound.Err(); rejected != nil {
			return rejected
		}
		borrowed, cancel := context.WithCancel(bound)
		defer cancel()
		rejected = read(borrowed, tx, reader)
		if rejected == nil {
			rejected = borrowed.Err()
		}
		return rejected
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if rejected != nil {
		return rejected
	}
	if err != nil {
		return err
	}
	if calls != 1 || !time.Now().Before(deadline) {
		return media.ErrRecovery
	}
	return nil
}

type mediaPlaybackTransaction struct {
	mu          sync.Mutex
	closed      bool
	ctx         context.Context
	tx          pgx.Tx
	source      media.SourceVerifiedReader
	store       *MediaStore
	session     identity.Session
	recording   string
	part        string
	reference   media.SourceVerificationReference
	publication MediaPlaybackPublicationPrepared
	proof       learningProof
	stable      string
	checkedAt   time.Time
	validUntil  time.Time
}

func (r *mediaPlaybackTransaction) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
}

func (r *mediaPlaybackTransaction) current(ctx context.Context) error {
	if ctx == nil {
		return media.ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.closed {
		return media.ErrUnavailable
	}
	return r.ctx.Err()
}

func (r *mediaPlaybackTransaction) ReadVerifiedSource(ctx context.Context, ref media.SourceVerificationReference) (media.VerifiedSourceProof, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.current(ctx); err != nil {
		return media.VerifiedSourceProof{}, err
	}
	if ref != r.reference {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	out, err := r.source.ReadVerifiedSource(r.ctx, ref)
	if current := r.current(ctx); current != nil {
		return media.VerifiedSourceProof{}, current
	}
	if err != nil {
		return media.VerifiedSourceProof{}, err
	}
	if out.Reference != ref {
		return media.VerifiedSourceProof{}, media.ErrRecovery
	}
	return out, nil
}

func (r *mediaPlaybackTransaction) ReadPlayback(ctx context.Context) (media.PlaybackSnapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.current(ctx); err != nil {
		return media.PlaybackSnapshot{}, err
	}
	out, until, err := r.readAt()
	if current := r.current(ctx); current != nil {
		return media.PlaybackSnapshot{}, current
	}
	if err != nil {
		return media.PlaybackSnapshot{}, err
	}
	stable := mediaPlaybackSnapshotHash(out)
	if r.stable != "" && stable != r.stable {
		return media.PlaybackSnapshot{}, media.ErrConflict
	}
	r.stable, r.checkedAt, r.validUntil = stable, out.CheckedAt, until
	return out, nil
}

func mediaPlaybackSnapshotHash(v media.PlaybackSnapshot) string {
	v.CheckedAt, v.Access.CheckedAt = time.Time{}, time.Time{}
	v.Session.RefreshCiphertext, v.Session.CSRFToken = nil, ""
	return mediaDigest(v)
}

func (r *mediaPlaybackTransaction) readAt() (media.PlaybackSnapshot, time.Time, error) {
	ctx, tx := r.ctx, r.tx
	empty := media.PlaybackSnapshot{}
	start, err := scheduleClock(ctx, tx)
	if err != nil {
		return empty, time.Time{}, err
	}
	publication, err := r.publication.ReadPublicationAt(ctx, tx)
	if err != nil {
		return empty, time.Time{}, err
	}
	if !publication.Publication.Confirmed {
		return empty, time.Time{}, media.ErrNotReady
	}
	resource, err := mediaPlaybackResourceAt(ctx, tx, r.recording, r.part)
	if err != nil {
		return empty, time.Time{}, err
	}
	if resource != publication.Current || resource.Environment != r.store.options.Environment || publication.Publication.Source != r.reference ||
		publication.CheckedAt.Before(start) || publication.Held || !resource.Visible || resource.Removed {
		return empty, time.Time{}, media.ErrRecovery
	}
	source, err := r.source.ReadVerifiedSource(ctx, r.reference)
	if err != nil {
		return empty, time.Time{}, err
	}
	if err = mediaPlaybackSourceBinding(resource, publication, source, r.reference, r.proof); err != nil {
		return empty, time.Time{}, err
	}
	access, err := r.store.live.learningAt(ctx, tx, r.session, resource.BatchID, resource.Visible, r.proof)
	if err != nil {
		return empty, time.Time{}, err
	}
	actor, authority, err := r.store.live.browserActor(ctx, tx, r.session)
	if err != nil {
		return empty, time.Time{}, err
	}
	current, pending, err := scanSession(tx.QueryRow(ctx, sessionSelect+" WHERE s.id=$1 FOR SHARE OF s", r.session.ID))
	if err != nil || pending || current.Rotating || current.ID != r.session.ID || current.Account.ID != r.session.Account.ID ||
		current.Generation != r.session.Generation || current.AccessHash != r.session.AccessHash || current.Key != r.session.Key ||
		current.PasswordResetBaseline != r.session.PasswordResetBaseline || access.Authority != authority {
		return empty, time.Time{}, identity.ErrSessionStale
	}
	var state entitlements.State
	if err = tx.QueryRow(ctx, "SELECT state FROM app.purchase_enrollments WHERE student_id=$1 AND batch_id=$2 FOR SHARE", current.Account.ID, resource.BatchID).Scan(&state); err != nil {
		return empty, time.Time{}, err
	}
	var securityAt time.Time
	if err = tx.QueryRow(ctx, "SELECT checked_at FROM app.identity_security WHERE issuer=$1 AND subject=$2", current.Key.Issuer, current.Key.Subject).Scan(&securityAt); err != nil {
		return empty, time.Time{}, err
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return empty, time.Time{}, err
	}
	if now.Before(start) || now.Before(publication.CheckedAt) || source.CheckedAt.Before(start) || now.Before(source.CheckedAt) ||
		now.Before(access.CheckedAt) || now.Before(securityAt) || !now.Before(securityAt.Add(identity.SecurityFreshness)) || !liveSession(current, now) {
		return empty, time.Time{}, identity.ErrSessionStale
	}
	decision := entitlements.Resolve(entitlements.Request{Subject: entitlements.Subject{ID: current.Account.ID, Active: !actor.Blocked,
		SessionCurrent: true, ProfileComplete: actor.ProfileComplete && actor.EmailVerified},
		Enrollment: entitlements.Enrollment{StudentID: current.Account.ID, BatchID: resource.BatchID, State: state, PurchaseConfirmedAt: access.PurchaseConfirmedAt},
		Resource:   entitlements.Resource{BatchID: resource.BatchID, Published: true, Visible: resource.Visible}, Now: now})
	if !decision.Allowed || !decision.ExpiresAt.Equal(access.ExpiresAt) {
		return empty, time.Time{}, identity.ErrForbidden
	}
	access.CheckedAt = now
	until := securityAt.Add(identity.SecurityFreshness)
	for _, limit := range []time.Time{current.AccessExpiresAt, current.IdleExpiresAt, current.AbsoluteExpiresAt, access.ExpiresAt} {
		if limit.Before(until) {
			until = limit
		}
	}
	return media.PlaybackSnapshot{Session: current, Role: actor.Role, BatchID: resource.BatchID, Revision: resource.Revision,
		VisibilityRevision: resource.VisibilityRevision, RecoveryEpoch: source.RecoveryEpoch, HoldRevision: resource.HoldRevision,
		SecurityRevision: actor.Revision, FinanceRevision: uint64(r.proof.Finance.Revision), Visible: resource.Visible, Removed: resource.Removed,
		Held: source.Held || publication.Held, PurchaseConfirmed: true, Enrollment: state, Access: access,
		Source: source.Object, Publication: publication.Publication, CheckedAt: now}, until, nil
}

func mediaPlaybackResourceAt(ctx context.Context, tx pgx.Tx, recording, part string) (MediaPlaybackResource, error) {
	var v MediaPlaybackResource
	err := tx.QueryRow(ctx, `SELECT r.id,p.id,r.batch_id,r.environment,r.change_operation_id,p.change_operation_id,s.id,
 coalesce(s.verification_operation_id::text,''),s.source_key,r.revision,r.visibility_revision,p.revision,
 p.source_generation,coalesce(p.stream_generation,0),b.hold_revision,r.visible,r.removed
 FROM app.media_recordings r JOIN app.media_recording_parts p ON p.recording_id=r.id
 JOIN app.media_sources s ON s.id=p.source_id AND s.recording_id=r.id AND s.source_generation=p.source_generation
 JOIN app.media_retention_batches b ON b.batch_id=r.batch_id WHERE r.id=$1 AND p.id=$2 FOR SHARE OF r,p,s,b`, recording, part).Scan(
		&v.RecordingID, &v.PartID, &v.BatchID, &v.Environment, &v.RecordingChangeID, &v.PartChangeID, &v.SourceID,
		&v.VerificationID, &v.SourceKey, &v.Revision, &v.VisibilityRevision, &v.PartRevision, &v.SourceGeneration,
		&v.StreamGeneration, &v.HoldRevision, &v.Visible, &v.Removed)
	if errors.Is(err, pgx.ErrNoRows) {
		return MediaPlaybackResource{}, media.ErrNotFound
	}
	return v, err
}

func mediaPlaybackSourceBinding(v MediaPlaybackResource, p MediaPlaybackPublicationRead, source media.VerifiedSourceProof,
	ref media.SourceVerificationReference, proof learningProof) error {
	b := p.Publication.Input.ExpectedBinding
	o := source.Object.Receipt.Object
	if !source.Confirmed || source.Held || source.Reference != ref || v.VerificationID != ref.ResultOperationID ||
		v.SourceKey != o.SourceKey || v.Environment != o.Environment || v.SourceGeneration != o.Generation ||
		v.RecordingID != b.RecordingID || v.PartID != b.PartID || v.SourceKey != b.SourceKey || v.Environment != b.Environment ||
		v.StreamGeneration == 0 || v.StreamGeneration != b.Generation || v.SourceGeneration != b.SourceGeneration || source.Object.SHA256 != b.SourceSHA256 ||
		v.HoldRevision == 0 || v.HoldRevision != source.HoldRevision || source.RecoveryEpoch == 0 || source.RecoveryEpoch != p.Epoch ||
		proof.Security.Epoch <= 0 || proof.Finance.Epoch != proof.Security.Epoch || source.RecoveryEpoch != uint64(proof.Security.Epoch) || proof.Finance.Revision <= 0 {
		return media.ErrRecovery
	}
	return nil
}
