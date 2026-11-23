package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
)

type IngestService struct {
	repository SourceIngestRepository
	provider   IngestSourceProvider
	store      IngestSourceStore
	options    IngestOptions
	now        func() time.Time
}

func NewIngestService(repository SourceIngestRepository, provider IngestSourceProvider, store IngestSourceStore, options IngestOptions, now func() time.Time) (*IngestService, error) {
	if repository == nil || now == nil || options.Inventory && provider == nil || options.Transfer && (provider == nil || store == nil) {
		return nil, ErrValidation
	}
	return &IngestService{repository: repository, provider: provider, store: store, options: options, now: now}, nil
}

func (s *IngestService) RunStep(parent context.Context, id string) error {
	if s == nil || parent == nil || !canonicalID(id) {
		return ErrValidation
	}
	if err := parent.Err(); err != nil {
		return err
	}
	step, err := s.repository.LoadSourceStep(parent, id)
	if err != nil {
		return err
	}
	if step.ID != id {
		return ErrConflict
	}
	lease, ok := parent.Deadline()
	if !ok {
		return ErrValidation
	}
	now := s.now().UTC()
	deadline, err := SourceStepDeadline(step, now, lease)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, deadline.Sub(now))
	defer cancel()
	if err := s.repository.RecheckSourceStep(ctx, step); err != nil {
		return err
	}
	if step.Action == SourceInventory {
		if !s.options.Inventory || step.Work.Discovery == nil {
			return ErrUnavailable
		}
		inventory, err := s.provider.ReadInventory(ctx, step.Work.Discovery.OccurrenceID)
		if err != nil {
			return s.hold(ctx, step, err)
		}
		if _, err = ValidateSourceInventory(inventory, *step.Work.Discovery, s.now().UTC()); err != nil {
			return s.hold(ctx, step, err)
		}
		if err = s.repository.RecheckSourceStep(ctx, step); err != nil {
			return err
		}
		return s.repository.RecordSourceInventory(ctx, step, inventory)
	}
	if !s.options.Transfer {
		return ErrUnavailable
	}
	switch step.Action {
	case SourceValidator:
		if step.File == nil {
			return ErrRecovery
		}
		_, evidence, err := s.download(ctx, *step.File, 0, "")
		if err != nil {
			return s.hold(ctx, step, err)
		}
		if err = s.repository.RecheckSourceStep(ctx, step); err != nil {
			return err
		}
		return s.repository.PlanSourceFile(ctx, step, evidence)
	case SourcePart:
		return s.part(ctx, step)
	case SourceBegin, SourceComplete, SourceAbort:
		return s.effect(ctx, step)
	case SourceReadback:
		return s.readback(ctx, step)
	default:
		return ErrValidation
	}
}

func sourceReadExact(ctx context.Context, body io.ReadCloser, size int64) ([]byte, error) {
	if body == nil {
		return nil, ErrValidation
	}
	if size < 1 || size > TransferPartBytes {
		return nil, errors.Join(ErrValidation, body.Close())
	}
	var closeOnce sync.Once
	var closeErr error
	closeBody := func() { closeOnce.Do(func() { closeErr = body.Close() }) }
	canceled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { defer close(canceled); closeBody() })
	finish := func() error {
		stopped := stop()
		closeBody()
		if !stopped {
			<-canceled
		}
		return errors.Join(closeErr, ctx.Err())
	}
	if ctx.Err() != nil {
		return nil, finish()
	}
	data := make([]byte, int(size))
	_, err := io.ReadFull(body, data)
	if err == nil {
		var extra [1]byte
		n, end := body.Read(extra[:])
		if n != 0 || end != io.EOF {
			err = ErrConflict
		}
	}
	err = errors.Join(err, finish())
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (s *IngestService) download(ctx context.Context, file live.RecordingFile, offset int64, validator string) ([]byte, SourceValidatorEvidence, error) {
	r, err := s.provider.OpenFile(ctx, file, offset)
	if err != nil {
		return nil, SourceValidatorEvidence{}, err
	}
	length := min(TransferPartBytes, file.Size-offset)
	if r.Body == nil || r.Source != file.Source || r.Offset != offset || r.Length != length || r.Total != file.Size || !sourceETag(r.Validator) || validator != "" && r.Validator != validator || !observedBy(r.ObservedAt, s.now().UTC()) {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, SourceValidatorEvidence{}, ErrConflict
	}
	data, err := sourceReadExact(ctx, r.Body, length)
	if err != nil {
		return nil, SourceValidatorEvidence{}, err
	}
	return data, SourceValidatorEvidence{Source: r.Source, Validator: r.Validator, Offset: r.Offset, Length: r.Length, Total: r.Total, ObservedAt: r.ObservedAt}, nil
}

