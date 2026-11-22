package db_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

type recoveryHistoryRewriteJournal struct {
	recovery.EvidenceJournal
	rewrite func()
}

func (j recoveryHistoryRewriteJournal) Verify(ctx context.Context, epoch int64, records []recovery.Evidence) error {
	if err := j.EvidenceJournal.Verify(ctx, epoch, records); err != nil {
		return err
	}
	j.rewrite()
	return nil
}

func TestRecoveryFinanceHistoryBytesSQL(t *testing.T) {
	if os.Getenv("TEST_RECOVERY_PROOF") != "1" {
		t.Skip("explicit disposable proof lane required")
	}
	f := newFinanceFixture(t)
	f.order(t)
	j := recoveryHistoryRewriteJournal{EvidenceJournal: f.journal, rewrite: func() {
		if _, err := f.owner.Exec(f.ctx, "UPDATE app.financial_operations SET actor_id=NULL"); err != nil {
			t.Fatal(err)
		}
	}}
	s := db.NewPaymentStore(f.pool, f.accounts, j, db.PaymentOptions{})
	if err := s.CheckHistory(f.ctx); !errors.Is(err, checkout.ErrRecovery) {
		t.Fatal("changed original rows accepted with unchanged epoch/revision", err)
	}
}
