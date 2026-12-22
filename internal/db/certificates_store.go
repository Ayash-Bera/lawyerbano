package db

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attendance"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type CertificateAttendance interface {
	ProofFinalization(context.Context, string) ([]attendance.ClassDisposition, attendance.CurrentFence, error)
	ProofEnrollment(context.Context, string, string) ([]attendance.FinalAttendanceRef, attendance.CurrentFence, error)
	ResolveFinalAttendance(context.Context, attendance.FinalAttendanceRef) (attendance.FinalAttendanceRef, error)
	PrepareCertificateFence(context.Context, attendance.CurrentFence) (func(context.Context, pgx.Tx) error, error)
}
type CertificateOptions struct {
	Approval    certificates.Approval
	FilesOrigin string
	RateKey     []byte
}
type CertificateStore struct {
	pool        *pgxpool.Pool
	accounts    *IdentityStore
	payments    *PaymentStore
	attendance  CertificateAttendance
	journal     recovery.EvidenceJournal
	options     CertificateOptions
	queueCursor atomic.Int64
	counted     bool
}

func NewCertificateStore(pool *pgxpool.Pool, accounts *IdentityStore, payments *PaymentStore, attendance CertificateAttendance, journal recovery.EvidenceJournal, options CertificateOptions) *CertificateStore {
	options.Approval.RecordUntil = options.Approval.RecordUntil.UTC().Truncate(time.Microsecond)
	options.Approval.DocumentUntil = options.Approval.DocumentUntil.UTC().Truncate(time.Microsecond)
	options.Approval.PublicUntil = options.Approval.PublicUntil.UTC().Truncate(time.Microsecond)
	return &CertificateStore{pool: pool, accounts: accounts, payments: payments, attendance: attendance, journal: journal, options: options}
}
func (s *CertificateStore) ready() error {
	if s == nil || s.pool == nil || s.accounts == nil || s.accounts.journal == nil || s.journal == nil {
		return certificates.ErrUnavailable
	}
	return nil
}

type certificateOperation struct {
	ID, Kind, ActorID, BatchID, State, TaskID            string
	Epoch                                                int64
	Hash, Intent, Result                                 []byte
	CreatedAt, AdmittedAt, AdmissionUntil, PreparedUntil time.Time
}

const certificateOperationColumns = "id,kind,actor_id,batch_id,state,coalesce(task_id::text,''),source_epoch,request_hash,intent,result,created_at,admitted_at,admission_until,prepared_until"

func scanCertificateOperation(row pgx.Row) (certificateOperation, error) {
	var o certificateOperation
	err := row.Scan(&o.ID, &o.Kind, &o.ActorID, &o.BatchID, &o.State, &o.TaskID, &o.Epoch, &o.Hash, &o.Intent, &o.Result, &o.CreatedAt, &o.AdmittedAt, &o.AdmissionUntil, &o.PreparedUntil)
	return o, err
}

type certificateIntent struct {
	Epoch          int64                                 `json:"epoch"`
	ID             string                                `json:"operation_id"`
	Kind           string                                `json:"kind"`
	ActorID        string                                `json:"actor_id"`
	BatchID        string                                `json:"batch_id"`
	TaskID         string                                `json:"task_id,omitempty"`
	RequestSHA256  string                                `json:"request_sha256"`
	Authority      live.Authority                        `json:"authority"`
	Request        json.RawMessage                       `json:"request"`
	Candidate      json.RawMessage                       `json:"candidate"`
	CreatedAt      time.Time                             `json:"created_at"`
	AdmittedAt     time.Time                             `json:"admitted_at"`
	AdmissionUntil time.Time                             `json:"admission_until"`
	PreparedUntil  time.Time                             `json:"prepared_until"`
	Command        *recovery.CertificateCommandRequestV2 `json:"command,omitempty"`
	CapacityGraph  *certificateCapacityGraph             `json:"capacity_graph,omitempty"`
	CapacityV2     *certificateCommandCapacityReference  `json:"capacity_v2,omitempty"`
}
type certificateResult struct {
	Error   string               `json:"error,omitempty"`
	Receipt certificates.Receipt `json:"receipt"`
	Data    json.RawMessage      `json:"data,omitempty"`
}

