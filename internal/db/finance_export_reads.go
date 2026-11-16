package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/authorization"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/jackc/pgx/v5"
)

func (s *PaymentStore) exportSecurityProof(ctx context.Context) (securityHistory, error) {
	if s.accounts == nil || s.accounts.journal == nil {
		return securityHistory{}, identity.ErrRecoveryUnavailable
	}
	h, err := s.accounts.history(ctx)
	if err != nil {
		return h, err
	}
	if err := s.accounts.journal.Verify(ctx, h.Epoch, h.Records); err != nil {
		return securityHistory{}, identity.ErrRecoveryUnavailable
	}
	return h, nil
}

func exportSecurityCurrent(ctx context.Context, tx pgx.Tx, h securityHistory) error {
	var epoch int64
	if err := tx.QueryRow(ctx, "SELECT epoch FROM app.recovery_barrier WHERE singleton").Scan(&epoch); err != nil {
		return err
	}
	if epoch != h.Epoch {
		return identity.ErrRecoveryUnavailable
	}
	rows, err := tx.Query(ctx, "SELECT id,kind,intent_body,result_body,state FROM app.security_operations ORDER BY id LIMIT 501")
	if err != nil {
		return err
	}
	defer rows.Close()
	i := 0
	for rows.Next() {
		var id, kind, state string
		var intent, result []byte
		if err := rows.Scan(&id, &kind, &intent, &result, &state); err != nil {
			return err
		}
		if state != "confirmed" || i+1 >= len(h.Records) {
			return identity.ErrRecoveryUnavailable
		}
		a, b := h.Records[i], h.Records[i+1]
		receipt, err := json.Marshal(map[string]any{"epoch": epoch, "intent_sha256": fmt.Sprintf("%x", sha256.Sum256(intent)), "result": json.RawMessage(result)})
		if err != nil || a.OperationID != id || b.OperationID != id || a.Kind != kind || b.Kind != kind || !bytes.Equal(a.Body, intent) || !bytes.Equal(b.Body, receipt) {
			return identity.ErrRecoveryUnavailable
		}
		i += 2
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if i != len(h.Records) {
		return identity.ErrRecoveryUnavailable
	}
	return nil
}

func (s *PaymentStore) exportBrowser(ctx context.Context, tx pgx.Tx, session identity.Session) (models.Account, error) {
	if !canonicalID(session.Account.ID) {
		return models.Account{}, identity.ErrSessionStale
	}
	if err := lockAnchors(ctx, tx, false, session.Account.ID); err != nil {
		return models.Account{}, err
	}
	return s.accounts.currentActor(ctx, tx, session, false)
}

type exportSecurityBaseline struct {
	Revision                       int64
	Issuer, Subject, PasswordReset string
}

func (s *PaymentStore) exportAuthority(ctx context.Context, tx pgx.Tx, id string, scope finance.ExportScope, proof securityHistory) (models.Account, exportSecurityBaseline, error) {
	var baseline exportSecurityBaseline
	if err := lockAnchors(ctx, tx, false, id); err != nil {
		return models.Account{}, baseline, err
	}
	a, err := currentAccount(ctx, tx, id)
	if err != nil {
		return a, baseline, err
	}
	if a.Blocked || !a.EmailVerified || !a.ProfileComplete || (a.Role != "super_admin" && a.Role != "admin" && a.Role != "instructor") {
		return a, baseline, identity.ErrForbidden
	}
	var exists, blocked, pending bool
	var checked *time.Time
	err = tx.QueryRow(ctx, `SELECT s.revision,s.issuer,s.subject,s.password_reset,s.exists_at_provider,s.blocked,s.checked_at,(a.security_pending IS NOT NULL) FROM app.accounts a JOIN app.identity_security s ON (s.issuer,s.subject)=(a.provider_issuer,a.provider_subject) WHERE a.id=$1 FOR SHARE OF s`, id).Scan(&baseline.Revision, &baseline.Issuer, &baseline.Subject, &baseline.PasswordReset, &exists, &blocked, &checked, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return a, baseline, identity.ErrSecurityUnavailable
	}
	if err != nil {
		return a, baseline, err
	}
	if pending {
		return a, baseline, identity.ErrRecoveryUnavailable
	}
	if !exists || blocked {
		return a, baseline, identity.ErrUnauthenticated
	}
	resource := authorization.Resource{}
	switch scope.Kind {
	case "platform":
		if scope.ID != "" {
			return a, baseline, checkout.ErrValidation
		}
	case "course":
		err = tx.QueryRow(ctx, "SELECT id FROM app.courses WHERE id=$1", scope.ID).Scan(&resource.CourseID)
	case "batch":
		err = tx.QueryRow(ctx, "SELECT id,course_id FROM app.batches WHERE id=$1", scope.ID).Scan(&resource.BatchID, &resource.CourseID)
	default:
		return a, baseline, checkout.ErrValidation
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return a, baseline, checkout.ErrNotFound
	}
	if err != nil {
		return a, baseline, err
	}
	p := authorization.Principal{ID: a.ID, Role: authorization.Role(a.Role), Active: true, Revision: a.Revision}
	rows, err := tx.Query(ctx, `SELECT g.id,g.granted_by,g.action,g.resource_type,coalesce(g.resource_id::text,''),g.starts_at,g.expires_at,g.revoked_at,o.state,o.result_body FROM app.permission_grants g JOIN app.security_operations o ON o.id=g.id WHERE g.account_id=$1 AND g.action='payments.export' ORDER BY g.id LIMIT 1001`, id)
	if err != nil {
		return a, baseline, err
	}
	for rows.Next() {
		var g grantEvidence
		var revoked *time.Time
		var state string
		var body []byte
		if err := rows.Scan(&g.ID, &g.GrantorID, &g.Action, &g.ScopeKind, &g.ScopeID, &g.StartsAt, &g.ExpiresAt, &revoked, &state, &body); err != nil {
			rows.Close()
			return a, baseline, err
		}
		g.GranteeID = id
		var receipt operationResult
		if state != "confirmed" || json.Unmarshal(body, &receipt) != nil || receipt.Error != "" || receipt.Grant == nil {
			rows.Close()
			return a, baseline, fmt.Errorf("unconfirmed export grant: %w", identity.ErrRecoveryUnavailable)
		}
		r := receipt.Grant
		if g.ID != r.ID || g.GrantorID != r.GrantorID || g.GranteeID != r.GranteeID || g.Action != r.Action || g.ScopeKind != r.ScopeKind || g.ScopeID != r.ScopeID || !g.StartsAt.Equal(r.StartsAt) || !sameExportTime(g.ExpiresAt, r.ExpiresAt) {
			rows.Close()
			return a, baseline, fmt.Errorf("export grant receipt mismatch: %w", identity.ErrRecoveryUnavailable)
		}
		v := authorization.Grant{Action: authorization.Action(g.Action), Scope: authorization.Scope{Kind: authorization.ScopeKind(g.ScopeKind), ID: g.ScopeID}, GrantorID: g.GrantorID, GranteeID: id, StartsAt: g.StartsAt}
		if g.ExpiresAt != nil {
			v.EndsAt = *g.ExpiresAt
		}
		if revoked != nil {
			v.RevokedAt = *revoked
		}
		p.Grants = append(p.Grants, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return a, baseline, err
	}
	if len(p.Grants) > 1000 {
		return a, baseline, identity.ErrRecoveryUnavailable
	}
	if err := exportSecurityCurrent(ctx, tx, proof); err != nil {
		return a, baseline, fmt.Errorf("export security history changed: %w", err)
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return a, baseline, err
	}
	if checked == nil || checked.After(now) || now.Sub(*checked) >= identity.SecurityFreshness {
		return a, baseline, identity.ErrSecurityUnavailable
	}
	if !authorization.Authorize(p, authorization.ExportPayments, resource, now).Allowed {
		return a, baseline, identity.ErrForbidden
	}
	return a, baseline, nil
}

func (s *PaymentStore) exportWorkAuthority(ctx context.Context, tx pgx.Tx, v exportCreated, proof securityHistory) error {
	a, baseline, err := s.exportAuthority(ctx, tx, v.ActorID, v.Request.Scope, proof)
	if err != nil {
		return err
	}
	if a.Role != v.Role || baseline.Issuer != v.ProviderIssuer || baseline.Subject != v.ProviderSubject || baseline.PasswordReset != v.PasswordReset {
		return identity.ErrForbidden
	}
	return nil
}

type exportRecord struct {
	created                              exportCreated
	status, lastID, lastState, lastError string
	confirmed                            bool
	result                               *exportRecorded
}

func sameExportCreated(a, b exportCreated) bool {
	return a.ID == b.ID && a.ActorID == b.ActorID && a.Request == b.Request && a.From.Equal(b.From) && a.To.Equal(b.To) && a.Role == b.Role && a.SecurityRevision == b.SecurityRevision && a.ProviderIssuer == b.ProviderIssuer && a.ProviderSubject == b.ProviderSubject && a.PasswordReset == b.PasswordReset && a.CreatedAt.Equal(b.CreatedAt)
}

func loadExport(ctx context.Context, tx pgx.Tx, id string) (exportRecord, error) {
	var v exportRecord
	var c exportCreated
	var body, lastBody []byte
	var state string
	err := tx.QueryRow(ctx, `SELECT e.id,e.actor_id,e.dataset,e.scope_kind,e.scope_id,
 to_char(e.from_day,'YYYY-MM-DD'),to_char(e.to_day,'YYYY-MM-DD'),e.from_at,e.to_at,
 e.actor_role,e.security_revision,e.provider_issuer,e.provider_subject,e.password_reset_baseline,e.created_at,e.status,e.last_operation_id,
 o.state,o.result_body,l.state,l.result_body
 FROM app.finance_exports e
 JOIN app.financial_operations o ON o.id=e.id AND o.actor_id=e.actor_id AND o.kind='export_request'
 JOIN app.finance_operation_resources b ON b.operation_id=e.id AND b.resource_kind='export' AND b.resource_id=e.id
 JOIN app.financial_operations l ON l.id=e.last_operation_id AND l.actor_id=e.actor_id
  AND ((l.id=e.id AND l.kind='export_request') OR (l.id<>e.id AND l.kind='export_result'))
 JOIN app.finance_operation_resources last_binding ON last_binding.operation_id=l.id AND last_binding.resource_kind='export' AND last_binding.resource_id=e.id
 WHERE e.id=$1`, id).Scan(&c.ID, &c.ActorID, &c.Request.Dataset, &c.Request.Scope.Kind, &c.Request.Scope.ID, &c.Request.From, &c.Request.To, &c.From, &c.To, &c.Role, &c.SecurityRevision, &c.ProviderIssuer, &c.ProviderSubject, &c.PasswordReset, &c.CreatedAt, &v.status, &v.lastID, &state, &body, &v.lastState, &lastBody)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, checkout.ErrNotFound
	}
	if err != nil {
		return v, err
	}
	var creation, last financialResult
	if json.Unmarshal(body, &creation) != nil || creation.Error != "" || json.Unmarshal(creation.Data, &v.created) != nil || !sameExportCreated(c, v.created) {
		return v, checkout.ErrRecovery
	}
	if len(lastBody) > 0 {
		if json.Unmarshal(lastBody, &last) != nil {
			return v, checkout.ErrRecovery
		}
		v.lastError = last.Error
	}
	v.confirmed = state == "confirmed"
	var resultID string
	var raw, hash []byte
	var recorded time.Time
	var expires *time.Time
	var key, sha, code *string
	var size *int64
	var count *int
	err = tx.QueryRow(ctx, `SELECT operation_id,result_body,result_sha256,object_key,sha256,size,row_count,error_code,recorded_at,expires_at FROM app.finance_export_results WHERE export_id=$1`, id).Scan(&resultID, &raw, &hash, &key, &sha, &size, &count, &code, &recorded, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		if v.status != "queued" && v.status != "running" {
			return v, checkout.ErrRecovery
		}
		return v, nil
	}
	if err != nil {
		return v, err
	}
	var r exportRecorded
	if resultID != v.lastID || last.Error != "" || json.Unmarshal(last.Data, &r) != nil || r.OperationID != resultID || !sameExportCreated(r.Request, v.created) || r.Request.AuditID != v.created.AuditID || !r.RecordedAt.Equal(recorded) || !sameExportTime(r.ExpiresAt, expires) {
		return v, checkout.ErrRecovery
	}
	want, err := json.Marshal(r.Result)
	digest := sha256.Sum256(raw)
	if err != nil || !bytes.Equal(want, raw) || !bytes.Equal(digest[:], hash) || r.ResultSHA256 != fmt.Sprintf("%x", digest) || finance.ValidateExportResult(id, r.Result) != nil {
		return v, checkout.ErrRecovery
	}
	if a := r.Result.Artifact; a != nil {
		if key == nil || sha == nil || size == nil || count == nil || *key != a.ObjectKey || *sha != a.SHA256 || *size != a.Size || *count != a.RowCount || code != nil || expires == nil || !expires.Equal(recorded.Add(finance.ExportLifetime)) || v.status != "ready" {
			return v, checkout.ErrRecovery
		}
	} else {
		status := "failed"
		if r.Result.ErrorCode == "permission_changed" {
			status = "held"
		}
		if key != nil || sha != nil || size != nil || count != nil || code == nil || *code != r.Result.ErrorCode || expires != nil || v.status != status {
			return v, checkout.ErrRecovery
		}
	}
	v.result = &r
	return v, nil
}

func sameExportTime(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

func (v exportRecord) view(now time.Time) finance.Export {
	c := v.created
	out := finance.Export{ID: c.ID, Dataset: c.Request.Dataset, Scope: c.Request.Scope, From: c.Request.From, To: c.Request.To, CreatedAt: c.CreatedAt, Status: v.status, LastOperationID: &v.lastID, OperationStatus: "pending"}
	if v.confirmed && v.lastState == "confirmed" {
		out.OperationStatus = "confirmed"
	}
	if !v.confirmed || v.lastState != "confirmed" || v.lastError != "" {
		out.Status = "held"
		return out
	}
	if v.result != nil {
		out.ExpiresAt = v.result.ExpiresAt
		if a := v.result.Result.Artifact; a != nil {
			out.RowCount = &a.RowCount
		} else {
			out.ErrorCode = &v.result.Result.ErrorCode
		}
		if out.Status == "ready" && out.ExpiresAt != nil && !now.Before(*out.ExpiresAt) {
			out.Status = "expired"
		}
	}
	return out
}

func exportOperation(ctx context.Context, tx pgx.Tx, id, actor string) (finance.Operation, error) {
	var state, resource string
	var body []byte
	err := tx.QueryRow(ctx, `SELECT o.state,o.result_body,r.resource_id FROM app.financial_operations o JOIN app.finance_operation_resources r ON r.operation_id=o.id WHERE o.id=$1 AND o.actor_id=$2 AND r.resource_kind='export' AND o.kind IN ('export_request','export_result')`, id, actor).Scan(&state, &body, &resource)
	if errors.Is(err, pgx.ErrNoRows) {
		return finance.Operation{}, checkout.ErrNotFound
	}
	if err != nil {
		return finance.Operation{}, err
	}
	op := finance.Operation{OperationID: id, Status: "pending", ResourceKind: "export", ResourceID: &resource}
	if state == "confirmed" {
		var r financialResult
		if json.Unmarshal(body, &r) != nil {
			return op, checkout.ErrRecovery
		}
		op.Status = "confirmed"
		if r.Error != "" {
			op.Status = "rejected"
			op.ErrorCode = &r.Error
		}
	}
	return op, nil
}

func (s *PaymentStore) ExportScopes(ctx context.Context, session identity.Session) (finance.ExportScopes, error) {
	proof, err := s.exportSecurityProof(ctx)
	if err != nil {
		return finance.ExportScopes{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.ExportScopes, error) {
		out := finance.ExportScopes{Scopes: []finance.ExportScope{}, Datasets: []string{"payments", "refunds"}, MaxRows: finance.ExportMaxRows, MaxDays: finance.ExportMaxDays}
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return out, err
		}
		a, err := s.exportBrowser(ctx, tx, session)
		if err != nil {
			return out, err
		}
		candidates := []finance.ExportScope{{Kind: "platform"}}
		if a.Role != "super_admin" {
			rows, err := tx.Query(ctx, `SELECT DISTINCT resource_type,coalesce(resource_id::text,'') FROM app.permission_grants WHERE account_id=$1 AND action='payments.export' ORDER BY 1,2 LIMIT 1001`, a.ID)
			if err != nil {
				return out, err
			}
			candidates, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (finance.ExportScope, error) {
				var v finance.ExportScope
				err := r.Scan(&v.Kind, &v.ID)
				return v, err
			})
			if err != nil {
				return out, err
			}
			if len(candidates) > 1000 {
				return out, checkout.ErrUnavailable
			}
		}
		for _, scope := range candidates {
			_, _, err := s.exportAuthority(ctx, tx, a.ID, scope, proof)
			if err == nil {
				out.Scopes = append(out.Scopes, scope)
			} else if !errors.Is(err, identity.ErrForbidden) && !errors.Is(err, checkout.ErrNotFound) {
				return out, err
			}
		}
		if len(out.Scopes) == 0 {
			return out, identity.ErrForbidden
		}
		return out, nil
	})
}

