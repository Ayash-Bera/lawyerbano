package db

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type exportCreated struct {
	ID               string                `json:"id"`
	ActorID          string                `json:"actor_id"`
	Request          finance.ExportRequest `json:"request"`
	From             time.Time             `json:"from_at"`
	To               time.Time             `json:"to_at"`
	Role             string                `json:"actor_role"`
	SecurityRevision int64                 `json:"security_revision"`
	CreatedAt        time.Time             `json:"created_at"`
	AuditID          string                `json:"audit_id"`
}

type exportRecorded struct {
	Request      exportCreated        `json:"request"`
	OperationID  string               `json:"operation_id"`
	Result       finance.ExportResult `json:"result"`
	ResultSHA256 string               `json:"result_sha256"`
	RecordedAt   time.Time            `json:"recorded_at"`
	ExpiresAt    *time.Time           `json:"expires_at"`
	AuditID      string               `json:"audit_id"`
}

func (s *PaymentStore) CreateExport(ctx context.Context, session identity.Session, id string, in finance.ExportRequest) (finance.Operation, error) {
	from, to, err := finance.ValidateExportRequest(in)
	if err != nil || !canonicalID(id) || !canonicalID(session.Account.ID) {
		return finance.Operation{}, checkout.ErrValidation
	}
	proof, err := s.exportSecurityProof(ctx)
	if err != nil {
		return finance.Operation{}, err
	}
	check := func(ctx context.Context, tx pgx.Tx, replay bool) error {
		if _, err := s.exportBrowser(ctx, tx, session); err != nil {
			return err
		}
		if _, _, err := s.exportAuthority(ctx, tx, session.Account.ID, in.Scope, proof); err != nil {
			return err
		}
		if replay {
			var confirmed bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.financial_operations WHERE id=$1 AND actor_id=$2 AND kind='export_request' AND state='confirmed')`, id, session.Account.ID).Scan(&confirmed); err != nil {
				return err
			}
			if confirmed {
				return nil
			}
		}
		current, blocked, err := currentExportRequest(ctx, tx, session.Account.ID, in)
		if err != nil {
			return err
		}
		if blocked && current != id {
			return checkout.ErrConflict
		}
		return nil
	}
	if err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.accounts.lockGuard(ctx, tx); err != nil {
			return err
		}
		return check(ctx, tx, true)
	}); err != nil {
		return finance.Operation{}, err
	}
	reserve := func(ctx context.Context, tx pgx.Tx) error {
		if err := check(ctx, tx, false); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'export',$1)`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO app.finance_export_current_requests(actor_id,dataset,scope_kind,scope_id,from_day,to_day,operation_id) VALUES($1,$2,$3,$4,$5::date,$6::date,$7) ON CONFLICT(actor_id,dataset,scope_kind,scope_id,from_day,to_day) DO UPDATE SET operation_id=excluded.operation_id`, session.Account.ID, in.Dataset, in.Scope.Kind, in.Scope.ID, in.From, in.To, id)
		return err
	}
	_, opErr := s.critical(ctx, id, "export_request", session.Account.ID, "", in, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if err := check(ctx, tx, false); err != nil {
			return nil, err
		}
		if err := requireCurrentExport(ctx, tx, id, session.Account.ID, in); err != nil {
			return nil, err
		}
		a, revision, err := s.exportAuthority(ctx, tx, session.Account.ID, in.Scope, proof)
		if err != nil {
			return nil, err
		}
		v := exportCreated{ID: id, ActorID: a.ID, Request: in, From: from, To: to, Role: a.Role, SecurityRevision: revision, AuditID: uuid.NewString()}
		err = tx.QueryRow(ctx, `INSERT INTO app.finance_exports(id,actor_id,dataset,scope_kind,scope_id,from_day,to_day,from_at,to_at,actor_role,security_revision,last_operation_id) VALUES($1,$2,$3,$4,$5,$6::date,$7::date,$8,$9,$10,$11,$1) RETURNING created_at`, id, a.ID, in.Dataset, in.Scope.Kind, in.Scope.ID, in.From, in.To, from, to, a.Role, revision).Scan(&v.CreatedAt)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.audit_events(id,actor_id,action,resource_id,revision,operation_id,reason) VALUES($1,$2,'export_request',$3,1,$3,'scoped export request')`, v.AuditID, a.ID, id)
		if err == nil {
			err = s.exportWorkAuthority(ctx, tx, v, proof)
		}
		return v, err
	})
	if opErr != nil && !errors.Is(opErr, checkout.ErrPending) {
		return finance.Operation{}, opErr
	}
	op, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.Operation, error) {
		return exportOperation(ctx, tx, id, session.Account.ID)
	})
	if err != nil {
		return finance.Operation{}, err
	}
	return op, opErr
}

