package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

type AssessmentStore struct {
	payments   *PaymentStore
	production bool
	resources  *AttachmentStore
	invoices   *AssessmentInvoiceOptions
}
type assessmentOperationContext struct{}

func NewAssessmentStore(p *PaymentStore, production bool) *AssessmentStore {
	return &AssessmentStore{payments: p, production: production}
}

func (s *AssessmentStore) SetResourceStore(resources *AttachmentStore) { s.resources = resources }

func (s *AssessmentStore) read(ctx context.Context, fn func(context.Context, pgx.Tx) error) error {
	if s == nil || s.payments == nil {
		return assessments.ErrUnavailable
	}
	p, err := s.payments.prepareReviewProof(ctx, "")
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.payments.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := s.payments.lock(ctx, tx); err != nil {
			return err
		}
		if err := checkReviewProofCurrent(ctx, tx, p); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
}
func (s *AssessmentStore) actor(ctx context.Context, tx pgx.Tx, session identity.Session, staff bool) error {
	if !canonicalID(session.Account.ID) {
		return identity.ErrUnauthenticated
	}
	if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
		return err
	}
	a, err := s.payments.accounts.currentActor(ctx, tx, session, false)
	if err != nil {
		return err
	}
	if staff {
		if a.Role != "super_admin" {
			return identity.ErrForbidden
		}
	} else if a.Role != "student" || !a.EmailVerified {
		return identity.ErrForbidden
	}
	return nil
}
func (s *AssessmentStore) change(ctx context.Context, session identity.Session, key, kind, order string, body any, staff bool, apply func(context.Context, pgx.Tx) (any, error)) (json.RawMessage, error) {
	if s == nil || s.payments == nil {
		return nil, assessments.ErrUnavailable
	}
	return s.payments.criticalReview(ctx, key, kind, session, order, nil, body, nil, func(ctx context.Context, tx pgx.Tx) (any, error) {
		return apply(context.WithValue(ctx, assessmentOperationContext{}, key), tx)
	}, func(ctx context.Context, tx pgx.Tx, _ financialAuthorityPhase) error {
		return s.actor(ctx, tx, session, staff)
	})
}
func assessmentJSON(v any) []byte { b, _ := json.Marshal(v); return b }
func assessmentText(v any) string { return string(assessmentJSON(v)) }
func assessmentMissing(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return assessments.ErrNotFound
	}
	return err
}
func assessmentReceipt(ctx context.Context, tx pgx.Tx, id, kind string, want any) error {
	o, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", id))
	if err != nil {
		return err
	}
	if o.Kind != kind || validateCertificateReadFinancialOriginal(o) != nil {
		return checkout.ErrRecovery
	}
	var result financialResult
	if json.Unmarshal(o.Result, &result) != nil || result.Error != "" || !sameAssessmentJSON(result.Data, assessmentJSON(want)) {
		return checkout.ErrRecovery
	}
	return nil
}
func sameAssessmentJSON(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && sameRecoveryHistory(x, y)
}
func (s *AssessmentStore) offerAt(ctx context.Context, tx pgx.Tx, id string, published bool) (assessments.Offer, error) {
	var o assessments.Offer
	var raw []byte
	var op string
	err := tx.QueryRow(ctx, "SELECT body,operation_id FROM app.assessment_offers WHERE id=$1", id).Scan(&raw, &op)
	if err != nil {
		return o, assessmentMissing(err)
	}
	if json.Unmarshal(raw, &o) != nil || o.Validate() != nil || o.ID != id {
		return o, checkout.ErrRecovery
	}
	if err = assessmentReceipt(ctx, tx, op, "assessment_draft", assessments.Draft{Offer: &o}); err != nil {
		return o, err
	}
	if published {
		err = s.publicationAt(ctx, tx, "offer", id)
		if o.Nonproduction && s.production {
			err = assessments.ErrNotFound
		}
	}
	return o, err
}
func (s *AssessmentStore) bankAt(ctx context.Context, tx pgx.Tx, o assessments.Offer) (assessments.Bank, error) {
	var b assessments.Bank
	var raw []byte
	var op string
	if err := tx.QueryRow(ctx, "SELECT body,operation_id FROM app.assessment_banks WHERE id=$1", o.BankID).Scan(&raw, &op); err != nil {
		return b, err
	}
	if json.Unmarshal(raw, &b) != nil || b.ValidateOffer(o) != nil {
		return b, checkout.ErrRecovery
	}
	return b, assessmentReceipt(ctx, tx, op, "assessment_draft", assessments.Draft{Bank: &b})
}
func (s *AssessmentStore) choiceAt(ctx context.Context, tx pgx.Tx, id string, published bool) (assessments.Choice, error) {
	var c assessments.Choice
	var raw []byte
	var op string
	err := tx.QueryRow(ctx, "SELECT body,operation_id FROM app.assessment_choices WHERE id=$1", id).Scan(&raw, &op)
	if err != nil {
		return c, assessmentMissing(err)
	}
	if json.Unmarshal(raw, &c) != nil || c.Validate() != nil || c.ID != id {
		return c, checkout.ErrRecovery
	}
	if err = assessmentReceipt(ctx, tx, op, "assessment_draft", assessments.Draft{Choice: &c}); err != nil {
		return c, err
	}
	if published {
		err = s.publicationAt(ctx, tx, "choice", id)
		if c.Nonproduction && s.production {
			err = assessments.ErrNotFound
		}
	}
	if err != nil {
		return c, err
	}
	for _, i := range c.Items {
		o, e := s.offerAt(ctx, tx, i.OfferID, published)
		if e != nil {
			return c, e
		}
		if o.Title != i.Title || o.Nonproduction != c.Nonproduction {
			return c, checkout.ErrRecovery
		}
	}
	if err := s.choiceResourcesAt(ctx, tx, c, published, false); err != nil {
		return c, err
	}
	return c, nil
}
func (s *AssessmentStore) publicationAt(ctx context.Context, tx pgx.Tx, kind, id string) error {
	var p assessments.Publication
	var op string
	if err := tx.QueryRow(ctx, "SELECT kind,resource_id,published,approval_ref,operation_id FROM app.assessment_publications WHERE kind=$1 AND resource_id=$2", kind, id).Scan(&p.Kind, &p.ID, &p.Published, &p.ApprovalRef, &op); err != nil {
		return assessmentMissing(err)
	}
	if !p.Published {
		return assessments.ErrNotFound
	}
	var newer bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.financial_operations later JOIN app.financial_operations original ON original.id=$1 WHERE later.kind='assessment_publish' AND later.state='confirmed' AND (later.created_at,later.id)>(original.created_at,original.id) AND convert_from(later.result_body,'UTF8')::jsonb->'data'->>'kind'=$2 AND convert_from(later.result_body,'UTF8')::jsonb->'data'->>'id'=$3)`, op, kind, id).Scan(&newer); err != nil {
		return err
	}
	if newer {
		return checkout.ErrRecovery
	}
	return assessmentReceipt(ctx, tx, op, "assessment_publish", p)
}
func (s *AssessmentStore) Offers(ctx context.Context) ([]assessments.Offer, error) {
	out := []assessments.Offer{}
	err := s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, e := tx.Query(ctx, "SELECT resource_id::text FROM app.assessment_publications WHERE kind='offer' AND published ORDER BY resource_id LIMIT 100")
		if e != nil {
			return e
		}
		ids, e := pgx.CollectRows(rows, pgx.RowTo[string])
		if e != nil {
			return e
		}
		for _, id := range ids {
			o, e := s.offerAt(ctx, tx, id, true)
			if errors.Is(e, assessments.ErrNotFound) {
				continue
			}
			if e != nil {
				return e
			}
			out = append(out, o)
		}
		return nil
	})
	return out, err
}
func (s *AssessmentStore) Offer(ctx context.Context, id string) (out assessments.Offer, err error) {
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var e error
		out, e = s.offerAt(ctx, tx, id, true)
		return e
	})
	return
}
func (s *AssessmentStore) PurchasedOffer(ctx context.Context, session identity.Session, id string) (out assessments.Offer, err error) {
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if e := s.actor(ctx, tx, session, false); e != nil {
			return e
		}
		var e error
		out, _, e = s.paidOfferAt(ctx, tx, session.Account.ID, id)
		return e
	})
	return
}

func (s *AssessmentStore) paidOfferAt(ctx context.Context, tx pgx.Tx, account, id string) (assessments.Offer, string, error) {
	var out assessments.Offer
	rows, err := tx.Query(ctx, `SELECT o.id::text FROM app.assessment_orders o JOIN app.assessment_order_items i ON i.order_id=o.id WHERE o.account_id=$1 AND i.offer_id=$2 ORDER BY o.created_at,o.id`, account, id)
	if err != nil {
		return out, "", err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return out, "", err
	}
	for _, order := range ids {
		v, e := s.orderAt(ctx, tx, order)
		if e != nil {
			return out, "", e
		}
		if v.Created.AccountID != account {
			return out, "", checkout.ErrRecovery
		}
		if v.View.Status != "paid" {
			continue
		}
		out, e = s.offerAt(ctx, tx, id, false)
		if e == nil && out.Nonproduction && s.production {
			e = assessments.ErrNotFound
		}
		return out, order, e
	}
	return out, "", assessments.ErrAccess
}

func (s *AssessmentStore) Choices(ctx context.Context, id string) ([]assessments.Choice, error) {
	out := []assessments.Choice{}
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err := s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, e := s.offerAt(ctx, tx, id, true); e != nil {
			return e
		}
		rows, e := tx.Query(ctx, "SELECT resource_id::text FROM app.assessment_publications WHERE kind='choice' AND published ORDER BY resource_id LIMIT 100")
		if e != nil {
			return e
		}
		ids, e := pgx.CollectRows(rows, pgx.RowTo[string])
		if e != nil {
			return e
		}
		for _, cid := range ids {
			c, e := s.choiceAt(ctx, tx, cid, true)
			if errors.Is(e, assessments.ErrNotFound) {
				continue
			}
			if e != nil {
				return e
			}
			for _, i := range c.Items {
				if i.OfferID == id {
					out = append(out, c)
					break
				}
			}
		}
		return nil
	})
	return out, err
}
func (s *AssessmentStore) Draft(ctx context.Context, session identity.Session, key string, d assessments.Draft) error {
	if d.Validate() != nil {
		return assessments.ErrValidation
	}
	_, err := s.change(ctx, session, key, "assessment_draft", "", d, true, func(ctx context.Context, tx pgx.Tx) (any, error) {
		var e error
		switch {
		case d.Bank != nil:
			b := d.Bank
			_, e = tx.Exec(ctx, "INSERT INTO app.assessment_banks(id,subject_id,version,body,operation_id) VALUES($1,$2,$3,$4,$5)", b.ID, b.SubjectID, b.Version, assessmentText(b), key)
		case d.Offer != nil:
			o := d.Offer
			if _, e = s.bankAt(ctx, tx, *o); e != nil {
				return nil, e
			}
			_, e = tx.Exec(ctx, "INSERT INTO app.assessment_offers(id,subject_id,version,bank_id,body,operation_id) VALUES($1,$2,$3,$4,$5,$6)", o.ID, o.SubjectID, o.Version, o.BankID, assessmentText(o), key)
		case d.Choice != nil:
			c := d.Choice
			if e = s.choiceResourcesAt(ctx, tx, *c, true, true); e != nil {
				return nil, e
			}
			for _, i := range c.Items {
				o, e := s.offerAt(ctx, tx, i.OfferID, false)
				if e != nil {
					return nil, e
				}
				if i.Title != o.Title || c.Nonproduction != o.Nonproduction {
					return nil, assessments.ErrValidation
				}
			}
			_, e = tx.Exec(ctx, "INSERT INTO app.assessment_choices(id,body,operation_id) VALUES($1,$2,$3)", c.ID, assessmentText(c), key)
		}
		return d, e
	})
	return err
}
func (s *AssessmentStore) Publish(ctx context.Context, session identity.Session, key string, p assessments.Publication) error {
	if p.Validate() != nil {
		return assessments.ErrValidation
	}
	_, err := s.change(ctx, session, key, "assessment_publish", "", p, true, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if p.Kind == "offer" {
			o, e := s.offerAt(ctx, tx, p.ID, false)
			if e != nil {
				return nil, e
			}
			if p.Published && o.Nonproduction && s.production {
				return nil, assessments.ErrValidation
			}
			if p.Published {
				b, e := s.bankAt(ctx, tx, o)
				if e != nil {
					return nil, e
				}
				if !b.Reviewed() {
					return nil, assessments.ErrValidation
				}
			}
		} else {
			c, e := s.choiceAt(ctx, tx, p.ID, false)
			if e != nil {
				return nil, e
			}
			if p.Published {
				if c.Nonproduction && s.production {
					return nil, assessments.ErrValidation
				}
				for _, i := range c.Items {
					if _, e = s.offerAt(ctx, tx, i.OfferID, true); e != nil {
						return nil, e
					}
				}
			}
		}
		_, e := tx.Exec(ctx, `INSERT INTO app.assessment_publications(kind,resource_id,published,approval_ref,operation_id) VALUES($1,$2,$3,$4,$5) ON CONFLICT(kind,resource_id) DO UPDATE SET published=excluded.published,approval_ref=excluded.approval_ref,operation_id=excluded.operation_id`, p.Kind, p.ID, p.Published, p.ApprovalRef, key)
		return p, e
	})
	return err
}

func assessmentHashEqual(a, b []byte) bool { return len(a) == 32 && bytes.Equal(a, b) }
