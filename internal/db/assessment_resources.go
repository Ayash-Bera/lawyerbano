package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

func (s *AssessmentStore) resourceAt(ctx context.Context, tx pgx.Tx, id string) (assessments.Resource, error) {
	var r assessments.Resource
	var body []byte
	var operation, receipt string
	var version int
	if err := tx.QueryRow(ctx, `SELECT body,operation_id,receipt_id,version FROM app.assessment_resources WHERE id=$1`, id).Scan(&body, &operation, &receipt, &version); err != nil {
		return r, assessmentMissing(err)
	}
	if json.Unmarshal(body, &r) != nil || r.Validate() != nil || r.ID != id || r.ReceiptID != receipt || r.Version != version {
		return r, checkout.ErrRecovery
	}
	return r, assessmentReceipt(ctx, tx, operation, "assessment_resource", r)
}

func (s *AssessmentStore) choiceResourcesAt(ctx context.Context, tx pgx.Tx, c assessments.Choice, released, authoring bool) error {
	if c.Commercial == nil {
		return nil
	}
	for _, item := range c.Commercial.Resources {
		r, err := s.resourceAt(ctx, tx, item.ID)
		if err != nil {
			return err
		}
		if r != item.Resource {
			if authoring {
				return assessments.ErrValidation
			}
			return checkout.ErrRecovery
		}
		if released {
			if _, err = s.resourceSourceAt(ctx, tx, r); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *AssessmentStore) RegisterResource(ctx context.Context, session identity.Session, key string, r assessments.Resource) error {
	if !canonicalID(key) || r.Validate() != nil {
		return assessments.ErrValidation
	}
	if s.production && r.Nonproduction {
		return assessments.ErrValidation
	}
	_, err := s.change(ctx, session, key, "assessment_resource", "", r, true, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if _, err := s.resourceSourceAt(ctx, tx, r); err != nil {
			return nil, err
		}
		// Authoring uses the existing released, published staff upload workflow.
		var published bool
		err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.attachment_receipts r JOIN app.coursework_materials m ON m.id=r.material_id JOIN app.coursework_material_revisions v ON v.material_id=m.id AND v.revision=m.revision JOIN app.coursework_material_files f ON f.material_id=m.id AND f.revision=m.revision WHERE r.id=$1 AND f.receipt_id=r.id AND v.published)`, r.ReceiptID).Scan(&published)
		if err != nil {
			return nil, err
		}
		if !published {
			return nil, assessments.ErrAccess
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.assessment_resources(id,version,receipt_id,body,operation_id) VALUES($1,$2,$3,$4,$5)`, r.ID, r.Version, r.ReceiptID, assessmentText(r), key)
		return r, err
	})
	return err
}

func (s *AssessmentStore) resourceSourceAt(ctx context.Context, tx pgx.Tx, v assessments.Resource) (attachments.DownloadSource, error) {
	var out attachments.DownloadSource
	if s.resources == nil {
		return out, assessments.ErrUnavailable
	}
	r := &out.Receipt
	r.ID = v.ReceiptID
	err := tx.QueryRow(ctx, `SELECT r.upload_id,r.owner_id,r.batch_id,r.material_id,r.purpose,r.object_key,r.object_version,r.object_etag,encode(r.sha256,'hex'),r.byte_length,r.received_at,u.filename
 FROM app.attachment_receipts r JOIN app.attachment_uploads u ON u.id=r.upload_id
 JOIN app.attachment_scan_heads h ON h.receipt_id=r.id
 WHERE r.id=$1 AND r.purpose='material' AND u.state='released' AND h.state='released' FOR SHARE OF u,h`, r.ID).Scan(&r.UploadID, &r.Binding.OwnerID, &r.Binding.BatchID, &r.Binding.MaterialID, &r.Binding.Purpose, &r.Object.Key, &r.Object.Version, &r.Object.ETag, &r.Object.SHA256, &r.Object.Bytes, &r.ReceivedAt, &out.Filename)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, assessments.ErrUnavailable
	}
	if err != nil {
		return out, err
	}
	if r.ValidateFor(r.Binding) != nil || r.Object.SHA256 != v.SHA256 || r.Object.Bytes != v.Bytes || out.Filename != v.Filename {
		return out, checkout.ErrRecovery
	}
	evidence, err := s.resources.releasedScanAt(ctx, tx, *r)
	if err != nil {
		return out, err
	}
	if evidence.Format != v.MediaType {
		return out, checkout.ErrRecovery
	}
	return out, nil
}

func (s *AssessmentStore) resourceOrderAt(ctx context.Context, tx pgx.Tx, session identity.Session, id string) (assessmentStoredOrder, error) {
	var o assessmentStoredOrder
	if err := s.actor(ctx, tx, session, false); err != nil {
		return o, err
	}
	o, err := s.orderAt(ctx, tx, id)
	if err != nil {
		return o, err
	}
	if o.Created.AccountID != session.Account.ID {
		return o, assessments.ErrNotFound
	}
	return o, nil
}

func (s *AssessmentStore) Resources(ctx context.Context, session identity.Session, id string) (out []assessments.ResourceAccess, err error) {
	out = []assessments.ResourceAccess{}
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		o, e := s.resourceOrderAt(ctx, tx, session, id)
		if e != nil {
			return e
		}
		if o.Created.Choice.Commercial == nil {
			return nil
		}
		for _, r := range o.Created.Choice.Commercial.Resources {
			state := "unavailable"
			if o.View.Status == "revoked" {
				state = "revoked"
			} else if o.View.Status == "paid" {
				registered, e := s.resourceAt(ctx, tx, r.ID)
				if e != nil {
					return e
				}
				if registered != r.Resource {
					return checkout.ErrRecovery
				}
				_, e = s.resourceSourceAt(ctx, tx, registered)
				if e == nil {
					state = "active"
				} else if !errors.Is(e, assessments.ErrUnavailable) && !errors.Is(e, attachments.ErrIntegrity) {
					return e
				}
			}
			out = append(out, assessments.ResourceAccess{Resource: r, State: state})
		}
		return nil
	})
	return
}

