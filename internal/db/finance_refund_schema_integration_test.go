package db_test

import (
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDisposableRefundDispatchApprovalBinding(t *testing.T) {
	f := newFinanceFixture(t)
	o := f.order(t)
	for _, tc := range []struct {
		name, decision, treatment string
		other                     bool
		revision, amount          int64
		valid                     bool
	}{
		{"matching", "approve", "retain", false, 2, 100, true},
		{"other refund", "approve", "retain", true, 2, 100, false},
		{"rejected", "reject", "retain", false, 2, 100, false},
		{"wrong revision", "approve", "retain", false, 3, 100, false},
		{"wrong amount", "approve", "retain", false, 2, 200, false},
		{"wrong treatment", "approve", "revoke", false, 2, 100, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := f.pool.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(f.ctx)
			first, other, approval := uuid.NewString(), uuid.NewString(), uuid.NewString()
			for _, id := range []string{first, other, approval} {
				if _, err := tx.Exec(f.ctx, `INSERT INTO app.financial_operations(id,kind,actor_id,order_id,epoch,request_hash,intent_body) VALUES($1,'refund_fixture',$2,$3,1,$4,$5)`, id, f.session.Account.ID, o.Order.ID, make([]byte, 32), []byte(`{}`)); err != nil {
					t.Fatal(err)
				}
			}
			for _, id := range []string{first, other} {
				if _, err := tx.Exec(f.ctx, `INSERT INTO app.refund_cases(id,order_id,requester_id,policy_version_id,reason,change_operation_id,last_operation_id) VALUES($1,$2,$3,$4,'Local schema test',$1,$1)`, id, o.Order.ID, f.session.Account.ID, o.Order.Quote.PolicyVersionID); err != nil {
					t.Fatal(err)
				}
			}
			approvedCase := first
			if tc.other {
				approvedCase = other
			}
			var amount, treatment any = int64(100), "retain"
			if tc.decision == "reject" {
				amount, treatment = nil, nil
			}
			if _, err := tx.Exec(f.ctx, `INSERT INTO app.refund_decisions(id,refund_id,actor_id,decision,amount_paise,access_treatment,reason,revision) VALUES($1,$2,$3,$4,$5,$6,'Local schema decision',2)`, approval, approvedCase, f.session.Account.ID, tc.decision, amount, treatment); err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(f.ctx, `INSERT INTO app.refund_dispatches(refund_id,approval_operation_id,approval_revision,merchant_context,payment_id,idempotency_key,receipt,amount_paise,currency,access_treatment,payload,payload_hash) VALUES($1,$2,$3,'acc_test:test','pay_local',$4,$4,$5,'INR',$6,$7,$8)`, first, approval, tc.revision, uuid.NewString(), tc.amount, tc.treatment, []byte(`{}`), make([]byte, 32))
			if tc.valid {
				if err != nil {
					t.Fatal("matching approval rejected", err)
				}
				var count int
				if err := tx.QueryRow(f.ctx, "SELECT count(*) FROM app.refund_dispatches WHERE refund_id=$1", first).Scan(&count); err != nil || count != 1 {
					t.Fatal("matching dispatch missing", count, err)
				}
			} else {
				var pgerr *pgconn.PgError
				if !errors.As(err, &pgerr) || pgerr.Code != "23514" {
					t.Fatal("mismatched approval accepted or wrong denial", err)
				}
			}
		})
	}
	var count int
	if err := f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.refund_dispatches").Scan(&count); err != nil || count != 0 {
		t.Fatal("test transaction residue", count, err)
	}
	if err := f.store.CheckHistory(f.ctx); err != nil {
		t.Fatal("denied inserts changed history", err)
	}
}
