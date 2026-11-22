package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type notificationSource struct {
	ID, EventID, OperationID, ResourceID string
	Kind                                 notifications.SourceKind
	Category                             notifications.Category
	Revision                             uint64
	Hash                                 []byte
	At                                   time.Time
}

func notificationPurchaseAt(ctx context.Context, tx pgx.Tx, event, account string, p learningProof) (notificationSource, error) {
	s := notificationSource{EventID: event, Kind: notifications.PurchaseEffect, Category: notifications.Operational, Revision: 1}
	s.ID = uuid.NewSHA1(uuid.NameSpaceOID, []byte("notification-source:v1:purchase_effect:"+event)).String()
	var payload []byte
	err := tx.QueryRow(ctx, `SELECT order_id,operation_id,payload,created_at FROM app.purchase_outbox WHERE id=$1 AND kind='purchase_notification'`, event).Scan(&s.ResourceID, &s.OperationID, &payload, &s.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, notifications.ErrNotFound
	}
	if err != nil {
		return s, err
	}
	if len(payload) > 16<<10 {
		return s, notifications.ErrUnavailable
	}
	o, err := loadOrder(ctx, tx, s.ResourceID, true)
	if err != nil {
		return s, err
	}
	var owner string
	if err = tx.QueryRow(ctx, "SELECT student_id FROM app.checkout_orders WHERE id=$1", s.ResourceID).Scan(&owner); err != nil {
		return s, err
	}
	if owner != account || o.Snapshot.Quote.StudentID != account {
		return s, notifications.ErrNotFound
	}
	if !o.Confirmed || o.Epoch != p.Finance.Epoch || !o.State.Financial.Captured {
		return s, notifications.ErrUnavailable
	}
	op, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", s.OperationID))
	if err != nil {
		return s, err
	}
	if op.Kind != "payment_observe" || op.ActorID != account {
		return s, notifications.ErrUnavailable
	}
	if _, err = learningReceiptRequest(op, o); err != nil {
		return s, err
	}
	var result financialResult
	var receipt struct {
		Outbox      []json.RawMessage            `json:"outbox"`
		Observation payments.VerifiedObservation `json:"observation"`
	}
	if json.Unmarshal(op.Result, &result) != nil || result.Error != "" || json.Unmarshal(result.Data, &receipt) != nil {
		return s, notifications.ErrUnavailable
	}
	bound := 0
	for _, raw := range receipt.Outbox {
		if bytes.Equal(raw, payload) {
			bound++
		}
	}
	var effect struct {
		ID    string                 `json:"effect_id"`
		Order string                 `json:"order_id"`
		Kind  string                 `json:"kind"`
		Hash  string                 `json:"snapshot_hash"`
		Quote checkout.QuoteSnapshot `json:"quote"`
		State payments.PurchaseState `json:"state"`
	}
	if bound != 1 || json.Unmarshal(payload, &effect) != nil || effect.ID != event || effect.Order != s.ResourceID || effect.Kind != "purchase_notification" || effect.Hash != o.SnapshotHash || hex.EncodeToString(hashBytes(scheduleJSON(effect.Quote))) != o.SnapshotHash || !effect.State.Financial.Captured || effect.State.Financial.CapturedPaymentID != o.State.Financial.CapturedPaymentID || effect.State.Financial.CapturedTotal != o.State.Financial.CapturedTotal || effect.State.Financial.CapturedTotal.AmountPaise != o.Snapshot.Quote.TotalPaise {
		return s, notifications.ErrUnavailable
	}
	if event != uuid.NewSHA1(uuid.NameSpaceOID, []byte("purchase:"+s.ResourceID+":purchase_notification")).String() {
		return s, notifications.ErrUnavailable
	}
	var observation []byte
	if err = tx.QueryRow(ctx, "SELECT observation FROM app.payment_observations WHERE id=$1 AND order_id=$2", s.OperationID, s.ResourceID).Scan(&observation); err != nil {
		return s, err
	}
	var observed payments.VerifiedObservation
	if json.Unmarshal(observation, &observed) != nil || !bytes.Equal(scheduleJSON(observed), scheduleJSON(receipt.Observation)) || !observed.Payment.Captured || observed.Payment.ID != effect.State.Financial.CapturedPaymentID || observed.Payment.Total != effect.State.Financial.CapturedTotal || observed.Payment.MerchantContext != o.Snapshot.MerchantContext {
		return s, notifications.ErrUnavailable
	}
	var winning bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.purchase_enrollments WHERE order_id=$1 AND student_id=$2 AND batch_id=$3 AND payment_id=$4)", s.ResourceID, account, o.Snapshot.Quote.BatchID, observed.Payment.ID).Scan(&winning); err != nil {
		return s, err
	}
	if !winning {
		return s, notifications.ErrUnavailable
	}
	original, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", s.ResourceID))
	if err != nil {
		return s, err
	}
	if err = learningOriginalPurchase(original, o); err != nil {
		return s, err
	}
	s.Hash = hashBytes(scheduleJSON(struct {
		Kind                    notifications.SourceKind
		Event, Operation, Order string
		Payload                 []byte
	}{s.Kind, event, s.OperationID, s.ResourceID, payload}))
	return s, nil
}

func (s *NotificationStore) sourceAt(ctx context.Context, tx pgx.Tx, kind notifications.SourceKind, event, account string, p learningProof) (notificationSource, error) {
	if kind == notifications.PurchaseEffect {
		return notificationPurchaseAt(ctx, tx, event, account, p)
	}
	if kind == notifications.AnnouncementPublication {
		return notificationAnnouncementAt(ctx, tx, event, account, p)
	}
	return notificationSource{}, notifications.ErrUnavailable
}
