package finance

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
)

// Loads check current request authority; recording must recheck it atomically.
type ReportRepository interface {
	LoadReconciliationWork(context.Context, string) (ReportWork, error)
	RecordReconciliation(context.Context, string, ReportCollection) error
}

type ReportService struct {
	repository ReportRepository
	provider   payments.ReportingProvider
}

func NewReportService(repo ReportRepository, provider payments.ReportingProvider) *ReportService {
	return &ReportService{repository: repo, provider: provider}
}

func (s *ReportService) Process(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s == nil || s.repository == nil || s.provider == nil {
		return checkout.ErrUnavailable
	}
	parsed, err := uuid.Parse(id)
	if err != nil || parsed == uuid.Nil || parsed.String() != id {
		return ErrValidation
	}
	w, err := s.repository.LoadReconciliationWork(ctx, id)
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	if err != nil {
		return fmt.Errorf("load report work: %w", err)
	}
	from, to, err := ReportBounds(w.Date)
	if err != nil || w.ID != id || !reportText(w.MerchantContext, 200) || strings.TrimSpace(w.MerchantContext) == "" {
		return checkout.ErrRecovery
	}
	c, collectErr := CollectReport(ctx, s.provider, w.MerchantContext, w.Date)
	if err := ctx.Err(); err != nil {
		return err
	}
	if collectErr != nil && !errors.Is(collectErr, ErrReportIncomplete) {
		return fmt.Errorf("collect report: %w", collectErr)
	}
	if c.Complete != (collectErr == nil) || c.MerchantContext != w.MerchantContext || c.Date != w.Date || !c.From.Equal(from) || !c.To.Equal(to) || ValidateReportCollection(c) != nil {
		return ErrValidation
	}
	current, err := s.repository.LoadReconciliationWork(ctx, id)
	if canceled := ctx.Err(); canceled != nil {
		return canceled
	}
	if err != nil {
		return fmt.Errorf("reload report work: %w", err)
	}
	if current != w {
		return checkout.ErrConflict
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.repository.RecordReconciliation(ctx, id, c); err != nil {
		return fmt.Errorf("record report collection: %w", err)
	}
	// A recorded partial finishes this attempt while its exceptions keep it held.
	return nil
}
