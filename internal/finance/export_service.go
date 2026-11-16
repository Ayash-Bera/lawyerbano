package finance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"reflect"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/csvexport"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
)

type ExportRepository interface {
	LoadExportWork(context.Context, string) (ExportWork, error)
	ExportRows(context.Context, ExportWork) ([]string, [][]csvexport.Cell, error)
	RecordExportResult(context.Context, string, ExportResult) error
}

type ExportService struct {
	repository ExportRepository
	objects    ArtifactStore
}

func NewExportService(repo ExportRepository, objects ArtifactStore) *ExportService {
	return &ExportService{repository: repo, objects: objects}
}

func (s *ExportService) Process(ctx context.Context, id string) error {
	if ctx == nil {
		return ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || exportDependencyMissing(s.repository) || exportDependencyMissing(s.objects) {
		return checkout.ErrUnavailable
	}
	key, err := ExportObjectKey(id)
	if err != nil {
		return ErrValidation
	}
	w, err := s.load(ctx, id)
	if err != nil {
		return err
	}
	from, to, err := ValidateExportRequest(w.Request)
	if err != nil || w.ID != id || w.OperationID != id || !exportID(w.ActorID) || !w.From.Equal(from) || !w.To.Equal(to) || w.CreatedAt.IsZero() {
		return checkout.ErrRecovery
	}
	headers, rows, err := s.repository.ExportRows(ctx, w)
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	if err != nil {
		if exportAuthorityFailure(err) {
			return safeExportError(err)
		}
		return s.failure(ctx, w, exportSourceCode(err))
	}
	if err := s.current(ctx, w); err != nil {
		return err
	}
	if err := exportInputBudget(ctx, headers, rows); err != nil {
		return s.failure(ctx, w, exportSourceCode(err))
	}
	var body bytes.Buffer
	encoded, err := csvexport.Write(ctx, &body, headers, &exportCSVSource{rows: rows}, csvexport.Limits{MaxRows: ExportMaxRows, MaxColumns: 32, MaxCellBytes: 16384, MaxBytes: ExportMaxBytes})
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	if err != nil {
		return s.failure(ctx, w, exportSourceCode(err))
	}
	if err := s.current(ctx, w); err != nil {
		return err
	}
	sum := sha256.Sum256(body.Bytes())
	hash, size := hex.EncodeToString(sum[:]), int64(body.Len())
	if err := ctx.Err(); err != nil {
		return err
	}
	a, err := s.objects.Put(ctx, key, body.Bytes())
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	if exportAuthorityFailure(err) {
		return safeExportError(err)
	}
	if err != nil || a.ObjectKey != key || a.SHA256 != hash || a.Size != size {
		return s.failure(ctx, w, "storage_unavailable")
	}
	if err := s.current(ctx, w); err != nil {
		return err
	}
	return s.record(ctx, id, ExportResult{Artifact: &ExportArtifact{ObjectKey: key, SHA256: hash, Size: size, RowCount: encoded.Rows}})
}

func (s *ExportService) load(ctx context.Context, id string) (ExportWork, error) {
	if err := ctx.Err(); err != nil {
		return ExportWork{}, err
	}
	w, err := s.repository.LoadExportWork(ctx, id)
	if canceled := ctx.Err(); canceled != nil {
		return ExportWork{}, canceled
	}
	return w, safeExportError(err)
}

func (s *ExportService) current(ctx context.Context, w ExportWork) error {
	current, err := s.load(ctx, w.ID)
	if err != nil {
		return err
	}
	if current != w {
		return checkout.ErrConflict
	}
	return nil
}

func (s *ExportService) failure(ctx context.Context, w ExportWork, code string) error {
	if err := s.current(ctx, w); err != nil {
		return err
	}
	return s.record(ctx, w.ID, ExportResult{ErrorCode: code})
}

func (s *ExportService) record(ctx context.Context, id string, result ExportResult) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := s.repository.RecordExportResult(ctx, id, result)
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	return safeExportError(err)
}

func exportInputBudget(ctx context.Context, headers []string, rows [][]csvexport.Cell) error {
	if len(headers) > 32 || len(rows) > ExportMaxRows {
		return csvexport.ErrLimit
	}
	remaining := ExportMaxBytes
	for _, header := range headers {
		if len(header) > remaining {
			return csvexport.ErrLimit
		}
		remaining -= len(header)
	}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(row) > 32 {
			return csvexport.ErrLimit
		}
		for _, cell := range row {
			if len(cell.Value) > remaining {
				return csvexport.ErrLimit
			}
			remaining -= len(cell.Value)
		}
	}
	return nil
}

type exportCSVSource struct {
	rows [][]csvexport.Cell
	next int
}

func (s *exportCSVSource) Next(ctx context.Context) ([]csvexport.Cell, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.next == len(s.rows) {
		return nil, io.EOF
	}
	row := s.rows[s.next]
	s.next++
	return row, nil
}

func exportDependencyMissing(v any) bool {
	if v == nil {
		return true
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Func, reflect.Map, reflect.Slice, reflect.Chan:
		return r.IsNil()
	default:
		return false
	}
}

func exportSourceCode(err error) string {
	if errors.Is(err, csvexport.ErrLimit) {
		return "export_limit"
	}
	return "source_unavailable"
}

func exportAuthorityFailure(err error) bool {
	for _, sentinel := range []error{context.Canceled, context.DeadlineExceeded, checkout.ErrRecovery, checkout.ErrConflict, checkout.ErrNotFound, checkout.ErrPending, identity.ErrForbidden, identity.ErrUnauthenticated, identity.ErrSessionStale, identity.ErrSecurityUnavailable, identity.ErrRecoveryUnavailable, identity.ErrReauthenticationRequired} {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return false
}

func safeExportError(err error) error {
	if err == nil {
		return nil
	}
	for _, sentinel := range []error{context.Canceled, context.DeadlineExceeded, checkout.ErrRecovery, checkout.ErrConflict, checkout.ErrNotFound, checkout.ErrPending, checkout.ErrValidation, identity.ErrForbidden, identity.ErrUnauthenticated, identity.ErrSessionStale, identity.ErrSecurityUnavailable, identity.ErrRecoveryUnavailable, identity.ErrReauthenticationRequired} {
		if errors.Is(err, sentinel) {
			return sentinel
		}
	}
	return checkout.ErrUnavailable
}
