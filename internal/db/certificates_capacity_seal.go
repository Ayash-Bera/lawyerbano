package db

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type certificateEnrollmentOrigin struct {
	Enrollment certificates.Enrollment
	InvoiceID  string
	Operation  string
	Payload    []byte
}

type certificateEnrollmentCut struct {
	store   *CertificateStore
	change  certificates.Change
	actor   string
	finance financialHistory
	origins []certificateEnrollmentOrigin
	anchors []string
}

func (s *CertificateStore) prepareCertificateEnrollmentCut(ctx context.Context, actor string, change certificates.Change) (*certificateEnrollmentCut, error) {
	if s == nil || s.pool == nil || s.accounts == nil || s.payments == nil || s.payments.pool != s.pool || s.payments.accounts != s.accounts || s.payments.journal == nil {
		return nil, certificates.ErrUnavailable
	}
	if change.Validate() != nil || change.Kind != "finalize" || !certificateCapacityUUID(actor) {
		return nil, certificates.ErrValidation
	}
	history, err := s.payments.verifiedHistory(ctx)
	if err != nil {
		return nil, err
	}
	origins, err := certificateEnrollmentOrigins(history, change.BatchID)
	if err != nil {
		return nil, err
	}
	accounts := map[string]bool{actor: true}
	for _, origin := range origins {
		accounts[origin.Enrollment.StudentID] = true
	}
	if len(accounts) > 500 {
		return nil, certificates.ErrUnavailable
	}
	cut := &certificateEnrollmentCut{store: s, change: change, actor: actor, finance: history, origins: origins, anchors: make([]string, 0, len(accounts))}
	for account := range accounts {
		cut.anchors = append(cut.anchors, account)
	}
	sort.Strings(cut.anchors)
	_, err = withCertificateTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (struct{}, error) {
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, cut.checkAt(ctx, tx)
	})
	if err != nil {
		return nil, err
	}
	return cut, nil
}

// Membership comes from original capture effects, so a missing projection cannot
// silently reduce the reserved graph. This cut does not authorize admission.
func certificateEnrollmentOrigins(history financialHistory, batch string) ([]certificateEnrollmentOrigin, error) {
	origins := []certificateEnrollmentOrigin{}
	orders, students := map[string]bool{}, map[string]bool{}
	for _, op := range history.Operations {
		if op.State != "confirmed" || op.Epoch != history.Epoch {
			return nil, certificates.ErrRecovery
		}
		if op.Kind != "payment_observe" {
			continue
		}
		var result financialResult
		if json.Unmarshal(op.Result, &result) != nil {
			return nil, certificates.ErrRecovery
		}
		if result.Error != "" {
			continue
		}
		var receipt struct {
			Outbox []json.RawMessage `json:"outbox"`
		}
		if json.Unmarshal(result.Data, &receipt) != nil || len(receipt.Outbox) != 0 && len(receipt.Outbox) != 2 {
			return nil, certificates.ErrRecovery
		}
		kinds := map[string]bool{}
		for _, raw := range receipt.Outbox {
			var effect struct {
				ID    string                 `json:"effect_id"`
				Order string                 `json:"order_id"`
				Kind  string                 `json:"kind"`
				Hash  string                 `json:"snapshot_hash"`
				Quote checkout.QuoteSnapshot `json:"quote"`
			}
			if json.Unmarshal(raw, &effect) != nil || (effect.Kind != "invoice" && effect.Kind != "purchase_notification") || kinds[effect.Kind] || effect.Order != op.OrderID || !certificateCapacityUUID(effect.Order) || effect.Quote.Quote.StudentID != op.ActorID || !certificateCapacityUUID(op.ActorID) || !certificateCapacityUUID(effect.Quote.Quote.BatchID) || effect.Hash != certificateHash(certificateJSON(effect.Quote)) || effect.ID != uuid.NewSHA1(uuid.NameSpaceOID, []byte("purchase:"+op.OrderID+":"+effect.Kind)).String() {
				return nil, certificates.ErrRecovery
			}
			kinds[effect.Kind] = true
			if effect.Kind != "invoice" || effect.Quote.Quote.BatchID != batch {
				continue
			}
			if orders[effect.Order] || students[op.ActorID] || len(origins) >= 500 {
				return nil, certificates.ErrRecovery
			}
			orders[effect.Order], students[op.ActorID] = true, true
			origins = append(origins, certificateEnrollmentOrigin{
				Enrollment: certificates.Enrollment{ID: effect.Order, OrderID: effect.Order, BatchID: batch, StudentID: op.ActorID, CaptureSHA256: certificateHash(raw)},
				InvoiceID:  effect.ID, Operation: op.ID, Payload: bytes.Clone(raw),
			})
		}
	}
	sort.Slice(origins, func(i, j int) bool { return origins[i].Enrollment.ID < origins[j].Enrollment.ID })
	return origins, nil
}

