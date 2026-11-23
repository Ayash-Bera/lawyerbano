package db

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type certificateDeliveryKey struct{}
type certificateFenceKey struct{}
type certificateFinalCheckKey struct{}

func certificateFinalContext(ctx context.Context, check func(context.Context, pgx.Tx) error) context.Context {
	return context.WithValue(ctx, certificateFinalCheckKey{}, check)
}

func certificateFenceContext(ctx context.Context, check func(context.Context, pgx.Tx) error) context.Context {
	return context.WithValue(ctx, certificateFenceKey{}, check)
}

func certificateWorkContext(ctx context.Context, m jobs.Message) context.Context {
	return context.WithValue(ctx, certificateDeliveryKey{}, m)
}
func checkCertificateDelivery(ctx context.Context, tx pgx.Tx) error {
	m, ok := ctx.Value(certificateDeliveryKey{}).(jobs.Message)
	if !ok {
		return ctx.Err()
	}
	var valid bool
	if err := tx.QueryRow(ctx, "SELECT app.check_certificate_delivery($1,$2,$3,$4)", m.ID, m.ReadCount, m.Kind, m.OperationKey).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return certificates.ErrStale
	}
	return ctx.Err()
}
func withCertificateTx[T any](ctx context.Context, pool *pgxpool.Pool, fn func(context.Context, pgx.Tx) (T, error)) (T, error) {
	return withTx(ctx, pool, func(ctx context.Context, tx pgx.Tx) (T, error) {
		var zero T
		v, err := fn(ctx, tx)
		if err != nil {
			return zero, err
		}
		if err = checkCertificateDelivery(ctx, tx); err != nil {
			return zero, err
		}
		if check, ok := ctx.Value(certificateFinalCheckKey{}).(func(context.Context, pgx.Tx) error); ok {
			if err = check(ctx, tx); err != nil {
				return zero, err
			}
		}
		return v, nil
	})
}
func withCertificateTxErr(ctx context.Context, pool *pgxpool.Pool, fn func(context.Context, pgx.Tx) error) error {
	_, err := withCertificateTx(ctx, pool, func(ctx context.Context, tx pgx.Tx) (struct{}, error) { return struct{}{}, fn(ctx, tx) })
	return err
}

type certificateTaskRecord struct {
	ID, Source, ActorID, BatchID, Kind, State string
	Body                                      certificateTask
	Raw                                       []byte
	Deadline                                  time.Time
	AdmissionUntil                            time.Time
	AdmittedAt                                time.Time
}

