package db

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *AssessmentStore) passedAt(ctx context.Context, tx pgx.Tx, account, offer string, order assessmentStoredOrder) (*assessmentAttempt, error) {
	if order.Created.AccountID != account || order.View.Status != "paid" {
		return nil, assessments.ErrAccess
	}
	rows, e := tx.Query(ctx, "SELECT id::text FROM app.assessment_attempts WHERE account_id=$1 AND offer_id=$2 AND (access_order_id=$3 OR (access_order_id IS NULL AND $4)) ORDER BY started_at,id LIMIT 21", account, offer, order.Created.ID, order.Created.AttemptID != "")
	if e != nil {
		return nil, e
	}
	ids, e := pgx.CollectRows(rows, pgx.RowTo[string])
	if e != nil {
		return nil, e
	}
	if len(ids) > 20 {
		return nil, checkout.ErrRecovery
	}
	for _, id := range ids {
		a, e := s.attemptAt(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		if a.Owner != account || a.View.OfferID != offer {
			return nil, checkout.ErrRecovery
		}
		eligible := a.AccessOrder == order.Created.ID || (a.AccessOrder == "" && order.Created.AttemptID != "")
		if eligible && a.View.Result != nil && a.View.Result.Passed {
			return &a, nil
		}
	}
	return nil, nil
}
func (s *AssessmentStore) entitlementsAt(ctx context.Context, tx pgx.Tx, account string) ([]assessments.Entitlement, error) {
	out := []assessments.Entitlement{}
	rows, e := tx.Query(ctx, "SELECT id::text FROM app.assessment_orders WHERE account_id=$1 ORDER BY created_at DESC,id LIMIT 100", account)
	if e != nil {
		return out, e
	}
	ids, e := pgx.CollectRows(rows, pgx.RowTo[string])
	if e != nil {
		return out, e
	}
	for _, id := range ids {
		o, e := s.orderAt(ctx, tx, id)
		if e != nil {
			return out, e
		}
		for _, item := range o.Created.Choice.Items {
			state := o.View.PaymentState
			if o.View.Status == "paid" {
				state = "active"
			}
			entry := assessments.Entitlement{OfferID: item.OfferID, Title: item.Title, OrderID: id, State: state}
			if state == "active" {
				a, e := s.passedAt(ctx, tx, account, item.OfferID, o)
				if e != nil {
					return out, e
				}
				entry.Passed = a != nil
				var latest *string
				if e = tx.QueryRow(ctx, "SELECT (SELECT id::text FROM app.assessment_attempts WHERE account_id=$1 AND offer_id=$2 AND access_order_id=$3 ORDER BY started_at DESC,id LIMIT 1)", account, item.OfferID, id).Scan(&latest); e != nil {
					return out, e
				}
				if latest != nil {
					a, e := s.attemptAt(ctx, tx, *latest)
					if e != nil {
						return out, e
					}
					entry.AttemptID = &a.View.ID
				}
			}
			if e = tx.QueryRow(ctx, "SELECT (SELECT id::text FROM app.assessment_certificates WHERE account_id=$1 AND offer_id=$2)", account, item.OfferID).Scan(&entry.CertificateID); e != nil {
				return out, e
			}
			if entry.CertificateID != nil {
				c, _, e := s.certificateAt(ctx, tx, *entry.CertificateID)
				if e != nil {
					return out, e
				}
				entry.Passed = c.Status == "valid"
			}
			out = append(out, entry)
		}
	}
	return out, nil
}
func (s *AssessmentStore) Entitlements(ctx context.Context, session identity.Session) (out []assessments.Entitlement, err error) {
	out = []assessments.Entitlement{}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if e := s.actor(ctx, tx, session, false); e != nil {
			return e
		}
		var e error
		out, e = s.entitlementsAt(ctx, tx, session.Account.ID)
		return e
	})
	return
}

type assessmentCertificateReceipt struct {
	ID, AccountID, OfferID, OrderID, AttemptID, Name, Title string
	IssuedAt                                                time.Time
}