// The caller holds the common security root before collecting these anchors.
// No account or resource locks are acquired here or after the returned set.
func (cut *certificateEnrollmentCut) AnchorIDsTx(ctx context.Context, tx pgx.Tx) ([]string, error) {
	if err := cut.checkAt(ctx, tx); err != nil {
		return nil, err
	}
	return append([]string{}, cut.anchors...), nil
}

// The common proof must retain all guards and current authority through the
// reservation transaction. A graph is not a capacity permit.
func (cut *certificateEnrollmentCut) GraphAt(ctx context.Context, tx pgx.Tx, sourceEpoch int64, generation uint64) (certificateCapacityGraph, error) {
	if err := cut.checkAt(ctx, tx); err != nil {
		return certificateCapacityGraph{}, err
	}
	if sourceEpoch != cut.finance.Epoch {
		return certificateCapacityGraph{}, certificates.ErrRecovery
	}
	members := make([]certificates.Enrollment, len(cut.origins))
	for i, origin := range cut.origins {
		members[i] = origin.Enrollment
	}
	return buildCertificateCapacityGraph(certificateCapacityInput{Change: cut.change, ActorID: cut.actor, SourceEpoch: sourceEpoch, ChannelGeneration: generation, Enrollments: members, FinalizationID: cut.change.Key})
}

func (cut *certificateEnrollmentCut) checkAt(ctx context.Context, tx pgx.Tx) error {
	if cut == nil || cut.store == nil || cut.origins == nil || tx == nil {
		return certificates.ErrRecovery
	}
	current, err := financialHistoryAt(ctx, tx, "")
	if err != nil {
		return err
	}
	if !sameRecoveryHistory(current, cut.finance) {
		return certificates.ErrRecovery
	}
	var exists bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.batches WHERE id=$1)", cut.change.BatchID).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return certificates.ErrNotFound
	}
	rows, err := tx.Query(ctx, `SELECT order_id,student_id,batch_id FROM app.purchase_enrollments WHERE batch_id=$1 ORDER BY order_id LIMIT 501`, cut.change.BatchID)
	if err != nil {
		return err
	}
	i := 0
	for rows.Next() {
		var order, student, batch string
		if err = rows.Scan(&order, &student, &batch); err != nil {
			rows.Close()
			return err
		}
		if i >= len(cut.origins) || order != cut.origins[i].Enrollment.ID || student != cut.origins[i].Enrollment.StudentID || batch != cut.origins[i].Enrollment.BatchID {
			rows.Close()
			return certificates.ErrRecovery
		}
		i++
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if i != len(cut.origins) {
		return certificates.ErrRecovery
	}
	rows, err = tx.Query(ctx, `SELECT p.id,p.order_id,p.operation_id,CASE WHEN octet_length(p.payload)<=131072 THEN p.payload END FROM app.purchase_outbox p JOIN app.checkout_orders o ON o.id=p.order_id WHERE o.batch_id=$1 AND p.kind='invoice' ORDER BY p.order_id LIMIT 501`, cut.change.BatchID)
	if err != nil {
		return err
	}
	i = 0
	for rows.Next() {
		var id, order, operation string
		var payload []byte
		if err = rows.Scan(&id, &order, &operation, &payload); err != nil {
			rows.Close()
			return err
		}
		if i >= len(cut.origins) || id != cut.origins[i].InvoiceID || order != cut.origins[i].Enrollment.ID || operation != cut.origins[i].Operation || !bytes.Equal(payload, cut.origins[i].Payload) {
			rows.Close()
			return certificates.ErrRecovery
		}
		i++
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if i != len(cut.origins) {
		return certificates.ErrRecovery
	}
	for _, origin := range cut.origins {
		if err = ctx.Err(); err != nil {
			return err
		}
		enrollment, err := certificatePurchaseAt(ctx, tx, origin.Enrollment.ID, cut.change.BatchID)
		if err != nil {
			return err
		}
		if enrollment != origin.Enrollment {
			return certificates.ErrRecovery
		}
	}
	current, err = financialHistoryAt(ctx, tx, "")
	if err != nil {
		return err
	}
	if !sameRecoveryHistory(current, cut.finance) {
		return certificates.ErrRecovery
	}
	return ctx.Err()
}