func certificateConfirmedCandidate(o certificateOperation) (certificateIntent, error) {
	var in certificateIntent
	var result certificateResult
	if o.State != "confirmed" || certificateDecode(o.Intent, &in) != nil || certificateDecode(o.Result, &result) != nil || result.Error != "" || result.Receipt.State != "confirmed" || !bytes.Equal(result.Data, in.Candidate) {
		return in, certificates.ErrRecovery
	}
	return in, nil
}

type certificateHistory struct {
	Epoch, Revision int64
	Operations      []certificateOperation
	Counted         *certificateCountedHistory
}
type certificateProof struct {
	Security securityHistory
	History  certificateHistory
}

func certificateJSON(v any) []byte    { b, _ := json.Marshal(v); return b }
func certificateHash(v []byte) string { return hex.EncodeToString(hashBytes(v)) }
func certificateReceipt(o certificateOperation) []byte {
	return certificateJSON(struct {
		Epoch        int64           `json:"epoch"`
		IntentSHA256 string          `json:"intent_sha256"`
		Result       json.RawMessage `json:"result"`
	}{o.Epoch, certificateHash(o.Intent), o.Result})
}
func certificateHistoryAt(ctx context.Context, tx pgx.Tx) (certificateHistory, error) {
	h := certificateHistory{Operations: []certificateOperation{}}
	var held bool
	if err := tx.QueryRow(ctx, "SELECT epoch,held,(SELECT revision FROM app.certificate_guard WHERE singleton) FROM app.recovery_barrier WHERE singleton").Scan(&h.Epoch, &held, &h.Revision); err != nil {
		return h, err
	}
	if held {
		return h, certificates.ErrRecovery
	}
	rows, err := tx.Query(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations ORDER BY id LIMIT 501")
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		o, err := scanCertificateOperation(rows)
		if err != nil {
			return h, err
		}
		if len(h.Operations) >= 500 || o.Epoch != h.Epoch {
			return h, certificates.ErrRecovery
		}
		var i certificateIntent
		if json.Unmarshal(o.Intent, &i) != nil || i.ID != o.ID || i.Kind != o.Kind || i.ActorID != o.ActorID || i.BatchID != o.BatchID || i.TaskID != o.TaskID || i.Epoch != o.Epoch || i.RequestSHA256 != hex.EncodeToString(o.Hash) || !bytes.Equal(hashBytes(i.Request), o.Hash) || i.Authority.AccountID != o.ActorID {
			return h, certificates.ErrRecovery
		}
		if !i.CreatedAt.Equal(o.CreatedAt) || !i.AdmittedAt.Equal(o.AdmittedAt) || !i.AdmissionUntil.Equal(o.AdmissionUntil) || !i.PreparedUntil.Equal(o.PreparedUntil) || !validCertificateWindow(i) {
			return h, certificates.ErrRecovery
		}
		h.Operations = append(h.Operations, o)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return h, err
	}
	counted, err := certificateCountedHistoryAt(ctx, tx)
	if err != nil {
		return h, err
	}
	h.Counted = &counted
	return h, nil
}
func (s *CertificateStore) proof(ctx context.Context, own, minimum string) (certificateProof, error) {
	var p certificateProof
	if err := s.ready(); err != nil {
		return p, err
	}
	var err error
	p.Security, err = s.accounts.history(ctx)
	if err != nil {
		return p, err
	}
	if err = s.accounts.journal.Verify(ctx, p.Security.Epoch, p.Security.Records); err != nil {
		return p, certificates.ErrRecovery
	}
	p.History, err = withCertificateTx(ctx, s.pool, certificateHistoryAt)
	if err != nil {
		return p, err
	}
	if p.History.Epoch != p.Security.Epoch {
		return p, certificates.ErrRecovery
	}
	if s.counted {
		err = validateCertificateCountedHistory(p.History)
	} else {
		err = certificateLegacyHistory(p.History)
	}
	if err != nil {
		return p, err
	}
	records := []recovery.Evidence{}
	var pending *certificateOperation
	for j := range p.History.Operations {
		o := p.History.Operations[j]
		if o.State != "confirmed" {
			if o.ID != own || pending != nil {
				return p, certificates.ErrRecovery
			}
			pending = &o
			continue
		}
		records = append(records, recovery.Evidence{OperationID: o.ID, Kind: "certificate_" + o.Kind, Stage: "intent", Body: o.Intent}, recovery.Evidence{OperationID: o.ID, Kind: "certificate_" + o.Kind, Stage: "applied", Body: certificateReceipt(o)})
	}
	candidates := [][]recovery.Evidence{}
	if pending == nil || minimum == "" {
		candidates = append(candidates, append([]recovery.Evidence{}, records...))
	}
	if pending != nil {
		records = append(records, recovery.Evidence{OperationID: pending.ID, Kind: "certificate_" + pending.Kind, Stage: "intent", Body: pending.Intent})
		if minimum != "applied" {
			candidates = append(candidates, append([]recovery.Evidence{}, records...))
		}
		if pending.State == "applied" {
			records = append(records, recovery.Evidence{OperationID: pending.ID, Kind: "certificate_" + pending.Kind, Stage: "applied", Body: certificateReceipt(*pending)})
			candidates = append(candidates, records)
		}
	}
	for _, records := range candidates {
		if err = s.journal.Verify(ctx, p.History.Epoch, records); err == nil {
			return p, nil
		}
		if ctx.Err() != nil {
			return p, ctx.Err()
		}
	}
	return p, certificates.ErrRecovery
}
func (s *CertificateStore) lockProof(ctx context.Context, tx pgx.Tx, p certificateProof, ids ...string) error {
	if err := s.accounts.lockGuard(ctx, tx); err != nil {
		return err
	}
	if err := lockAnchors(ctx, tx, false, ids...); err != nil {
		return err
	}
	if s.counted {
		if s.payments == nil {
			return certificates.ErrUnavailable
		}
		if _, _, err := s.payments.lock(ctx, tx); err != nil {
			return err
		}
		var revision int64
		if err := tx.QueryRow(ctx, "SELECT app.lock_live_guard()").Scan(&revision); err != nil {
			return err
		}
	}
	var epoch int64
	if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
		return err
	}
	if check, ok := ctx.Value(certificateFenceKey{}).(func(context.Context, pgx.Tx) error); ok {
		if err := check(ctx, tx); err != nil {
			return err
		}
	}
	var revision int64
	if err := tx.QueryRow(ctx, "SELECT revision FROM app.certificate_guard WHERE singleton FOR UPDATE").Scan(&revision); err != nil {
		return err
	}
	return s.checkProof(ctx, tx, p)
}
func (s *CertificateStore) checkProof(ctx context.Context, tx pgx.Tx, p certificateProof) error {
	if err := exportSecurityCurrent(ctx, tx, p.Security); err != nil {
		return err
	}
	h, err := certificateHistoryAt(ctx, tx)
	if err != nil {
		return err
	}
	if !bytes.Equal(certificateJSON(h), certificateJSON(p.History)) {
		return certificates.ErrRecovery
	}
	return nil
}
func (s *CertificateStore) actor(ctx context.Context, tx pgx.Tx, session identity.Session, super bool) (live.Authority, error) {
	access := NewLiveStore(s.pool, s.accounts, nil, nil, LiveOptions{})
	var a live.Authority
	var e error
	if super {
		_, a, e = access.browserActor(ctx, tx, session, "super_admin")
	} else {
		_, a, e = access.browserActor(ctx, tx, session)
	}
	if e != nil {
		return a, e
	}
	var valid bool
	e = tx.QueryRow(ctx, `SELECT NOT s.revoked AND s.rotation_id IS NULL AND s.security_pending IS NULL
 AND s.access_expires_at>clock_timestamp() AND s.absolute_expires_at>clock_timestamp() AND s.idle_expires_at>clock_timestamp()
 AND x.checked_at<=clock_timestamp() AND x.checked_at>clock_timestamp()-interval '5 minutes'
 FROM app.identity_sessions s JOIN app.accounts u ON u.id=s.account_id
 JOIN app.identity_security x ON x.issuer=u.provider_issuer AND x.subject=u.provider_subject
 WHERE s.id=$1 AND s.account_id=$2 AND s.generation=$3`, session.ID, session.Account.ID, session.Generation).Scan(&valid)
	if e != nil {
		return a, e
	}
	if !valid {
		return a, identity.ErrSessionStale
	}
	return a, nil
}
func (s *CertificateStore) background(ctx context.Context, tx pgx.Tx, a live.Authority) error {
	_, err := NewLiveStore(s.pool, s.accounts, nil, nil, LiveOptions{}).backgroundActor(ctx, tx, a, "super_admin")
	return err
}
func certificateBump(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "UPDATE app.certificate_guard SET revision=revision+1 WHERE singleton")
	return err
}
func certificateResultError(raw []byte) (certificates.Receipt, error) {
	var r certificateResult
	if json.Unmarshal(raw, &r) != nil {
		return r.Receipt, certificates.ErrRecovery
	}
	switch r.Error {
	case "":
		return r.Receipt, nil
	case "conflict":
		return r.Receipt, certificates.ErrConflict
	case "not_found":
		return r.Receipt, certificates.ErrNotFound
	case "operation_aborted":
		return r.Receipt, certificates.ErrExhausted
	default:
		return r.Receipt, certificates.ErrUnavailable
	}
}