func currentExportRequest(ctx context.Context, tx pgx.Tx, actor string, in finance.ExportRequest) (string, bool, error) {
	var id, state string
	var body []byte
	err := tx.QueryRow(ctx, `SELECT o.id,o.state,o.result_body FROM app.finance_export_current_requests c JOIN app.financial_operations o ON o.id=c.operation_id WHERE c.actor_id=$1 AND c.dataset=$2 AND c.scope_kind=$3 AND c.scope_id=$4 AND c.from_day=$5::date AND c.to_day=$6::date`, actor, in.Dataset, in.Scope.Kind, in.Scope.ID, in.From, in.To).Scan(&id, &state, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if state != "confirmed" {
		return id, true, nil
	}
	var r financialResult
	if json.Unmarshal(body, &r) != nil {
		return id, true, checkout.ErrRecovery
	}
	if r.Error != "" {
		return id, false, nil
	}
	v, err := loadExport(ctx, tx, id)
	if err != nil {
		return id, true, err
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return id, true, err
	}
	view := v.view(now)
	return id, view.Status != "failed" && view.Status != "expired", nil
}

func requireCurrentExport(ctx context.Context, tx pgx.Tx, id, actor string, in finance.ExportRequest) error {
	var current string
	err := tx.QueryRow(ctx, `SELECT operation_id FROM app.finance_export_current_requests WHERE actor_id=$1 AND dataset=$2 AND scope_kind=$3 AND scope_id=$4 AND from_day=$5::date AND to_day=$6::date`, actor, in.Dataset, in.Scope.Kind, in.Scope.ID, in.From, in.To).Scan(&current)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && current != id {
		return checkout.ErrConflict
	}
	return err
}

func (s *PaymentStore) PendingExports(ctx context.Context, limit int) ([]string, error) {
	if limit < 1 || limit > 100 {
		return nil, checkout.ErrValidation
	}
	h, err := s.verifiedHistory(ctx)
	if err != nil {
		return nil, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return nil, err
		}
		ok, err := financialReadCurrent(ctx, tx, h, true)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, checkout.ErrRecovery
		}
		rows, err := tx.Query(ctx, `SELECT e.id FROM app.finance_exports e JOIN app.financial_operations o ON o.id=e.id JOIN app.finance_export_current_requests c ON c.operation_id=e.id WHERE e.status IN ('queued','running') AND e.last_operation_id=e.id AND o.state='confirmed' ORDER BY e.created_at,e.id LIMIT $1`, limit)
		if err != nil {
			return nil, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if ids == nil {
			ids = []string{}
		}
		return ids, err
	})
}

func (s *PaymentStore) LoadExportWork(ctx context.Context, id string) (finance.ExportWork, error) {
	if !canonicalID(id) {
		return finance.ExportWork{}, checkout.ErrValidation
	}
	proof, err := s.exportSecurityProof(ctx)
	if err != nil {
		return finance.ExportWork{}, err
	}
	h, err := s.verifiedHistory(ctx)
	if err != nil {
		return finance.ExportWork{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (finance.ExportWork, error) {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return finance.ExportWork{}, err
		}
		ok, err := financialReadCurrent(ctx, tx, h, true)
		if err != nil {
			return finance.ExportWork{}, err
		}
		if !ok {
			return finance.ExportWork{}, checkout.ErrRecovery
		}
		v, err := loadExport(ctx, tx, id)
		if err != nil {
			return finance.ExportWork{}, err
		}
		if !v.confirmed || v.lastID != id || (v.status != "queued" && v.status != "running") {
			return finance.ExportWork{}, checkout.ErrConflict
		}
		if err := requireCurrentExport(ctx, tx, id, v.created.ActorID, v.created.Request); err != nil {
			return finance.ExportWork{}, err
		}
		if err := s.exportWorkAuthority(ctx, tx, v.created, proof); err != nil {
			return finance.ExportWork{}, err
		}
		if _, err := tx.Exec(ctx, `UPDATE app.finance_exports SET status='running' WHERE id=$1`, id); err != nil {
			return finance.ExportWork{}, err
		}
		if err := s.exportWorkAuthority(ctx, tx, v.created, proof); err != nil {
			return finance.ExportWork{}, err
		}
		c := v.created
		return finance.ExportWork{ID: id, OperationID: id, ActorID: c.ActorID, Request: c.Request, From: c.From, To: c.To, CreatedAt: c.CreatedAt}, nil
	})
}

