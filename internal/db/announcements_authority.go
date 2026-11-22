package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/entitlements"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/jackc/pgx/v5"
)

func announcementScope(ctx context.Context, tx pgx.Tx, scope announcements.Scope) (authorization.Resource, error) {
	var r authorization.Resource
	var err error
	switch scope.Kind {
	case "platform":
	case "course":
		err = tx.QueryRow(ctx, "SELECT id FROM app.courses WHERE id=$1", scope.ID).Scan(&r.CourseID)
	case "batch":
		err = tx.QueryRow(ctx, "SELECT course_id,id FROM app.batches WHERE id=$1", scope.ID).Scan(&r.CourseID, &r.BatchID)
	default:
		err = announcements.ErrValidation
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = announcements.ErrNotFound
	}
	return r, err
}
func (s *AnnouncementStore) author(ctx context.Context, tx pgx.Tx, session identity.Session, scope announcements.Scope) (models.Account, error) {
	a, err := s.access.actor(ctx, tx, session)
	if err != nil {
		return a, err
	}
	resource, err := announcementScope(ctx, tx, scope)
	if err != nil {
		return a, err
	}
	if a.Role == "super_admin" {
		return a, nil
	}
	if a.Role != "admin" {
		return a, identity.ErrForbidden
	}
	principal := authorization.Principal{ID: a.ID, Role: authorization.Admin, Active: true, Revision: a.Revision}
	rows, err := tx.Query(ctx, `SELECT g.id,g.granted_by,g.action,g.resource_type,coalesce(g.resource_id::text,''),g.starts_at,g.expires_at,g.revoked_at,o.result_body
 FROM app.permission_grants g JOIN app.security_operations o ON o.id=g.id AND o.state='confirmed' AND o.kind='grant'
 JOIN app.accounts a ON a.id=g.granted_by AND a.role='super_admin' AND NOT a.blocked AND a.security_pending IS NULL
 WHERE g.account_id=$1 AND g.action='announcement.publish' ORDER BY g.id LIMIT 1001`, a.ID)
	if err != nil {
		return a, err
	}
	for rows.Next() {
		if len(principal.Grants) >= 1000 {
			rows.Close()
			return a, announcements.ErrUnavailable
		}
		var g grantEvidence
		var revoked *time.Time
		var raw []byte
		if err = rows.Scan(&g.ID, &g.GrantorID, &g.Action, &g.ScopeKind, &g.ScopeID, &g.StartsAt, &g.ExpiresAt, &revoked, &raw); err != nil {
			rows.Close()
			return a, err
		}
		g.GranteeID = a.ID
		var result operationResult
		if json.Unmarshal(raw, &result) != nil || result.Error != "" || result.Grant == nil {
			rows.Close()
			return a, identity.ErrRecoveryUnavailable
		}
		r := result.Grant
		if r.ID != g.ID || r.GrantorID != g.GrantorID || r.GranteeID != a.ID || r.Action != g.Action || r.ScopeKind != g.ScopeKind || r.ScopeID != g.ScopeID || !r.StartsAt.Equal(g.StartsAt) || !sameExportTime(r.ExpiresAt, g.ExpiresAt) {
			rows.Close()
			return a, identity.ErrRecoveryUnavailable
		}
		grant := authorization.Grant{Action: authorization.PublishAnnouncement, Scope: authorization.Scope{Kind: authorization.ScopeKind(g.ScopeKind), ID: g.ScopeID}, GrantorID: g.GrantorID, GranteeID: a.ID, StartsAt: g.StartsAt}
		if revoked != nil {
			grant.RevokedAt = *revoked
		}
		if g.ExpiresAt != nil {
			grant.EndsAt = *g.ExpiresAt
		}
		principal.Grants = append(principal.Grants, grant)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return a, err
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return a, err
	}
	if !authorization.Authorize(principal, authorization.PublishAnnouncement, resource, now).Allowed {
		return a, identity.ErrForbidden
	}
	return a, nil
}

type announcementRecipient struct{ AccountID, BatchID string }