type assessmentResourceGrant struct {
	ID, OrderID, ResourceID, AccountID, SessionID string
	ExpiresAt                                     time.Time
}

func (g assessmentResourceGrant) view() assessments.ResourceGrant {
	return assessments.ResourceGrant{ID: g.ID, DownloadPath: "/v1/assessment-resource-downloads/" + g.ID, ExpiresAt: g.ExpiresAt}
}

func (s *AssessmentStore) includedResourceAt(ctx context.Context, tx pgx.Tx, session identity.Session, order, id string) (attachments.DownloadSource, error) {
	var source attachments.DownloadSource
	o, err := s.resourceOrderAt(ctx, tx, session, order)
	if err != nil {
		return source, err
	}
	if o.View.Status != "paid" {
		return source, assessments.ErrAccess
	}
	if o.Created.Choice.Commercial == nil {
		return source, assessments.ErrNotFound
	}
	for _, item := range o.Created.Choice.Commercial.Resources {
		if item.ID != id {
			continue
		}
		r, err := s.resourceAt(ctx, tx, id)
		if err != nil {
			return source, err
		}
		if r != item.Resource {
			return source, checkout.ErrRecovery
		}
		return s.resourceSourceAt(ctx, tx, r)
	}
	return source, assessments.ErrNotFound
}

func (s *AssessmentStore) GrantResource(ctx context.Context, session identity.Session, order, resource, key string) (out assessments.ResourceGrant, err error) {
	if !canonicalID(order) || !canonicalID(resource) || !canonicalID(key) {
		return out, assessments.ErrValidation
	}
	body := struct{ OrderID, ResourceID, SessionID string }{order, resource, session.ID}
	_, err = s.change(ctx, session, key, "assessment_resource_grant", order, body, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if _, e := s.includedResourceAt(ctx, tx, session, order, resource); e != nil {
			return nil, e
		}
		g := assessmentResourceGrant{ID: key, OrderID: order, ResourceID: resource, AccountID: session.Account.ID, SessionID: session.ID}
		if e := tx.QueryRow(ctx, "SELECT clock_timestamp()+interval '60 seconds'").Scan(&g.ExpiresAt); e != nil {
			return nil, e
		}
		_, e := tx.Exec(ctx, `INSERT INTO app.assessment_resource_grants(id,order_id,resource_id,account_id,session_id,expires_at) VALUES($1,$2,$3,$4,$5,$6)`, g.ID, g.OrderID, g.ResourceID, g.AccountID, g.SessionID, g.ExpiresAt)
		return g, e
	})
	if err != nil {
		return out, err
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		g, _, e := s.resourceGrantAt(ctx, tx, session, key, false)
		out = g.view()
		return e
	})
	return
}

func (s *AssessmentStore) resourceGrantAt(ctx context.Context, tx pgx.Tx, session identity.Session, id string, consumed bool) (g assessmentResourceGrant, source attachments.DownloadSource, err error) {
	if err = s.actor(ctx, tx, session, false); err != nil {
		return
	}
	var at *time.Time
	var now time.Time
	err = tx.QueryRow(ctx, `SELECT id,order_id,resource_id,account_id,session_id,expires_at,consumed_at,clock_timestamp() FROM app.assessment_resource_grants WHERE id=$1 FOR UPDATE`, id).Scan(&g.ID, &g.OrderID, &g.ResourceID, &g.AccountID, &g.SessionID, &g.ExpiresAt, &at, &now)
	if err != nil {
		err = assessmentMissing(err)
		return
	}
	if g.AccountID != session.Account.ID || g.SessionID != session.ID {
		err = assessments.ErrNotFound
		return
	}
	if err = assessmentReceipt(ctx, tx, g.ID, "assessment_resource_grant", g); err != nil {
		return
	}
	if !now.Before(g.ExpiresAt) || (at != nil) != consumed {
		err = assessments.ErrConflict
		return
	}
	source, err = s.includedResourceAt(ctx, tx, session, g.OrderID, g.ResourceID)
	source.AuthorityUntil = g.ExpiresAt
	if at != nil {
		source.Redemption.ConsumedAt = *at
	}
	return
}

func (s *AssessmentStore) RedeemResource(ctx context.Context, session identity.Session, id string) (out attachments.DownloadSource, err error) {
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, source, e := s.resourceGrantAt(ctx, tx, session, id, false)
		if e != nil {
			return e
		}
		e = tx.QueryRow(ctx, `UPDATE app.assessment_resource_grants SET consumed_at=clock_timestamp() WHERE id=$1 AND consumed_at IS NULL RETURNING consumed_at`, id).Scan(&source.Redemption.ConsumedAt)
		out = source
		return e
	})
	return
}
func (s *AssessmentStore) RevalidateResource(ctx context.Context, session identity.Session, id string, original attachments.DownloadSource) error {
	if !canonicalID(id) {
		return assessments.ErrValidation
	}
	return s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, source, e := s.resourceGrantAt(ctx, tx, session, id, true)
		if e != nil {
			return e
		}
		if source != original {
			return checkout.ErrRecovery
		}
		return nil
	})
}
