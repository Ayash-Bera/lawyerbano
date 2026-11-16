package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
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
	ProviderIssuer   string                `json:"provider_issuer"`
	ProviderSubject  string                `json:"provider_subject"`
	PasswordReset    string                `json:"password_reset_baseline"`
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
	_, opErr := s.exportCritical(ctx, id, "export_request", session.Account.ID, in, reserve, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if err := check(ctx, tx, false); err != nil {
			return nil, err
		}
		if err := requireCurrentExport(ctx, tx, id, session.Account.ID, in); err != nil {
			return nil, err
		}
		a, baseline, err := s.exportAuthority(ctx, tx, session.Account.ID, in.Scope, proof)
		if err != nil {
			return nil, err
		}
		v := exportCreated{ID: id, ActorID: a.ID, Request: in, From: from, To: to, Role: a.Role, SecurityRevision: baseline.Revision, ProviderIssuer: baseline.Issuer, ProviderSubject: baseline.Subject, PasswordReset: baseline.PasswordReset, AuditID: uuid.NewString()}
		err = tx.QueryRow(ctx, `INSERT INTO app.finance_exports(id,actor_id,dataset,scope_kind,scope_id,from_day,to_day,from_at,to_at,actor_role,security_revision,provider_issuer,provider_subject,password_reset_baseline,last_operation_id) VALUES($1,$2,$3,$4,$5,$6::date,$7::date,$8,$9,$10,$11,$12,$13,$14,$1) RETURNING created_at`, id, a.ID, in.Dataset, in.Scope.Kind, in.Scope.ID, in.From, in.To, from, to, a.Role, v.SecurityRevision, v.ProviderIssuer, v.ProviderSubject, v.PasswordReset).Scan(&v.CreatedAt)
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
	o, err := currentExportOperation(ctx, tx, actor, in)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	id := o.ID
	if o.State != "confirmed" {
		return id, true, nil
	}
	var r financialResult
	if json.Unmarshal(o.Result, &r) != nil {
		return id, true, checkout.ErrRecovery
	}
	if r.Error != "" {
		return id, false, nil
	}
	v, err := loadExport(ctx, tx, id)
	if err != nil {
		return id, true, err
	}
	// A confirmed rejection permits explicit replacement without reopening the old work.
	if v.confirmed && v.lastID != id && v.lastState == "confirmed" && v.lastError != "" && v.result == nil {
		return id, false, nil
	}
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return id, true, err
	}
	view := v.view(now)
	return id, view.Status != "failed" && view.Status != "expired", nil
}

func currentExportOperation(ctx context.Context, tx pgx.Tx, actor string, in finance.ExportRequest) (financialOperation, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT operation_id FROM app.finance_export_current_requests WHERE actor_id=$1 AND dataset=$2 AND scope_kind=$3 AND scope_id=$4 AND from_day=$5::date AND to_day=$6::date`, actor, in.Dataset, in.Scope.Kind, in.Scope.ID, in.From, in.To).Scan(&id)
	if err != nil {
		return financialOperation{}, err
	}
	o, err := scanFinancial(tx.QueryRow(ctx, "SELECT "+financialColumns+" FROM app.financial_operations WHERE id=$1", id))
	if err != nil {
		return o, checkout.ErrRecovery
	}
	body, err := json.Marshal(in)
	if err != nil {
		return o, err
	}
	digest := sha256.Sum256(append([]byte("export_request|"+actor+"||"), body...))
	intent, err := json.Marshal(map[string]any{"epoch": o.Epoch, "operation_id": id, "kind": "export_request", "actor_id": actor, "order_id": "", "request_sha256": fmt.Sprintf("%x", digest), "request": json.RawMessage(body)})
	if err != nil {
		return o, err
	}
	if o.ActorID != actor || o.Kind != "export_request" || o.OrderID != "" || !bytes.Equal(o.Hash, digest[:]) || !bytes.Equal(o.Intent, intent) {
		return o, checkout.ErrRecovery
	}
	var bound bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app.finance_operation_resources WHERE operation_id=$1 AND resource_kind='export' AND resource_id=$1)`, id).Scan(&bound); err != nil {
		return o, err
	}
	if !bound {
		return o, checkout.ErrRecovery
	}
	return o, nil
}

