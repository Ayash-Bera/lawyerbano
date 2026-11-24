package media

import (
	"context"
	"io"
	"time"
)

type SourceGrantQuery struct {
	CopyOperationID, TokenSHA256 string
}

// Reads reload the original confirmed grant/copy claim and current fences under
// the same transaction as ReadVerifiedSource. They never create or renew a grant.
type SourceGrantReadStore interface {
	WithSourceGrantRead(context.Context, SourceGrantQuery, func(SourceGrantReadTx) error) error
}

type SourceGrantReadTx interface {
	SourceVerifiedReader
	ReadSourceGrant(context.Context) (SourceGrantSnapshot, error)
}

type SourceGrantSnapshot struct {
	Material                             SourceGrantMaterial
	Confirmed, CopyConfirmed, Held       bool
	RecoveryEpoch, HoldRevision          uint64
	SourceGeneration, DeliveryGeneration uint64
	CheckedAt                            time.Time
}

type VerifiedSourceRangeReader interface {
	ReadUploadRange(context.Context, SourceWriteReceipt, int64, int64) (io.ReadCloser, error)
}

type CurrentSourceGrantRepository struct {
	config CurrentSourceGrantConfig
	store  SourceGrantReadStore
	reader VerifiedSourceRangeReader
	now    func() time.Time
}

type CurrentSourceGrantConfig struct {
	Available                    bool
	Environment, StreamAccountID string
}

var _ SourceGrantRepository = (*CurrentSourceGrantRepository)(nil)

func NewCurrentSourceGrantRepository(config CurrentSourceGrantConfig, store SourceGrantReadStore, reader VerifiedSourceRangeReader, now func() time.Time) (*CurrentSourceGrantRepository, error) {
	if store == nil || streamNil(store) || reader == nil || streamNil(reader) || now == nil ||
		!identifier(config.Environment, 64) || !opaque(config.StreamAccountID, 256) {
		return nil, ErrValidation
	}
	return &CurrentSourceGrantRepository{config: config, store: store, reader: reader, now: now}, nil
}

func (r *CurrentSourceGrantRepository) IssueSourceGrant(ctx context.Context, request SourceAccessRequest) (SourceGrantMaterial, error) {
	if r == nil || !r.config.Available {
		return SourceGrantMaterial{}, ErrUnavailable
	}
	if ValidateSourceAccess(request, r.now()) != nil {
		return SourceGrantMaterial{}, ErrValidation
	}
	snapshot, _, err := r.read(ctx, SourceGrantQuery{CopyOperationID: request.CopyOperationID}, nil)
	if err != nil {
		return SourceGrantMaterial{}, err
	}
	if snapshot.Material.Grant.Access != request {
		return SourceGrantMaterial{}, ErrConflict
	}
	return snapshot.Material, nil
}

func (r *CurrentSourceGrantRepository) LoadSourceGrant(ctx context.Context, hash string) (SourceGrant, error) {
	if !hexString(hash, 64) {
		return SourceGrant{}, ErrValidation
	}
	snapshot, _, err := r.read(ctx, SourceGrantQuery{TokenSHA256: hash}, nil)
	if err != nil {
		return SourceGrant{}, err
	}
	return snapshot.Material.Grant, nil
}

func (r *CurrentSourceGrantRepository) ConfirmSourceGrant(ctx context.Context, original SourceGrant) (time.Time, error) {
	snapshot, _, err := r.read(ctx, SourceGrantQuery{TokenSHA256: original.TokenSHA256}, &original)
	if err != nil {
		return time.Time{}, err
	}
	return snapshot.CheckedAt, nil
}

func (r *CurrentSourceGrantRepository) InspectSourceGrant(ctx context.Context, original SourceGrant) (time.Time, error) {
	return r.ConfirmSourceGrant(ctx, original)
}