func (s *PaymentStore) CurrentExportAttempt(ctx context.Context, session identity.Session, in finance.ExportRequest) (finance.ExportAttempt, error) {
	if _, _, err := finance.ValidateExportRequest(in); err != nil {
		return finance.ExportAttempt{}, err
	}
	proof, securityErr := s.exportSecurityProof(ctx)
	h, historyErr := s.verifiedHistory(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.ExportAttempt, error) {
		out := finance.ExportAttempt{}
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return out, err
		}
		a, err := s.exportBrowser(ctx, tx, session)
		if err != nil {
			return out, err
		}
		id, blocked, err := currentExportRequest(ctx, tx, a.ID, in)
		if err != nil {
			return out, err
		}
		if id != "" {
			op, err := exportOperation(ctx, tx, id, a.ID)
			if err != nil {
				return out, err
			}
			out.Attempt = &op
		}
		current, err := financialReadCurrent(ctx, tx, h, historyErr == nil)
		if err != nil {
			return out, err
		}
		if !blocked && current && securityErr == nil {
			_, _, err = s.exportAuthority(ctx, tx, a.ID, in.Scope, proof)
			out.AllowedActions.CreateNew = err == nil
		}
		return out, nil
	})
}

func (s *PaymentStore) Exports(ctx context.Context, session identity.Session, limit int, after string) (finance.ExportPage, error) {
	if limit < 1 || limit > 100 || (after != "" && !canonicalID(after)) {
		return finance.ExportPage{}, checkout.ErrValidation
	}
	proof, securityErr := s.exportSecurityProof(ctx)
	h, historyErr := s.verifiedHistory(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.ExportPage, error) {
		out := finance.ExportPage{Exports: []finance.Export{}}
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return out, err
		}
		a, err := s.exportBrowser(ctx, tx, session)
		if err != nil {
			return out, err
		}
		rows, err := tx.Query(ctx, `SELECT e.id FROM app.finance_exports e JOIN app.financial_operations o ON o.id=e.id WHERE e.actor_id=$1 AND o.state='confirmed' AND ($2='' OR e.id>nullif($2,'')::uuid) ORDER BY e.id LIMIT $3`, a.ID, after, limit+1)
		if err != nil {
			return out, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return out, err
		}
		if len(ids) > limit {
			ids = ids[:limit]
			cursor := ids[len(ids)-1]
			out.NextCursor = &cursor
		}
		current, err := financialReadCurrent(ctx, tx, h, historyErr == nil)
		if err != nil {
			return out, err
		}
		for _, id := range ids {
			v, err := loadExport(ctx, tx, id)
			if err != nil {
				return out, err
			}
			view, err := s.exportView(ctx, tx, v, proof, current && securityErr == nil)
			if err != nil {
				return out, err
			}
			out.Exports = append(out.Exports, view)
		}
		return out, nil
	})
}