func (s *AssessmentStore) certificateAt(ctx context.Context, tx pgx.Tx, id string) (out assessments.Certificate, owner string, err error) {
	var c assessmentCertificateReceipt
	var op string
	err = tx.QueryRow(ctx, "SELECT id,account_id,offer_id,order_id,attempt_id,name,title,issued_at,operation_id FROM app.assessment_certificates WHERE id=$1", id).Scan(&c.ID, &c.AccountID, &c.OfferID, &c.OrderID, &c.AttemptID, &c.Name, &c.Title, &c.IssuedAt, &op)
	if err != nil {
		return out, "", assessmentMissing(err)
	}
	if err = assessmentReceipt(ctx, tx, op, "assessment_issue", c); err != nil {
		return out, "", err
	}
	a, e := s.attemptAt(ctx, tx, c.AttemptID)
	if e != nil {
		return out, "", e
	}
	if (a.AccessOrder != "" && a.AccessOrder != c.OrderID) || a.Owner != c.AccountID || a.View.OfferID != c.OfferID || a.View.Result == nil || !a.View.Result.Passed || a.View.Name != c.Name {
		return out, "", checkout.ErrRecovery
	}
	o, e := s.orderAt(ctx, tx, c.OrderID)
	if e != nil {
		return out, "", e
	}
	found := false
	for _, i := range o.Created.Choice.Items {
		if i.OfferID == c.OfferID && i.Title == c.Title {
			found = true
		}
	}
	if !found || o.Created.AccountID != c.AccountID {
		return out, "", checkout.ErrRecovery
	}
	status := "held"
	if o.View.Status == "paid" {
		status = "valid"
	}
	if o.View.Status == "revoked" {
		status = "revoked"
	}
	var blocked bool
	if e = tx.QueryRow(ctx, "SELECT blocked OR security_pending IS NOT NULL FROM app.accounts WHERE id=$1", c.AccountID).Scan(&blocked); e != nil {
		return out, "", e
	}
	if blocked && status == "valid" {
		status = "held"
	}
	out = assessments.Certificate{ID: c.ID, OfferID: c.OfferID, Title: c.Title, Name: c.Name, IssuedAt: c.IssuedAt, Status: status, VerificationPath: "/v1/assessment-certificates/" + c.ID + "/verification"}
	offer, e := s.offerAt(ctx, tx, c.OfferID, false)
	if e != nil {
		return assessments.Certificate{}, "", e
	}
	if offer.Quiz != nil {
		out.Title = offer.Quiz.CertificateTitle
		out.AssessmentTitle = c.Title
		out.CertificateNumber = offer.Quiz.CertificatePrefix + c.ID
		out.Result = a.View.Result
	}
	return out, c.AccountID, nil
}
func (s *AssessmentStore) Issue(ctx context.Context, session identity.Session, offer, key string) (out assessments.Certificate, err error) {
	if !canonicalID(offer) || !canonicalID(key) {
		return out, assessments.ErrValidation
	}
	_, err = s.change(ctx, session, key, "assessment_issue", "", struct{ OfferID string }{offer}, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		items, e := s.entitlementsAt(ctx, tx, session.Account.ID)
		if e != nil {
			return nil, e
		}
		for _, i := range items {
			if i.OfferID == offer && i.State == "active" {
				o, e := s.orderAt(ctx, tx, i.OrderID)
				if e != nil {
					return nil, e
				}
				a, e := s.passedAt(ctx, tx, session.Account.ID, offer, o)
				if e != nil {
					return nil, e
				}
				if a == nil {
					continue
				}
				if i.CertificateID != nil {
					return nil, assessments.ErrConflict
				}
				c := assessmentCertificateReceipt{ID: key, AccountID: session.Account.ID, OfferID: offer, OrderID: i.OrderID, AttemptID: a.View.ID, Name: a.View.Name, Title: i.Title}
				if e = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&c.IssuedAt); e != nil {
					return nil, e
				}
				_, e = tx.Exec(ctx, `INSERT INTO app.assessment_certificates(id,account_id,offer_id,order_id,attempt_id,name,title,issued_at,operation_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$1)`, key, c.AccountID, offer, c.OrderID, c.AttemptID, c.Name, c.Title, c.IssuedAt)
				return c, e
			}
		}
		return nil, assessments.ErrConflict
	})
	if err != nil {
		return out, err
	}
	return s.Certificate(ctx, session, key)
}
func (s *AssessmentStore) Certificate(ctx context.Context, session identity.Session, id string) (out assessments.Certificate, err error) {
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if e := s.actor(ctx, tx, session, false); e != nil {
			return e
		}
		c, owner, e := s.certificateAt(ctx, tx, id)
		if e != nil {
			return e
		}
		if owner != session.Account.ID {
			return assessments.ErrNotFound
		}
		out = c
		return nil
	})
	return
}
func (s *AssessmentStore) Certificates(ctx context.Context, session identity.Session) (out []assessments.Certificate, err error) {
	out = []assessments.Certificate{}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if e := s.actor(ctx, tx, session, false); e != nil {
			return e
		}
		rows, e := tx.Query(ctx, "SELECT id::text FROM app.assessment_certificates WHERE account_id=$1 ORDER BY issued_at DESC,id LIMIT 100", session.Account.ID)
		if e != nil {
			return e
		}
		ids, e := pgx.CollectRows(rows, pgx.RowTo[string])
		if e != nil {
			return e
		}
		for _, id := range ids {
			c, _, e := s.certificateAt(ctx, tx, id)
			if e != nil {
				return e
			}
			out = append(out, c)
		}
		return nil
	})
	return
}
func (s *AssessmentStore) PublicCertificate(ctx context.Context, id string) (out assessments.Certificate, err error) {
	if !canonicalID(id) {
		return out, assessments.ErrNotFound
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		c, _, e := s.certificateAt(ctx, tx, id)
		if e != nil {
			return e
		}
		c.Name = ""
		c.Result = nil
		out = c
		return nil
	})
	return
}
func (s *AssessmentStore) Revoke(ctx context.Context, session identity.Session, id, key string, in assessments.Revocation) error {
	if !canonicalID(id) || len(in.Reason) < 1 || len(in.Reason) > 500 {
		return assessments.ErrValidation
	}
	_, err := s.change(ctx, session, key, "assessment_revoke", id, in, true, func(ctx context.Context, tx pgx.Tx) (any, error) {
		v, e := s.orderAt(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		v.State.Status = "revoked"
		v.State.Revision++
		if _, e = tx.Exec(ctx, "INSERT INTO app.assessment_revocations(order_id,reason,operation_id) VALUES($1,$2,$3) ON CONFLICT(order_id) DO NOTHING", id, in.Reason, key); e != nil {
			return nil, e
		}
		return v.State, assessmentWriteState(ctx, tx, key, v.State)
	})
	return err
}

var _ assessments.Repository = (*AssessmentStore)(nil)
