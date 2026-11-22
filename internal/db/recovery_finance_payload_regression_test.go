package db_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

func TestRecoveryLegacyLargeReportSQL(t *testing.T) {
	if os.Getenv("TEST_RECOVERY_PROOF") != "1" {
		t.Skip("explicit disposable proof lane required")
	}
	f, sa := reportFixture(t)
	id := requestReport(t, f, sa)
	c := reportCollection()
	c.Disputes[0].Evidence = &payments.DisputeEvidence{}
	for range 110 {
		c.Disputes[0].Evidence.Documents = append(c.Disputes[0].Evidence.Documents, payments.DisputeDocumentGroup{Kind: strings.Repeat("ব", 200), DocumentIDs: []string{}})
	}
	body, err := json.Marshal(c)
	if err != nil || len(body) <= 64<<10 || len(body) > 96<<10 || finance.ValidateReportCollection(c) != nil {
		t.Fatal("invalid large report fixture", len(body), err)
	}
	if err = f.store.RecordReconciliation(f.ctx, id, c); err != nil {
		t.Fatal("valid bounded report rejected", len(body), err)
	}
	if err = f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("large report lost journal proof", err)
	}
}
