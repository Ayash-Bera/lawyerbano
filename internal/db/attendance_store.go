package db

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type AttendanceStore struct {
	pool     *pgxpool.Pool
	accounts *IdentityStore
	payments *PaymentStore
	access   *LiveStore
	cipher   identity.TokenCipher
}

func NewAttendanceStore(pool *pgxpool.Pool, accounts *IdentityStore, payments *PaymentStore, access *LiveStore, cipher identity.TokenCipher) *AttendanceStore {
	return &AttendanceStore{pool: pool, accounts: accounts, payments: payments, access: access, cipher: cipher}
}

func (s *AttendanceStore) ready() bool {
	return s != nil && s.pool != nil && s.accounts != nil && s.payments != nil && s.access != nil && s.access.pool == s.pool && s.access.accounts == s.accounts && s.access.payments == s.payments && s.access.journal != nil
}

func (s *AttendanceStore) proof(ctx context.Context, own, stage string) (liveViewProof, error) {
	var p liveViewProof
	if ctx == nil || !s.ready() {
		return p, attendance.ErrUnavailable
	}
	var err error
	p.Live, err = s.access.proof(ctx, own, stage)
	if err != nil {
		return p, fmt.Errorf("attendance live journal proof: %w", err)
	}
	p.Learning, err = s.access.learningProof(ctx)
	if err != nil {
		return p, fmt.Errorf("attendance learning proof: %w", err)
	}
	return p, nil
}

func (s *AttendanceStore) check(ctx context.Context, tx pgx.Tx, p liveViewProof) error {
	if err := s.access.checkLiveViewProof(ctx, tx, p); err != nil {
		return fmt.Errorf("attendance current live proof: %w", err)
	}
	if err := s.checkAttendanceInventory(ctx, tx, p.Live.History); err != nil {
		return fmt.Errorf("attendance inventory proof: %w", err)
	}
	return nil
}

func (s *AttendanceStore) checkLearning(ctx context.Context, tx pgx.Tx, p learningProof) error {
	history, err := liveHistoryAt(ctx, tx)
	if err != nil {
		return err
	}
	if err = s.checkAttendanceInventory(ctx, tx, history); err != nil {
		return err
	}
	epoch, revision, err := s.payments.lock(ctx, tx)
	if err != nil {
		return err
	}
	if epoch != p.Security.Epoch || epoch != p.Finance.Epoch || revision != p.Finance.Revision {
		return live.ErrRecovery
	}
	if err = exportSecurityCurrent(ctx, tx, p.Security); err != nil {
		return err
	}
	return learningFinanceCurrent(ctx, tx, p.Finance)
}

func attendanceJournal(o liveOperation) (attendance.JournalRef, error) {
	if o.State != "confirmed" || scheduleRejected(o) {
		return attendance.JournalRef{}, live.ErrRecovery
	}
	if _, err := operationAuthority(o); err != nil {
		return attendance.JournalRef{}, err
	}
	return attendance.JournalRef{OperationID: o.ID, IntentSHA256: hex.EncodeToString(hashBytes(o.Intent)), ReceiptSHA256: hex.EncodeToString(hashBytes(liveReceipt(o))), SourceEpoch: o.Epoch}, nil
}

func attendanceJournalAt(ctx context.Context, tx pgx.Tx, id string) (attendance.JournalRef, error) {
	o, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", id))
	if err != nil {
		return attendance.JournalRef{}, err
	}
	return attendanceJournal(o)
}

func attendanceError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, live.ErrValidation):
		return attendance.ErrValidation
	case errors.Is(err, live.ErrConflict):
		return attendance.ErrConflict
	case errors.Is(err, pgx.ErrNoRows), errors.Is(err, live.ErrNotFound):
		return attendance.ErrNotFound
	default:
		return err
	}
}