func (s *IngestService) part(ctx context.Context, step IngestStep) error {
	if step.File == nil || step.Upload == nil || !validSourceUpload(*step.Upload) || step.Work.Transfer == nil || step.Work.Transfer.Batch == nil {
		return ErrRecovery
	}
	object := step.Upload.Intent.Object
	if step.File.Source != object.Source || step.File.Size != object.Size {
		return ErrConflict
	}
	if _, err := PartPrefixDigest(object, step.Parts); err != nil {
		return err
	}
	number := len(step.Parts) + 1
	batch := step.Work.Transfer.Batch
	if number < batch.FirstPart || number > batch.LastPart || number != step.Ordinal {
		return ErrConflict
	}
	data, _, err := s.download(ctx, *step.File, int64(number-1)*TransferPartBytes, object.SourceValidator)
	if err != nil {
		return s.hold(ctx, step, err)
	}
	if err = s.repository.RecheckSourceStep(ctx, step); err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	intent := PartReceipt{Number: number, Offset: int64(number-1) * TransferPartBytes, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), ETag: "pending"}
	permit, err := s.repository.ClaimSourceEffect(ctx, step, SourceEffect{Kind: SourcePart, Part: &intent})
	if err != nil {
		return err
	}
	if !permit.Fresh {
		return s.reconcilePart(ctx, step, permit, intent)
	}
	if err = s.repository.RecheckSourcePermit(ctx, step, permit); err != nil {
		return err
	}
	part, err := s.store.WriteUploadPart(ctx, *step.Upload, number, bytes.NewReader(data), int64(len(data)), intent.SHA256)
	if err != nil {
		return s.hold(ctx, step, err)
	}
	if !validPart(object, part) || part.Number != intent.Number || part.Offset != intent.Offset || part.Size != intent.Size || part.SHA256 != intent.SHA256 {
		return s.hold(ctx, step, ErrConflict)
	}
	if err = s.repository.RecheckSourcePermit(ctx, step, permit); err != nil {
		return err
	}
	return s.repository.RecordSourceEffect(ctx, step, permit, SourceEffectResult{Part: &part, ObservedAt: s.now().UTC()})
}

func (s *IngestService) reconcilePart(ctx context.Context, step IngestStep, permit SourcePermit, intent PartReceipt) error {
	if permit.Effect.Part == nil || *permit.Effect.Part != intent || step.Upload == nil || intent.Number != len(step.Parts)+1 || intent.Number > MaximumTransferParts {
		return s.hold(ctx, step, ErrConflict)
	}
	cursor := ""
	seen := map[string]bool{}
	listed := 0
	var recovered *PartReceipt
	for pages := 0; pages <= MaximumTransferParts; pages++ {
		if err := s.repository.RecheckSourcePermit(ctx, step, permit); err != nil {
			return err
		}
		page, err := s.store.UploadParts(ctx, *step.Upload, cursor)
		if err != nil {
			return s.hold(ctx, step, err)
		}
		if page.Upload != step.Upload.Checkpoint || page.Cursor != cursor || len(page.Parts) > MaximumListedParts || page.Terminal != (page.NextCursor == "") || !page.Terminal && len(page.Parts) == 0 {
			return s.hold(ctx, step, ErrConflict)
		}
		for _, part := range page.Parts {
			listed++
			if part.Number != listed || listed > intent.Number || !sourceETag(part.ETag) {
				return s.hold(ctx, step, ErrConflict)
			}
			if part.Number < intent.Number {
				retained := step.Parts[part.Number-1]
				if retained.Number != part.Number || retained.ETag != part.ETag || retained.Size != part.Size || part.SHA256 != nil && *part.SHA256 != retained.SHA256 {
					return s.hold(ctx, step, ErrConflict)
				}
				continue
			}
			if part.SHA256 == nil || *part.SHA256 != intent.SHA256 || part.Size != intent.Size || !sourceETag(part.ETag) {
				return s.hold(ctx, step, ErrProviderUncertain)
			}
			accepted := intent
			accepted.ETag = part.ETag
			recovered = &accepted
		}
		if page.Terminal {
			if recovered != nil {
				if err := s.repository.RecheckSourcePermit(ctx, step, permit); err != nil {
					return err
				}
				return s.repository.RecordSourceEffect(ctx, step, permit, SourceEffectResult{Part: recovered, ObservedAt: s.now().UTC()})
			}
			break
		}
		if page.NextCursor == cursor || seen[page.NextCursor] {
			return s.hold(ctx, step, ErrConflict)
		}
		seen[page.NextCursor] = true
		cursor = page.NextCursor
	}
	return s.hold(ctx, step, ErrProviderUncertain)
}