func loadCertificateTask(ctx context.Context, tx pgx.Tx, id string) (certificateTaskRecord, error) {
	var t certificateTaskRecord
	var hash []byte
	var deadline *time.Time
	err := tx.QueryRow(ctx, "SELECT id,source_operation,actor_id,batch_id,kind,state,body,body_hash,attempt_deadline,admission_until,admitted_at FROM app.certificate_tasks WHERE id=$1", id).Scan(&t.ID, &t.Source, &t.ActorID, &t.BatchID, &t.Kind, &t.State, &t.Raw, &hash, &deadline, &t.AdmissionUntil, &t.AdmittedAt)
	if err != nil {
		return t, err
	}
	if !bytes.Equal(hashBytes(t.Raw), hash) || certificateDecode(t.Raw, &t.Body) != nil {
		return t, certificates.ErrRecovery
	}
	if deadline != nil {
		t.Deadline = *deadline
	}
	source, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", t.Source))
	if err != nil {
		return t, err
	}
	if source.State != "confirmed" || source.ActorID != t.ActorID || source.BatchID != t.BatchID {
		return t, certificates.ErrRecovery
	}
	if !t.AdmittedAt.Equal(source.AdmittedAt) || !t.AdmissionUntil.Equal(source.AdmissionUntil) {
		return t, certificates.ErrRecovery
	}
	in, err := certificateConfirmedCandidate(source)
	if err != nil {
		return t, certificates.ErrRecovery
	}
	valid := false
	switch source.Kind {
	case "finalize":
		valid = t.Kind == "certificate_evaluate" && t.ID == source.ID && bytes.Equal(t.Raw, certificateJSON(certificateTask{FinalizationID: source.ID}))
	case "reissue", "correct_name":
		var c certificates.Change
		var v certificateCorrection
		if certificateDecode(in.Request, &c) == nil && certificateDecode(in.Candidate, &v) == nil {
			var order string
			if err = tx.QueryRow(ctx, "SELECT order_id FROM app.certificate_families WHERE id=$1", v.FamilyID).Scan(&order); err != nil {
				return t, err
			}
			valid = t.ID == certificateTaskID(source.ID, "replacement", v.FamilyID) && t.Kind == "certificate_evaluate" && bytes.Equal(t.Raw, certificateJSON(certificateTask{FinalizationID: v.FinalizationID, EnrollmentID: order, FamilyID: v.FamilyID, Name: c.Name, ExpectedRevision: v.Revision + 1}))
		}
	case "evaluate":
		var v certificateEvaluation
		if certificateDecode(in.Candidate, &v) == nil {
			for _, child := range v.Tasks {
				if child.ID == t.ID && child.Kind == t.Kind && bytes.Equal(certificateJSON(child.Body), t.Raw) {
					valid = true
				}
			}
		}
	}
	if !valid {
		return t, certificates.ErrRecovery
	}
	return t, nil
}
func (s *CertificateStore) pendingTaskOperation(ctx context.Context, task string) (string, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (string, error) {
		var op string
		err := tx.QueryRow(ctx, "SELECT id FROM app.certificate_operations WHERE task_id=$1 AND state<>'confirmed' ORDER BY id LIMIT 1", task).Scan(&op)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return op, err
	})
}
func (s *CertificateStore) ClaimWork(ctx context.Context, m jobs.Message) (time.Time, error) {
	if s.ready() != nil || m.ID < 1 || m.ReadCount < 1 || m.ReadCount > jobs.MaxDeliveries || !canonicalID(m.OperationKey) || (m.Kind != "certificate_evaluate" && m.Kind != "certificate_render") {
		return time.Time{}, certificates.ErrUnavailable
	}
	task, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateTaskRecord, error) {
		return loadCertificateTask(ctx, tx, m.OperationKey)
	})
	if err != nil {
		return time.Time{}, err
	}
	ctx, f, student, err := s.prepareTaskFence(ctx, task)
	if err != nil {
		return time.Time{}, err
	}
	own, err := s.pendingTaskOperation(ctx, m.OperationKey)
	if err != nil {
		return time.Time{}, err
	}
	p, err := s.proof(ctx, own, "")
	if err != nil {
		return time.Time{}, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (time.Time, error) {
		t, err := loadCertificateTask(ctx, tx, m.OperationKey)
		if err != nil {
			return time.Time{}, err
		}
		if err = s.lockProof(ctx, tx, p, append([]string{t.ActorID}, certificateOptionalAnchor(student)...)...); err != nil {
			return time.Time{}, err
		}
		if err = s.taskAuthority(ctx, tx, t); err != nil {
			return time.Time{}, err
		}
		if err = checkCertificateCurriculum(ctx, tx, f); err != nil {
			return time.Time{}, err
		}
		var valid bool
		if err = tx.QueryRow(ctx, "SELECT app.claim_certificate_delivery($1,$2,$3,$4)", m.ID, m.ReadCount, m.Kind, m.OperationKey).Scan(&valid); err != nil {
			return time.Time{}, err
		}
		if !valid {
			return time.Time{}, certificates.ErrStale
		}
		var deadline time.Time
		if err = tx.QueryRow(ctx, "SELECT attempt_deadline FROM app.certificate_tasks WHERE id=$1", m.OperationKey).Scan(&deadline); err != nil {
			return time.Time{}, err
		}
		if err = s.taskAuthority(ctx, tx, t); err != nil {
			return time.Time{}, err
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return time.Time{}, err
		}
		return deadline, checkCertificateDelivery(certificateWorkContext(ctx, m), tx)
	})
}
func (s *CertificateStore) taskAuthority(ctx context.Context, tx pgx.Tx, t certificateTaskRecord) error {
	source, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", t.Source))
	if err != nil {
		return err
	}
	in, err := certificateConfirmedCandidate(source)
	if err != nil {
		return certificates.ErrRecovery
	}
	return s.background(ctx, tx, in.Authority)
}
func (s *CertificateStore) Next(ctx context.Context) (*jobs.Message, error) {
	if s.ready() != nil {
		return nil, certificates.ErrUnavailable
	}
	var selected, own string
	var selectedMessage int64
	err := withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT t.id,q.msg_id,coalesce((SELECT o.id::text FROM app.certificate_operations o WHERE o.task_id=t.id AND o.state<>'confirmed' LIMIT 1),'') FROM app.certificate_tasks t JOIN pgmq.q_lawyerbano_jobs q ON q.msg_id=t.msg_id WHERE q.vt<=clock_timestamp() AND t.state IN('pending','running','complete') ORDER BY (q.msg_id<=$1),q.msg_id LIMIT 1`, s.queueCursor.Load()).Scan(&selected, &selectedMessage, &own)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil || selected == "" {
		return nil, err
	}
	s.queueCursor.Store(selectedMessage)
	task, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (certificateTaskRecord, error) {
		return loadCertificateTask(ctx, tx, selected)
	})
	if err != nil {
		return nil, err
	}
	ctx, f, student, err := s.prepareTaskFence(ctx, task)
	if err != nil {
		return nil, err
	}
	p, err := s.proof(ctx, own, "")
	if err != nil {
		return nil, err
	}
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (*jobs.Message, error) {
		t, err := loadCertificateTask(ctx, tx, selected)
		if err != nil {
			return nil, err
		}
		if err = s.lockProof(ctx, tx, p, append([]string{t.ActorID}, certificateOptionalAnchor(student)...)...); err != nil {
			return nil, err
		}
		if err = s.taskAuthority(ctx, tx, t); err != nil {
			return nil, err
		}
		if err = checkCertificateCurriculum(ctx, tx, f); err != nil {
			return nil, err
		}
		var id int64
		var count int
		var raw []byte
		err = tx.QueryRow(ctx, "SELECT msg_id,read_count,message FROM app.read_certificate_job($1)", selected).Scan(&id, &count, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		m, err := jobs.Decode(id, raw)
		m.ReadCount = count
		if err != nil {
			return nil, err
		}
		if err = s.taskAuthority(ctx, tx, t); err != nil {
			return nil, err
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return nil, err
		}
		return &m, nil
	})
}
func (s *CertificateStore) Archive(ctx context.Context, m jobs.Message) error {
	ctx = certificateWorkContext(ctx, m)
	task, err := s.taskRecord(ctx, m)
	if err != nil {
		return err
	}
	ctx, f, student, err := s.prepareTaskFence(ctx, task)
	if err != nil {
		return err
	}
	p, err := s.proof(ctx, "", "")
	if err != nil {
		return err
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		t, err := loadCertificateTask(ctx, tx, m.OperationKey)
		if err != nil {
			return err
		}
		if err = s.lockProof(ctx, tx, p, append([]string{t.ActorID}, certificateOptionalAnchor(student)...)...); err != nil {
			return err
		}
		if err = s.taskAuthority(ctx, tx, t); err != nil {
			return err
		}
		if err = checkCertificateCurriculum(ctx, tx, f); err != nil {
			return err
		}
		if t.State != "complete" {
			return certificates.ErrStale
		}
		if err = s.checkProof(ctx, tx, p); err != nil {
			return err
		}
		if err = checkCertificateDelivery(ctx, tx); err != nil {
			return err
		}
		var ok bool
		if err = tx.QueryRow(ctx, "SELECT app.archive_certificate_delivery($1,$2,$3,$4)", m.ID, m.ReadCount, m.Kind, m.OperationKey).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return certificates.ErrStale
		}
		return nil
	})
}
func (s *CertificateStore) Fail(ctx context.Context, m jobs.Message, _ string, terminal bool) error {
	if s.ready() != nil {
		return certificates.ErrUnavailable
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var ok bool
		err := tx.QueryRow(ctx, "SELECT app.fail_certificate_delivery($1,$2,$3,$4,$5)", m.ID, m.ReadCount, m.Kind, m.OperationKey, terminal).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return certificates.ErrStale
		}
		return nil
	})
}

var _ jobs.Queue = (*CertificateStore)(nil)