func (s *PaymentStore) exportView(ctx context.Context, tx pgx.Tx, v exportRecord, proof securityHistory, verified bool) (finance.Export, error) {
	allowed := verified && s.exportWorkAuthority(ctx, tx, v.created, proof) == nil
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return finance.Export{}, err
	}
	out := v.view(now)
	out.AllowedActions.Download = allowed && out.Status == "ready" && out.OperationStatus == "confirmed"
	return out, nil
}

func (s *PaymentStore) Export(ctx context.Context, session identity.Session, id string) (finance.Export, error) {
	if !canonicalID(id) {
		return finance.Export{}, checkout.ErrValidation
	}
	proof, securityErr := s.exportSecurityProof(ctx)
	h, historyErr := s.verifiedHistory(ctx)
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.Export, error) {
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return finance.Export{}, err
		}
		a, err := s.exportBrowser(ctx, tx, session)
		if err != nil {
			return finance.Export{}, err
		}
		v, err := loadExport(ctx, tx, id)
		if err != nil {
			return finance.Export{}, err
		}
		if v.created.ActorID != a.ID || !v.confirmed {
			return finance.Export{}, checkout.ErrNotFound
		}
		current, err := financialReadCurrent(ctx, tx, h, historyErr == nil)
		if err != nil {
			return finance.Export{}, err
		}
		return s.exportView(ctx, tx, v, proof, current && securityErr == nil)
	})
}

