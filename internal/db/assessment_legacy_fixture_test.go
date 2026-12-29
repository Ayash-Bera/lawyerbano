package db

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// These test-only writers preserve the original v1 receipt shapes and journal protocol.
func SeedLegacyAssessmentForTest(ctx context.Context, s *AssessmentStore, session identity.Session, offer, choice string) (string, assessments.Order, error) {
	id, err := SeedLegacyBoundAssessmentForTest(ctx, s, session, offer)
	if err != nil {
		return id, assessments.Order{}, err
	}
	return SeedLegacyAssessmentOrderForTest(ctx, s, session, id, choice)
}

func SeedLegacyBoundAssessmentForTest(ctx context.Context, s *AssessmentStore, session identity.Session, offer string) (string, error) {
	id, bind := uuid.NewString(), uuid.NewString()
	_, err := s.change(ctx, session, bind, "assessment_bind", "", struct {
		ID      string
		Browser []byte
	}{id, hashBytes([]byte("legacy-browser-fixture"))}, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		o, e := s.offerAt(ctx, tx, offer, false)
		if e != nil {
			return nil, e
		}
		b, e := s.bankAt(ctx, tx, o)
		if e != nil {
			return nil, e
		}
		answers := []assessments.Answer{}
		for _, q := range b.Questions {
			answers = append(answers, assessments.Answer{QuestionID: q.ID, OptionID: q.CorrectOptionID})
		}
		result, e := assessments.Score(b, answers, o.PassPercent)
		if e != nil {
			return nil, e
		}
		var now time.Time
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); e != nil {
			return nil, e
		}
		deadline := now.Add(time.Duration(o.DurationSeconds) * time.Second)
		_, e = tx.Exec(ctx, `INSERT INTO app.assessment_attempts(id,browser_hash,offer_id,request_hash,name,answers,revision,status,started_at,deadline_at,result,account_id,bind_operation_id) VALUES($1,$2,$3,$2,'Legacy paid learner',$4,3,'submitted',$5,$6,$7,$8,$9)`, id, hashBytes([]byte("legacy-browser-fixture")), offer, assessmentText(answers), now, deadline, assessmentText(result), session.Account.ID, bind)
		return assessmentBinding{AttemptID: id, AccountID: session.Account.ID, OfferID: offer, Name: "Legacy paid learner", Result: result, Answers: answers, StartedAt: now, DeadlineAt: deadline}, e
	})
	return id, err
}

func SeedLegacyAssessmentOrderForTest(ctx context.Context, s *AssessmentStore, session identity.Session, id, choice string) (string, assessments.Order, error) {
	key := uuid.NewString()
	_, err := s.change(ctx, session, key, "assessment_order", key, struct {
		ChoiceID    string `json:"choice_id"`
		AttemptID   string `json:"attempt_id"`
		AcceptTerms bool   `json:"accept_terms"`
	}{choice, id, true}, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		c, e := s.choiceAt(ctx, tx, choice, true)
		if e != nil {
			return nil, e
		}
		created := assessmentOrderCreated{ID: key, AccountID: session.Account.ID, AttemptID: id, Merchant: s.payments.options.MerchantContext, Receipt: "a_" + strings.ReplaceAll(key, "-", ""), Choice: c}
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp(),epoch FROM app.recovery_barrier WHERE singleton").Scan(&created.CreatedAt, &created.Epoch); e != nil {
			return nil, e
		}
		created.ExpiresAt = created.CreatedAt.Add(20 * time.Minute)
		_, e = tx.Exec(ctx, `INSERT INTO app.assessment_orders(id,account_id,choice_id,attempt_id,snapshot,merchant_context,receipt,created_at,expires_at,change_operation_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$1)`, key, session.Account.ID, c.ID, id, assessmentText(c), created.Merchant, created.Receipt, created.CreatedAt, created.ExpiresAt)
		if e != nil {
			return nil, e
		}
		for _, item := range c.Items {
			if _, e = tx.Exec(ctx, "INSERT INTO app.assessment_order_items(order_id,offer_id,title,amount_paise) VALUES($1,$2,$3,$4)", key, item.OfferID, item.Title, item.AmountPaise); e != nil {
				return nil, e
			}
		}
		return created, nil
	})
	if err != nil {
		return id, assessments.Order{}, err
	}
	o, err := s.Order(ctx, session, key)
	return id, o, err
}

func IssueLegacyAssessmentForTest(ctx context.Context, s *AssessmentStore, session identity.Session, id, order string) (assessments.Certificate, error) {
	key := uuid.NewString()
	data, err := s.change(ctx, session, key, "assessment_issue", "", struct{ AttemptID string }{id}, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		a, e := s.attemptAt(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		o, e := s.orderAt(ctx, tx, order)
		if e != nil {
			return nil, e
		}
		if a.AccessOrder != "" || a.Owner != session.Account.ID || a.View.Result == nil || !a.View.Result.Passed || o.Created.AccountID != a.Owner || o.View.Status != "paid" {
			return nil, assessments.ErrConflict
		}
		title := ""
		for _, i := range o.Created.Choice.Items {
			if i.OfferID == a.View.OfferID {
				title = i.Title
			}
		}
		if title == "" {
			return nil, assessments.ErrConflict
		}
		c := assessmentCertificateReceipt{ID: key, AccountID: a.Owner, OfferID: a.View.OfferID, OrderID: order, AttemptID: id, Name: a.View.Name, Title: title}
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&c.IssuedAt); e != nil {
			return nil, e
		}
		_, e = tx.Exec(ctx, `INSERT INTO app.assessment_certificates(id,account_id,offer_id,order_id,attempt_id,name,title,issued_at,operation_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$1)`, key, c.AccountID, c.OfferID, order, id, c.Name, c.Title, c.IssuedAt)
		return c, e
	})
	if err != nil {
		return assessments.Certificate{}, err
	}
	var c assessmentCertificateReceipt
	if err = json.Unmarshal(data, &c); err != nil {
		return assessments.Certificate{}, err
	}
	return s.Certificate(ctx, session, c.ID)
}