func requireCurrentExport(ctx context.Context, tx pgx.Tx, id, actor string, in finance.ExportRequest) error {
	o, err := currentExportOperation(ctx, tx, actor, in)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && o.ID != id {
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
	_, err = s.exportCritical(ctx, opID, "export_result", v.created.ActorID, payload, func(ctx context.Context, tx pgx.Tx) error {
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

type exportProofPhase int

const (
	exportProofBefore exportProofPhase = iota
	exportProofReserve
	exportProofApply
)

type exportFinanceProof struct {
	history financialHistory
	own     financialOperation
}

func (s *PaymentStore) exportFinancialProof(ctx context.Context, id, kind, actor string, payload any, intentRecorded bool) (exportFinanceProof, error) {
	if s.journal == nil {
		return exportFinanceProof{}, checkout.ErrRecovery
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return exportFinanceProof{}, err
	}
	digest := sha256.Sum256(append([]byte(kind+"|"+actor+"||"), body...))
	p, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (exportFinanceProof, error) {
		p := exportFinanceProof{}
		var err error
		p.history.Epoch, p.history.Revision, err = s.lock(ctx, tx)
		if err != nil {
			return p, err
		}
		intent, err := json.Marshal(map[string]any{"epoch": p.history.Epoch, "operation_id": id, "kind": kind, "actor_id": actor, "order_id": "", "request_sha256": fmt.Sprintf("%x", digest), "request": json.RawMessage(body)})
		if err != nil {
			return p, err
		}
		p.own = financialOperation{ID: id, Kind: kind, ActorID: actor, Epoch: p.history.Epoch, Intent: intent, Hash: digest[:]}
		rows, err := tx.Query(ctx, "SELECT "+financialColumns+" FROM app.financial_operations ORDER BY id LIMIT 501")
		if err != nil {
			return p, err
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			o, err := scanFinancial(rows)
			if err != nil {
				return p, err
			}
			count++
			if count > 500 || o.Epoch != p.history.Epoch {
				return p, checkout.ErrRecovery
			}
			if o.ID == id {
				if o.ActorID != actor || o.Kind != kind || o.OrderID != "" || !bytes.Equal(o.Hash, digest[:]) || !bytes.Equal(o.Intent, intent) {
					return p, checkout.ErrConflict
				}
				p.own = o
				if o.State == "prepared" || o.State == "applied" {
					continue
				}
			}
			if o.State != "confirmed" {
				return p, checkout.ErrRecovery
			}
			p.history.Records = append(p.history.Records, recovery.Evidence{OperationID: o.ID, Stage: "intent", Kind: o.Kind, Body: o.Intent}, recovery.Evidence{OperationID: o.ID, Stage: "applied", Kind: o.Kind, Body: financeReceipt(o)})
		}
		return p, rows.Err()
	})
	if err != nil {
		return p, err
	}
	records := append([]recovery.Evidence(nil), p.history.Records...)
	first, last := 0, 0
	if p.own.State == "prepared" {
		last = 1
		if intentRecorded {
			first = 1
		}
	} else if p.own.State == "applied" {
		first, last = 1, 2
	}
	if last > 0 {
		records = append(records, recovery.Evidence{OperationID: id, Stage: "intent", Kind: kind, Body: p.own.Intent})
	}
	if last == 2 {
		records = append(records, recovery.Evidence{OperationID: id, Stage: "applied", Kind: kind, Body: financeReceipt(p.own)})
	}
	verified := false
	// Only this exact pending operation may have an unfinished receipt set.
	for n := last; n >= first; n-- {
		err := s.journal.Verify(ctx, p.history.Epoch, records[:len(p.history.Records)+n])
		if err == nil {
			verified = true
			break
		}
		if !errors.Is(err, recovery.ErrHeld) {
			break
		}
	}
	if !verified {
		return p, checkout.ErrRecovery
	}
	err = withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, _, err := s.lock(ctx, tx); err != nil {
			return err
		}
		return p.current(ctx, tx, exportProofBefore)
	})
	return p, err
}

func (p exportFinanceProof) current(ctx context.Context, tx pgx.Tx, phase exportProofPhase) error {
	h, want := p.history, p.own
	if phase == exportProofReserve && want.State == "" {
		want.State = "prepared"
	}
	if phase == exportProofApply && want.State != "prepared" {
		return checkout.ErrRecovery
	}
	current, err := financialReadCurrent(ctx, tx, h, true)
	if err != nil {
		return err
	}
	if !current {
		return checkout.ErrRecovery
	}
	rows, err := tx.Query(ctx, "SELECT "+financialColumns+" FROM app.financial_operations ORDER BY id LIMIT 501")
	if err != nil {
		return err
	}
	defer rows.Close()
	i, count, found := 0, 0, false
	for rows.Next() {
		o, err := scanFinancial(rows)
		if err != nil {
			return err
		}
		count++
		if count > 500 || o.Epoch != h.Epoch {
			return checkout.ErrRecovery
		}
		if o.ID == want.ID {
			found = true
			if o.State != want.State || o.ActorID != want.ActorID || o.Kind != want.Kind || o.OrderID != want.OrderID || !bytes.Equal(o.Hash, want.Hash) || !bytes.Equal(o.Intent, want.Intent) || !bytes.Equal(o.Result, want.Result) {
				return checkout.ErrRecovery
			}
			if o.State != "confirmed" {
				continue
			}
		}
		if o.State != "confirmed" || i+1 >= len(h.Records) {
			return checkout.ErrRecovery
		}
		a, b := h.Records[i], h.Records[i+1]
		if a.OperationID != o.ID || b.OperationID != o.ID || a.Kind != o.Kind || b.Kind != o.Kind || !bytes.Equal(a.Body, o.Intent) || !bytes.Equal(b.Body, financeReceipt(o)) {
			return checkout.ErrRecovery
		}
		i += 2
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if i != len(h.Records) || found != (want.State != "") {
		return checkout.ErrRecovery
	}
	return nil
}

type exportIntentJournal struct {
	recovery.EvidenceJournal
	id          string
	verified    bool
	afterIntent func(context.Context) error
}

func (j *exportIntentJournal) Record(ctx context.Context, e recovery.Evidence) error {
	if err := j.EvidenceJournal.Record(ctx, e); err != nil {
		return err
	}
	if !j.verified && e.OperationID == j.id && e.Stage == "intent" {
		if err := j.afterIntent(ctx); err != nil {
			return err
		}
		j.verified = true
	}
	return nil
}

func (s *PaymentStore) exportCritical(ctx context.Context, id, kind, actor string, payload any, reserve func(context.Context, pgx.Tx) error, apply func(context.Context, pgx.Tx) (any, error)) (json.RawMessage, error) {
	proof, err := s.exportFinancialProof(ctx, id, kind, actor, payload, false)
	if err != nil {
		return nil, err
	}
	local := *s
	local.journal = &exportIntentJournal{EvidenceJournal: s.journal, id: id, afterIntent: func(ctx context.Context) error {
		var err error
		proof, err = s.exportFinancialProof(ctx, id, kind, actor, payload, true)
		return err
	}}
	return local.critical(ctx, id, kind, actor, "", payload, func(ctx context.Context, tx pgx.Tx) error {
		if err := proof.current(ctx, tx, exportProofReserve); err != nil {
			return err
		}
		return reserve(ctx, tx)
	}, func(ctx context.Context, tx pgx.Tx) (any, error) {
		if err := proof.current(ctx, tx, exportProofApply); err != nil {
			return nil, err
		}
		return apply(ctx, tx)
	})
}
