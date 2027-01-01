package db

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/workbookinvoice"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type assessmentDocumentMail struct {
	DocumentID, ProviderBinding string
	Request                     announcements.SendRequest
	CreatedAt, ExpiresAt        time.Time
}
type assessmentDocumentMailResult struct {
	DocumentID, State, ProviderID string
	Revision                      int64
}

func (s *AssessmentStore) documentMailAt(ctx context.Context, tx pgx.Tx, d assessmentDocument) (out assessmentDocumentMail, err error) {
	var raw []byte
	var op string
	err = tx.QueryRow(ctx, "SELECT body,operation_id FROM app.assessment_document_mail WHERE document_id=$1", d.Snapshot.DocumentID).Scan(&raw, &op)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, assessments.ErrNotFound
	}
	if err != nil {
		return
	}
	expected, e := workbookinvoice.EmailRequest(d.Snapshot, d.AccountID, d.AppOrigin)
	if e != nil {
		return out, checkout.ErrRecovery
	}
	if json.Unmarshal(raw, &out) != nil || out.DocumentID != d.Snapshot.DocumentID || out.ProviderBinding == "" || !out.ExpiresAt.Equal(out.CreatedAt.Add(announcements.DeliveryHorizon)) || !sameAssessmentJSON(assessmentJSON(out.Request), assessmentJSON(expected)) {
		return out, checkout.ErrRecovery
	}
	return out, assessmentReceipt(ctx, tx, op, "assessment_document_mail", out)
}
func (s *AssessmentStore) documentMailResultAt(ctx context.Context, tx pgx.Tx, d assessmentDocument) (out assessmentDocumentMailResult, err error) {
	records, err := assessmentRecords(ctx, tx, d.OrderID, "assessment_document_mail_result")
	if err != nil {
		return out, err
	}
	updates := []assessmentDocumentMailResult{}
	for _, record := range records {
		var r assessmentDocumentMailResult
		if json.Unmarshal(record.Data, &r) != nil || !canonicalID(r.DocumentID) || r.Revision < 1 || r.State != "sent" && r.State != "failed" || r.State == "sent" && !canonicalID(r.ProviderID) || r.State == "failed" && r.ProviderID != "" {
			return out, checkout.ErrRecovery
		}
		if r.DocumentID != d.Snapshot.DocumentID {
			continue
		}
		updates = append(updates, r)
	}
	sort.Slice(updates, func(i, j int) bool { return updates[i].Revision < updates[j].Revision })
	for _, r := range updates {
		if r.Revision != out.Revision+1 || out.State == "sent" {
			return out, checkout.ErrRecovery
		}
		out = r
	}
	if out.State != "" {
		_, err = s.documentMailAt(ctx, tx, d)
	}
	return
}
func (s *AssessmentStore) documentOwnerCurrentAt(ctx context.Context, tx pgx.Tx, d assessmentDocument) error {
	if err := lockAnchors(ctx, tx, false, d.AccountID); err != nil {
		return err
	}
	var allowed bool
	if err := tx.QueryRow(ctx, "SELECT role='student' AND email_verified AND NOT blocked AND security_pending IS NULL FROM app.accounts WHERE id=$1 FOR UPDATE", d.AccountID).Scan(&allowed); err != nil {
		return err
	}
	if !allowed {
		return assessments.ErrAccess
	}
	return nil
}
func (s *AssessmentStore) DeliverAssessmentDocument(ctx context.Context, id string, sender announcements.Sender) error {
	if !canonicalID(id) {
		return assessments.ErrValidation
	}
	if sender == nil || sender.Binding() == "" || s.invoices == nil || !s.invoices.DeliveryEnabled {
		return assessments.ErrUnavailable
	}
	var d assessmentDocument
	err := s.read(ctx, func(ctx context.Context, tx pgx.Tx) error { var e error; d, e = s.documentAt(ctx, tx, id); return e })
	if err != nil {
		return err
	}
	key := uuid.NewSHA1(uuid.NameSpaceOID, []byte("assessment-document-mail:v1:"+id)).String()
	_, err = s.payments.critical(ctx, key, "assessment_document_mail", d.AccountID, d.OrderID, struct{ DocumentID, ProviderBinding string }{id, sender.Binding()}, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		ctx = context.WithValue(ctx, assessmentOperationContext{}, key)
		current, e := s.documentAt(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		if e = s.documentOwnerCurrentAt(ctx, tx, current); e != nil {
			return nil, e
		}
		r, e := s.documentResultAt(ctx, tx, current)
		if e != nil {
			return nil, e
		}
		if r.Artifact == nil {
			return nil, assessments.ErrUnavailable
		}
		request, e := workbookinvoice.EmailRequest(current.Snapshot, current.AccountID, current.AppOrigin)
		if e != nil {
			return nil, e
		}
		var now time.Time
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); e != nil {
			return nil, e
		}
		mail := assessmentDocumentMail{DocumentID: id, ProviderBinding: sender.Binding(), Request: request, CreatedAt: now, ExpiresAt: now.Add(announcements.DeliveryHorizon)}
		_, e = tx.Exec(ctx, "INSERT INTO app.assessment_document_mail(document_id,operation_id,body) VALUES($1,$2,$3)", id, key, assessmentText(mail))
		return mail, e
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, announcements.DeliveryTimeout)
	defer cancel()
	var providerID string
	var sendErr error
	var alreadySent bool
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		current, e := s.documentAt(ctx, tx, id)
		if e != nil {
			return e
		}
		if e = s.documentOwnerCurrentAt(ctx, tx, current); e != nil {
			return e
		}
		r, e := s.documentMailResultAt(ctx, tx, current)
		if e != nil {
			return e
		}
		if r.State == "sent" {
			alreadySent = true
			return nil
		}
		mail, e := s.documentMailAt(ctx, tx, current)
		if e != nil {
			return e
		}
		var now time.Time
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); e != nil {
			return e
		}
		if mail.ProviderBinding != sender.Binding() || !now.Before(mail.ExpiresAt) {
			return assessments.ErrUnavailable
		}
		providerID, sendErr = sender.Send(ctx, mail.Request)
		if sendErr == nil && !canonicalID(providerID) {
			sendErr = announcements.ErrDelivery
		}
		return nil
	})
	if err != nil {
		return err
	}
	if alreadySent {
		return nil
	}
	state := "sent"
	if sendErr != nil {
		state = "failed"
		providerID = ""
	}
	recordKey := uuid.NewString()
	_, err = s.payments.critical(ctx, recordKey, "assessment_document_mail_result", d.AccountID, d.OrderID, struct{ DocumentID, State, ProviderID string }{id, state, providerID}, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		ctx = context.WithValue(ctx, assessmentOperationContext{}, recordKey)
		current, e := s.documentAt(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		prior, e := s.documentMailResultAt(ctx, tx, current)
		if e != nil {
			return nil, e
		}
		if prior.State == "sent" {
			return nil, assessments.ErrConflict
		}
		if _, e = s.documentMailAt(ctx, tx, current); e != nil {
			return nil, e
		}
		result := assessmentDocumentMailResult{DocumentID: id, State: state, ProviderID: providerID, Revision: prior.Revision + 1}
		_, e = tx.Exec(ctx, "INSERT INTO app.assessment_document_mail_results(operation_id,document_id,body) VALUES($1,$2,$3)", recordKey, id, assessmentText(result))
		return result, e
	})
	if err != nil {
		return err
	}
	return sendErr
}