func (s *PaymentStore) ExportArtifact(ctx context.Context, session identity.Session, id string) (finance.ExportArtifact, error) {
	if !canonicalID(id) {
		return finance.ExportArtifact{}, checkout.ErrValidation
	}
	proof, err := s.exportSecurityProof(ctx)
	if err != nil {
		return finance.ExportArtifact{}, err
	}
	h, err := s.verifiedHistory(ctx)
	if err != nil {
		return finance.ExportArtifact{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.ExportArtifact, error) {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return finance.ExportArtifact{}, err
		}
		a, err := s.exportBrowser(ctx, tx, session)
		if err != nil {
			return finance.ExportArtifact{}, err
		}
		v, err := loadExport(ctx, tx, id)
		if err != nil {
			return finance.ExportArtifact{}, err
		}
		if v.created.ActorID != a.ID || !v.confirmed {
			return finance.ExportArtifact{}, checkout.ErrNotFound
		}
		current, err := financialReadCurrent(ctx, tx, h, true)
		if err != nil {
			return finance.ExportArtifact{}, err
		}
		if !current {
			return finance.ExportArtifact{}, checkout.ErrRecovery
		}
		if err := s.exportWorkAuthority(ctx, tx, v.created, proof); err != nil {
			return finance.ExportArtifact{}, err
		}
		if err := requireCurrentExport(ctx, tx, id, a.ID, v.created.Request); err != nil {
			return finance.ExportArtifact{}, err
		}
		var now time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return finance.ExportArtifact{}, err
		}
		if v.view(now).Status != "ready" || v.result == nil || v.result.Result.Artifact == nil {
			return finance.ExportArtifact{}, checkout.ErrConflict
		}
		return *v.result.Result.Artifact, nil
	})
}