func (s *IngestService) effect(ctx context.Context, step IngestStep) error {
	if step.Intent == nil || !validUploadIntent(*step.Intent) {
		return ErrRecovery
	}
	if step.Action != SourceBegin && (step.Upload == nil || step.Upload.Intent != *step.Intent) {
		return ErrRecovery
	}
	permit, err := s.repository.ClaimSourceEffect(ctx, step, SourceEffect{Kind: step.Action})
	if err != nil {
		return err
	}
	if !permit.Fresh && step.Action != SourceComplete {
		return s.hold(ctx, step, ErrProviderUncertain)
	}
	if err = s.repository.RecheckSourcePermit(ctx, step, permit); err != nil {
		return err
	}
	result := SourceEffectResult{}
	switch step.Action {
	case SourceBegin:
		upload, e := s.store.BeginUpload(ctx, *step.Intent)
		err = e
		if err == nil && (!validSourceUpload(upload) || upload.Intent != *step.Intent) {
			err = ErrConflict
		}
		result.Upload = &upload
	case SourceComplete:
		var receipt SourceWriteReceipt
		if permit.Fresh {
			receipt, err = s.store.CompleteUpload(ctx, *step.Upload, step.Parts)
		} else {
			var inspection SourceWriteInspection
			inspection, err = s.store.InspectWrite(ctx, *step.Intent)
			if err == nil {
				if inspection.Intent != *step.Intent || inspection.Exists == nil || !*inspection.Exists || inspection.Receipt == nil {
					err = ErrProviderUncertain
				} else {
					receipt = *inspection.Receipt
				}
			}
		}
		if err == nil && (!validSourceWrite(receipt, s.now().UTC()) || receipt.Intent != *step.Intent) {
			err = ErrConflict
		}
		result.Object = &receipt
	case SourceAbort:
		err = s.store.AbortUpload(ctx, *step.Upload)
		result.Aborted = err == nil
	}
	if err != nil {
		return s.hold(ctx, step, err)
	}
	if err = s.repository.RecheckSourcePermit(ctx, step, permit); err != nil {
		return err
	}
	result.ObservedAt = s.now().UTC()
	return s.repository.RecordSourceEffect(ctx, step, permit, result)
}

func (s *IngestService) readback(ctx context.Context, step IngestStep) error {
	if step.Receipt == nil || !validSourceWrite(*step.Receipt, s.now().UTC()) || step.Work.Verification == nil {
		return ErrRecovery
	}
	v := step.Work.Verification
	manifest, err := PartManifestDigest(step.Receipt.Intent.Object, step.Parts)
	if err != nil || manifest != v.ManifestSHA256 || v.Object != step.Receipt.Receipt {
		return ErrConflict
	}
	hash := sha256.New()
	offset := int64(0)
	if step.Readback != nil {
		if err = ValidateReadback(v.Object, manifest, *step.Readback, s.now().UTC()); err != nil {
			return err
		}
		if err = hash.(encoding.BinaryUnmarshaler).UnmarshalBinary(step.Readback.SHA256State); err != nil {
			return ErrRecovery
		}
		offset = step.Readback.VerifiedOffset
	}
	if offset >= v.Object.Size {
		return ErrConflict
	}
	end := min(offset+ReadbackReceiptBytes, v.Object.Size)
	for offset < end {
		if offset%TransferPartBytes != 0 || int(offset/TransferPartBytes) >= len(step.Parts) {
			return ErrRecovery
		}
		part := step.Parts[offset/TransferPartBytes]
		if part.Offset != offset || part.Size > end-offset {
			return ErrConflict
		}
		if err = s.repository.RecheckSourceStep(ctx, step); err != nil {
			return err
		}
		reader, e := s.store.ReadUploadRange(ctx, *step.Receipt, offset, part.Size)
		if e != nil {
			return s.hold(ctx, step, e)
		}
		data, e := sourceReadExact(ctx, reader, part.Size)
		if e != nil {
			return s.hold(ctx, step, e)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != part.SHA256 {
			return s.hold(ctx, step, ErrConflict)
		}
		if err = s.repository.RecheckSourceStep(ctx, step); err != nil {
			return err
		}
		_, _ = hash.Write(data)
		offset += part.Size
	}
	state, err := hash.(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		return err
	}
	sum := sha256.Sum256(state)
	checkpoint := ReadbackCheckpoint{Object: v.Object, ManifestSHA256: manifest, VerifiedOffset: offset, StateFormat: ReadbackStateFormat, SHA256State: state, StateSHA256: hex.EncodeToString(sum[:]), PrefixSHA256: hex.EncodeToString(hash.Sum(nil)), ObservedAt: s.now().UTC()}
	if err = s.repository.RecheckSourceStep(ctx, step); err != nil {
		return err
	}
	return s.repository.RecordSourceReadback(ctx, step, checkpoint)
}

func (s *IngestService) hold(ctx context.Context, step IngestStep, cause error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.repository.RecheckSourceStep(ctx, step); err != nil {
		return err
	}
	hold := SourceHoldUncertain
	if errors.Is(cause, ErrConflict) || errors.Is(cause, ErrValidation) {
		hold = SourceHoldConflict
	}
	if errors.Is(cause, ErrUnavailable) {
		hold = SourceHoldUnavailable
	}
	return s.repository.HoldSourceStep(ctx, step, hold)
}