func (s *PaymentStore) RecordExportResult(ctx context.Context, id, requestOperationID string, result finance.ExportResult) error {
	if id != requestOperationID || !canonicalID(id) || finance.ValidateExportResult(id, result) != nil {
		return checkout.ErrValidation
	}
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(body)
	opID := uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("export-result:v1|%s|%x", requestOperationID, digest))).String()
	proof, err := s.exportSecurityProof(ctx)
	if err != nil {
		return err
	}
	check := func(ctx context.Context, tx pgx.Tx) (exportRecord, error) {
		v, err := loadExport(ctx, tx, id)
		if err != nil {
			return v, err
		}
		if !v.confirmed {
			return v, checkout.ErrRecovery
		}
		if v.lastID != id && v.lastID != opID {
			return v, checkout.ErrConflict
		}
		if err := requireCurrentExport(ctx, tx, id, v.created.ActorID, v.created.Request); err != nil {
			return v, err
		}
		err = s.exportWorkAuthority(ctx, tx, v.created, proof)
		if err != nil && !(result.ErrorCode == "permission_changed" && (errors.Is(err, identity.ErrForbidden) || errors.Is(err, identity.ErrSecurityUnavailable) || errors.Is(err, identity.ErrUnauthenticated))) {
			return v, err
		}
		return v, nil
	}
	v, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (exportRecord, error) {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return exportRecord{}, err
		}
		return check(ctx, tx)
	})
	if err != nil {
		return err
	}
	payload := struct {
		RequestOperationID string               `json:"request_operation_id"`
		Result             finance.ExportResult `json:"result"`
	}{requestOperationID, result}
	_, err = s.critical(ctx, opID, "export_result", v.created.ActorID, "", payload, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := check(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO app.finance_operation_resources(operation_id,resource_kind,resource_id) VALUES($1,'export',$2)`, opID, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE app.finance_exports SET last_operation_id=$2 WHERE id=$1`, id, opID)
		return err
	}, func(ctx context.Context, tx pgx.Tx) (any, error) {
		v, err := check(ctx, tx)
		if err != nil {
			return nil, err
		}
		r := exportRecorded{Request: v.created, OperationID: opID, Result: result, ResultSHA256: fmt.Sprintf("%x", digest), AuditID: uuid.NewString()}
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&r.RecordedAt); err != nil {
			return nil, err
		}
		var key, hash *string
		var size *int64
		var rows *int
		var code *string
		status := "failed"
		if a := result.Artifact; a != nil {
			key, hash, size, rows = &a.ObjectKey, &a.SHA256, &a.Size, &a.RowCount
			expiry := r.RecordedAt.Add(finance.ExportLifetime)
			r.ExpiresAt = &expiry
			status = "ready"
		} else {
			code = &result.ErrorCode
			if result.ErrorCode == "permission_changed" {
				status = "held"
			}
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.finance_export_results(operation_id,export_id,result_body,result_sha256,object_key,sha256,size,row_count,error_code,recorded_at,expires_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, opID, id, body, digest[:], key, hash, size, rows, code, r.RecordedAt, r.ExpiresAt)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `UPDATE app.finance_exports SET status=$2 WHERE id=$1`, id, status); err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.audit_events(id,actor_id,action,resource_id,revision,operation_id,reason) VALUES($1,$2,'export_result',$3,1,$4,$5)`, r.AuditID, v.created.ActorID, id, opID, "scoped export "+status)
		if err == nil && result.ErrorCode != "permission_changed" {
			err = s.exportWorkAuthority(ctx, tx, v.created, proof)
		}
		return r, err
	})
	return err
}