type certificateCommand struct {
	ID, Kind, ActorID, BatchID, TaskID string
	Request                            any
	Refresh                            func(context.Context) error
	Replay                             certificateAuthorize
	Anchors                            []string
}
type certificateAuthorize func(context.Context, pgx.Tx) (live.Authority, error)
type certificateBuild func(context.Context, pgx.Tx) (any, error)
type certificateEffect func(context.Context, pgx.Tx, certificateOperation, certificateIntent) (certificateResult, error)

func (s *CertificateStore) critical(ctx context.Context, c certificateCommand, authorize certificateAuthorize, build certificateBuild, reserve certificateEffect, apply certificateEffect, confirm certificateEffect) (certificates.Receipt, error) {
	var empty certificates.Receipt
	if counted, ok := ctx.Value(certificateCountedKey{}).(*certificateCountedCommand); ok && counted.cut != nil {
		c.Anchors = append(c.Anchors, counted.cut.anchors...)
		original := authorize
		authorize = func(ctx context.Context, tx pgx.Tx) (live.Authority, error) {
			a, err := original(ctx, tx)
			if err != nil {
				return a, err
			}
			return a, counted.cut.checkAt(ctx, tx)
		}
	}
	request := certificateJSON(c.Request)
	if len(request) > certificates.MaxSnapshotBytes {
		return empty, certificates.ErrValidation
	}
	if c.Replay != nil {
		p, err := s.proof(ctx, c.ID, "")
		if err != nil {
			return empty, err
		}
		for _, old := range p.History.Operations {
			if old.ID != c.ID || old.State != "confirmed" {
				continue
			}
			if old.ActorID != c.ActorID || old.BatchID != c.BatchID || old.Kind != c.Kind || old.TaskID != c.TaskID || !bytes.Equal(old.Hash, hashBytes(request)) {
				return empty, certificates.ErrConflict
			}
			replayContext := certificateFinalContext(context.WithValue(ctx, certificateFenceKey{}, false), func(ctx context.Context, tx pgx.Tx) error { _, err := c.Replay(ctx, tx); return err })
			err = withCertificateTxErr(replayContext, s.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := s.lockProof(ctx, tx, p, append([]string{c.ActorID}, c.Anchors...)...); err != nil {
					return err
				}
				if _, err := c.Replay(ctx, tx); err != nil {
					return err
				}
				return s.checkProof(ctx, tx, p)
			})
			if err != nil {
				return empty, err
			}
			return certificateResultError(old.Result)
		}
	}
	if c.Refresh != nil {
		if err := c.Refresh(ctx); err != nil {
			return empty, err
		}
	}
	p, err := s.proof(ctx, c.ID, "")
	if err != nil {
		return empty, err
	}
	var phaseUntil time.Time
	commitContext := certificateFinalContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := authorize(ctx, tx); err != nil {
			return err
		}
		if s.counted && (c.Kind == "command_close" || c.Kind == "command_fence") {
			// Terminal receipts settle an already reserved inventory; they never admit domain effects.
			return ctx.Err()
		}
		return checkCertificateWindowAt(ctx, tx, phaseUntil)
	})
	o, err := withCertificateTx(commitContext, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateOperation, error) {
		if err := s.lockProof(ctx, tx, p, append([]string{c.ActorID}, c.Anchors...)...); err != nil {
			return certificateOperation{}, err
		}
		a, err := authorize(ctx, tx)
		if err != nil {
			return certificateOperation{}, err
		}
		old, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", c.ID))
		if err == nil {
			if old.ActorID != c.ActorID || old.BatchID != c.BatchID || old.Kind != c.Kind || old.TaskID != c.TaskID || !bytes.Equal(old.Hash, hashBytes(request)) {
				return old, certificates.ErrConflict
			}
			if old.State != "confirmed" {
				phaseUntil = old.PreparedUntil
			}
			return old, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return old, err
		}
		if len(p.History.Operations) >= 500 {
			return old, certificates.ErrUnavailable
		}
		candidate, err := build(ctx, tx)
		if err != nil {
			return old, err
		}
		i := certificateIntent{Epoch: p.History.Epoch, ID: c.ID, Kind: c.Kind, ActorID: c.ActorID, BatchID: c.BatchID, TaskID: c.TaskID, RequestSHA256: certificateHash(request), Authority: a, Request: request, Candidate: certificateJSON(candidate)}
		if err = prepareCertificateWindow(ctx, tx, &i); err != nil {
			return old, err
		}
		if s.counted {
			if err = s.prepareCountedIntentAt(ctx, tx, p.History, &i); err != nil {
				return old, err
			}
		}
		phaseUntil = i.PreparedUntil
		old = certificateOperation{ID: c.ID, Kind: c.Kind, ActorID: c.ActorID, BatchID: c.BatchID, TaskID: c.TaskID, State: "prepared", Epoch: i.Epoch, Hash: hashBytes(request), Intent: certificateJSON(i), CreatedAt: i.CreatedAt, AdmittedAt: i.AdmittedAt, AdmissionUntil: i.AdmissionUntil, PreparedUntil: i.PreparedUntil}
		if len(old.Intent) > certificates.MaxSnapshotBytes {
			return old, certificates.ErrValidation
		}
		if _, err = authorize(ctx, tx); err != nil {
			return old, err
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return old, err
		}
		_, err = tx.Exec(ctx, "INSERT INTO app.certificate_operations(id,kind,actor_id,batch_id,request_hash,intent,source_epoch,state,task_id,created_at,admitted_at,admission_until,prepared_until) VALUES($1,$2,$3,$4,$5,$6,$7,'prepared',nullif($8,'')::uuid,$9,$10,$11,$12)", old.ID, old.Kind, old.ActorID, old.BatchID, old.Hash, old.Intent, old.Epoch, old.TaskID, old.CreatedAt, old.AdmittedAt, old.AdmissionUntil, old.PreparedUntil)
		if err != nil {
			return old, err
		}
		if s.counted {
			if err = s.chargeCountedAt(ctx, tx, p.History, old, i); err != nil {
				return old, err
			}
		}
		if reserve != nil {
			if _, err = reserve(ctx, tx, old, i); err != nil {
				return old, err
			}
		}
		return old, certificateBump(ctx, tx)
	})
	if err != nil {
		return empty, err
	}
	if o.State == "confirmed" {
		return certificateResultError(o.Result)
	}
	if o.State == "applied" {
		var result certificateResult
		if certificateDecode(o.Result, &result) != nil || result.Error != "" {
			return empty, certificates.ErrRecovery
		}
	}
	if err = s.journal.Record(ctx, recovery.Evidence{OperationID: o.ID, Kind: "certificate_" + o.Kind, Stage: "intent", Body: o.Intent}); err != nil {
		return empty, certificates.ErrRecovery
	}
	if o.State == "prepared" {
		if c.Refresh != nil {
			if err := c.Refresh(ctx); err != nil {
				return empty, err
			}
		}
		p, err = s.proof(ctx, c.ID, "intent")
		if err != nil {
			return empty, err
		}
		o, err = withCertificateTx(commitContext, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateOperation, error) {
			if err := s.lockProof(ctx, tx, p, append([]string{c.ActorID}, c.Anchors...)...); err != nil {
				return o, err
			}
			if _, err := authorize(ctx, tx); err != nil {
				return o, err
			}
			current, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", o.ID))
			if err != nil {
				return o, err
			}
			if !bytes.Equal(current.Intent, o.Intent) || current.State != "prepared" {
				return o, certificates.ErrConflict
			}
			var i certificateIntent
			if json.Unmarshal(o.Intent, &i) != nil {
				return o, certificates.ErrRecovery
			}
			result, err := apply(ctx, tx, o, i)
			if err != nil {
				return o, err
			}
			if _, err = authorize(ctx, tx); err != nil {
				return o, err
			}
			if err = s.checkProof(ctx, tx, p); err != nil {
				return o, err
			}
			o.Result = certificateJSON(result)
			if len(o.Result) > certificates.MaxSnapshotBytes || len(certificateReceipt(o)) > certificates.MaxSnapshotBytes {
				return o, certificates.ErrValidation
			}
			o.State = "applied"
			_, err = tx.Exec(ctx, "UPDATE app.certificate_operations SET state='applied',result=$2 WHERE id=$1 AND state='prepared'", o.ID, o.Result)
			if err != nil {
				return o, err
			}
			return o, certificateBump(ctx, tx)
		})
		if err != nil {
			return empty, err
		}
	}
	if err = s.journal.Record(ctx, recovery.Evidence{OperationID: o.ID, Kind: "certificate_" + o.Kind, Stage: "applied", Body: certificateReceipt(o)}); err != nil {
		return empty, certificates.ErrRecovery
	}
	if c.Refresh != nil {
		if err := c.Refresh(ctx); err != nil {
			return empty, err
		}
	}
	p, err = s.proof(ctx, c.ID, "applied")
	if err != nil {
		return empty, err
	}
	err = withCertificateTxErr(commitContext, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.lockProof(ctx, tx, p, append([]string{c.ActorID}, c.Anchors...)...); err != nil {
			return err
		}
		if _, err := authorize(ctx, tx); err != nil {
			return err
		}
		current, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", o.ID))
		if err != nil {
			return err
		}
		if !bytes.Equal(current.Intent, o.Intent) || !bytes.Equal(current.Result, o.Result) || current.State != "applied" {
			return certificates.ErrConflict
		}
		var i certificateIntent
		if json.Unmarshal(o.Intent, &i) != nil {
			return certificates.ErrRecovery
		}
		if confirm != nil {
			if _, err = confirm(ctx, tx, o, i); err != nil {
				return err
			}
		}
		if _, err = authorize(ctx, tx); err != nil {
			return err
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return err
		}
		if s.counted {
			if err = s.settleCountedConfirmationAt(ctx, tx, o, i); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, "UPDATE app.certificate_operations SET state='confirmed' WHERE id=$1 AND state='applied'", o.ID); err != nil {
			return err
		}
		return certificateBump(ctx, tx)
	})
	if err != nil {
		return empty, err
	}
	return certificateResultError(o.Result)
}
func certificateFilesOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", certificates.ErrUnavailable
	}
	return u.Scheme + "://" + u.Host, nil
}
func certificateTime(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var now time.Time
	err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now)
	return now, err
}
func certificateDecode(raw []byte, v any) error {
	if json.Unmarshal(raw, v) != nil {
		return fmt.Errorf("decode certificate record: %w", certificates.ErrRecovery)
	}
	return nil
}