func announcementCandidates(ctx context.Context, tx pgx.Tx, scope announcements.Scope) ([]announcementRecipient, error) {
	query := `SELECT a.id,'' FROM app.accounts a WHERE NOT a.blocked AND a.email_verified AND a.name<>'' AND a.phone<>'' AND a.security_pending IS NULL ORDER BY a.id`
	args := []any{}
	if scope.Kind != "platform" {
		query = `SELECT e.student_id,e.batch_id FROM app.purchase_enrollments e JOIN app.accounts a ON a.id=e.student_id JOIN app.batches b ON b.id=e.batch_id JOIN app.courses c ON c.id=b.course_id
  WHERE NOT a.blocked AND a.email_verified AND a.name<>'' AND a.phone<>'' AND a.security_pending IS NULL AND e.state='active' AND e.access_expires_at>clock_timestamp() AND b.published AND c.published AND c.content_approval_ref<>''
  AND (($1='batch' AND b.id=$2) OR ($1='course' AND c.id=$2)) ORDER BY e.student_id,e.batch_id`
		args = []any{scope.Kind, scope.ID}
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []announcementRecipient{}
	for rows.Next() {
		var r announcementRecipient
		if err = rows.Scan(&r.AccountID, &r.BatchID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Background delivery has no browser session. Purchase verification uses the
// same confirmed order/receipt and entitlement rules as authenticated learning.
func announcementPurchase(ctx context.Context, tx pgx.Tx, account, batch string, p learningProof) error {
	var orderID, paymentID, operationID, courseID string
	var confirmed, expiry time.Time
	var state entitlements.State
	var published bool
	err := tx.QueryRow(ctx, `SELECT e.order_id,e.payment_id,e.change_operation_id,e.purchase_confirmed_at,e.access_expires_at,e.state,b.course_id,
 b.published AND c.published AND c.content_approval_ref<>'' AND (b.change_operation_id IS NULL OR EXISTS(SELECT 1 FROM app.security_operations o WHERE o.id=b.change_operation_id AND o.state='confirmed'))
 AND (c.change_operation_id IS NULL OR EXISTS(SELECT 1 FROM app.security_operations o WHERE o.id=c.change_operation_id AND o.state='confirmed'))
 FROM app.purchase_enrollments e JOIN app.batches b ON b.id=e.batch_id JOIN app.courses c ON c.id=b.course_id WHERE e.student_id=$1 AND e.batch_id=$2 FOR SHARE OF e,b,c`, account, batch).Scan(&orderID, &paymentID, &operationID, &confirmed, &expiry, &state, &courseID, &published)
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.ErrForbidden
	}
	if err != nil {
		return err
	}
	o, err := loadOrder(ctx, tx, orderID, false)
	if err != nil {
		return err
	}
	expected, e := entitlements.AccessExpiresAt(confirmed)
	if e != nil || !expiry.Equal(expected) || !o.Confirmed || o.Epoch != p.Finance.Epoch || o.Order.Quote.StudentID != account || o.Order.Quote.BatchID != batch || o.Order.Quote.CourseID != courseID || !o.State.Financial.Captured || o.State.Financial.CapturedPaymentID != paymentID || !o.State.Financial.PurchaseConfirmedAt.Equal(confirmed) || o.State.Access.EnrollmentState != state {
		return identity.ErrRecoveryUnavailable
	}
	var change, student, orderBatch, merchant string
	if err = tx.QueryRow(ctx, "SELECT change_operation_id,student_id,batch_id,merchant_context FROM app.checkout_orders WHERE id=$1 FOR SHARE", orderID).Scan(&change, &student, &orderBatch, &merchant); err != nil {
		return err
	}
	if change != operationID || student != account || orderBatch != batch || merchant != o.Snapshot.MerchantContext {
		return identity.ErrRecoveryUnavailable
	}
	original, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", orderID))
	if err != nil {
		return err
	}
	if err = learningOriginalPurchase(original, o); err != nil {
		return err
	}
	receipt, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", operationID))
	if err != nil {
		return err
	}
	if err = learningPurchaseReceipt(receipt, o); err != nil {
		return err
	}
	a, err := currentAccount(ctx, tx, account)
	if err != nil {
		return err
	}
	now, err := scheduleClock(ctx, tx)
	if err != nil {
		return err
	}
	decision := entitlements.Resolve(entitlements.Request{Subject: entitlements.Subject{ID: account, Active: !a.Blocked, SessionCurrent: true, ProfileComplete: a.ProfileComplete && a.EmailVerified}, Enrollment: entitlements.Enrollment{StudentID: account, BatchID: batch, State: state, PurchaseConfirmedAt: confirmed}, Resource: entitlements.Resource{BatchID: batch, Published: published, Visible: true}, Now: now})
	if !decision.Allowed {
		return identity.ErrForbidden
	}
	return nil
}