func (r *CurrentSourceGrantRepository) ReadSourceGrantRange(ctx context.Context, original SourceGrant, offset, length int64) (io.ReadCloser, error) {
	if offset < 0 || length < 1 || length > ReadbackReceiptBytes || offset > original.Access.Object.Receipt.Size ||
		length > original.Access.Object.Receipt.Size-offset {
		return nil, ErrSourceRange
	}
	_, proof, err := r.read(ctx, SourceGrantQuery{TokenSHA256: original.TokenSHA256}, &original)
	if err != nil {
		return nil, err
	}
	body, err := r.reader.ReadUploadRange(ctx, proof.Write, offset, length)
	if err != nil || body == nil || streamNil(body) {
		if body != nil && !streamNil(body) {
			_ = body.Close()
		}
		if err == nil {
			err = ErrUnavailable
		}
		return nil, sourceAccessError(ctx, err)
	}
	_, after, err := r.read(ctx, SourceGrantQuery{TokenSHA256: original.TokenSHA256}, &original)
	if err != nil || after.Write != proof.Write || after.Object != proof.Object || after.HoldRevision != proof.HoldRevision {
		_ = body.Close()
		if err == nil {
			err = ErrConflict
		}
		return nil, sourceAccessError(ctx, err)
	}
	return body, nil
}

func (r *CurrentSourceGrantRepository) read(ctx context.Context, query SourceGrantQuery, original *SourceGrant) (SourceGrantSnapshot, VerifiedSourceProof, error) {
	empty := SourceGrantSnapshot{}
	if r == nil || !r.config.Available {
		return empty, VerifiedSourceProof{}, ErrUnavailable
	}
	if ctx == nil || (query.CopyOperationID == "") == (query.TokenSHA256 == "") ||
		query.CopyOperationID != "" && !canonicalID(query.CopyOperationID) || query.TokenSHA256 != "" && !hexString(query.TokenSHA256, 64) {
		return empty, VerifiedSourceProof{}, ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return empty, VerifiedSourceProof{}, err
	}
	start := r.now()
	var result SourceGrantSnapshot
	var proof VerifiedSourceProof
	calls := 0
	err := r.store.WithSourceGrantRead(ctx, query, func(tx SourceGrantReadTx) error {
		calls++
		if calls != 1 || tx == nil || streamNil(tx) {
			return ErrRecovery
		}
		first, err := tx.ReadSourceGrant(ctx)
		if err != nil {
			return err
		}
		before := r.now()
		if err = r.validate(first, query, original, start, before); err != nil {
			return err
		}
		proof, err = tx.ReadVerifiedSource(ctx, first.Material.Grant.Source)
		if err != nil {
			return err
		}
		result, err = tx.ReadSourceGrant(ctx)
		if err != nil {
			return err
		}
		now := r.now()
		if err = ctx.Err(); err != nil {
			return err
		}
		if now.Before(before) {
			return ErrRecovery
		}
		if err = r.validate(result, query, original, before, now); err != nil {
			return err
		}
		first.CheckedAt = result.CheckedAt
		if first != result {
			return ErrConflict
		}
		g := result.Material.Grant
		return validateVerifiedSource(proof, g.Source, g.Access.Object, result.RecoveryEpoch, result.HoldRevision, before, now)
	})
	finished := r.now()
	if ctx.Err() != nil {
		return empty, VerifiedSourceProof{}, ctx.Err()
	}
	if err != nil {
		return empty, VerifiedSourceProof{}, sourceAccessError(ctx, err)
	}
	if calls != 1 || finished.Before(start) || !validSourceGrant(result.Material.Grant, finished) {
		return empty, VerifiedSourceProof{}, ErrConflict
	}
	return result, proof, nil
}

func (r *CurrentSourceGrantRepository) validate(v SourceGrantSnapshot, query SourceGrantQuery, original *SourceGrant, earliest, now time.Time) error {
	g := v.Material.Grant
	if !timestamp(now) || now.Before(earliest) || !timestamp(v.CheckedAt) || v.CheckedAt.Before(earliest) || v.CheckedAt.After(now) ||
		!v.Confirmed || !v.CopyConfirmed || v.Held || !revision(v.HoldRevision) || !validSourceGrant(g, now) ||
		g.RecoveryEpoch != v.RecoveryEpoch || g.Access.Binding.SourceGeneration != v.SourceGeneration || g.Access.Binding.Generation != v.DeliveryGeneration ||
		g.Access.AccountID != r.config.StreamAccountID || g.Access.Binding.Environment != r.config.Environment {
		return ErrRecovery
	}
	if query.CopyOperationID != "" && query.CopyOperationID != g.Access.CopyOperationID || query.TokenSHA256 != "" && query.TokenSHA256 != g.TokenSHA256 ||
		original != nil && *original != g {
		return ErrConflict
	}
	hash, ok := sourceTokenHash(v.Material.Token)
	if !ok || hash != g.TokenSHA256 {
		return ErrRecovery
	}
	return nil
}
