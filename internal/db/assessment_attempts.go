package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type assessmentAttempt struct {
	View                                               assessments.Attempt
	Owner, BindOperation, AccessOrder, AccessOperation string
	Browser, Request                                   []byte
}

var errAssessmentDeadline = errors.New("assessment deadline reached")

type assessmentStarted struct {
	ID, AccountID, OrderID, OfferID, Name, Profile string
	Request                                        []byte
	StartedAt, DeadlineAt                          time.Time
}

func (a assessmentAttempt) started() assessmentStarted {
	return assessmentStarted{a.View.ID, a.Owner, a.AccessOrder, a.View.OfferID, a.View.Name, a.View.Profile, a.Request, a.View.StartedAt, a.View.DeadlineAt}
}

type assessmentBinding struct {
	AttemptID, AccountID, OfferID, Name string
	Result                              assessments.Result
	Answers                             []assessments.Answer
	StartedAt, DeadlineAt               time.Time
}

func (a assessmentAttempt) binding() assessmentBinding {
	return assessmentBinding{a.View.ID, a.Owner, a.View.OfferID, a.View.Name, *a.View.Result, a.View.Answers, a.View.StartedAt, a.View.DeadlineAt}
}
func (s *AssessmentStore) attemptAt(ctx context.Context, tx pgx.Tx, id string) (assessmentAttempt, error) {
	var a assessmentAttempt
	var answers, result []byte
	err := tx.QueryRow(ctx, `SELECT id,offer_id,name,profile,status,revision,started_at,deadline_at,answers,result,coalesce(account_id::text,''),coalesce(bind_operation_id::text,''),browser_hash,request_hash,coalesce(access_order_id::text,''),coalesce(access_operation_id::text,'') FROM app.assessment_attempts WHERE id=$1 FOR UPDATE`, id).Scan(&a.View.ID, &a.View.OfferID, &a.View.Name, &a.View.Profile, &a.View.Status, &a.View.Revision, &a.View.StartedAt, &a.View.DeadlineAt, &answers, &result, &a.Owner, &a.BindOperation, &a.Browser, &a.Request, &a.AccessOrder, &a.AccessOperation)
	if err != nil {
		return a, assessmentMissing(err)
	}
	if json.Unmarshal(answers, &a.View.Answers) != nil {
		return a, checkout.ErrRecovery
	}
	o, err := s.offerAt(ctx, tx, a.View.OfferID, false)
	if err != nil {
		return a, err
	}
	b, err := s.bankAt(ctx, tx, o)
	if err != nil {
		return a, err
	}
	a.View.Questions = []assessments.Question{}
	for _, q := range b.Questions {
		a.View.Questions = append(a.View.Questions, q.Question)
	}
	if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&a.View.ServerNow); err != nil {
		return a, err
	}
	if a.View.DeadlineAt.Sub(a.View.StartedAt) != time.Duration(o.DurationSeconds)*time.Second {
		return a, checkout.ErrRecovery
	}
	if len(result) > 0 {
		a.View.Result = &assessments.Result{}
		if json.Unmarshal(result, a.View.Result) != nil {
			return a, checkout.ErrRecovery
		}
		expected, e := assessments.Score(b, a.View.Answers, o.PassPercent)
		if e != nil || expected != *a.View.Result {
			return a, checkout.ErrRecovery
		}
	}
	a.View.Bound = a.Owner != ""
	if a.AccessOrder != "" {
		if a.Owner == "" || a.AccessOperation != a.View.ID {
			return a, checkout.ErrRecovery
		}
		if err = assessmentReceipt(ctx, tx, a.AccessOperation, "assessment_start", a.started()); err != nil {
			return a, err
		}
	}
	if a.View.Bound && (a.AccessOrder == "" || a.View.Result != nil) {
		if a.View.Result == nil || a.BindOperation == "" {
			return a, checkout.ErrRecovery
		}
		own, _ := ctx.Value(assessmentOperationContext{}).(string)
		if own != a.BindOperation {
			if err = assessmentReceipt(ctx, tx, a.BindOperation, "assessment_bind", a.binding()); err != nil {
				return a, err
			}
		}
	}
	return a, nil
}
func (s *AssessmentStore) paidAttemptAt(ctx context.Context, tx pgx.Tx, session identity.Session, id string) (assessmentAttempt, error) {
	var a assessmentAttempt
	if err := s.actor(ctx, tx, session, false); err != nil {
		return a, err
	}
	a, err := s.attemptAt(ctx, tx, id)
	if err != nil {
		return a, err
	}
	if a.Owner != "" && a.Owner != session.Account.ID {
		return a, assessments.ErrNotFound
	}
	if a.AccessOrder == "" {
		return a, assessments.ErrLegacy
	}
	o, err := s.orderAt(ctx, tx, a.AccessOrder)
	if err != nil {
		return a, err
	}
	if o.Created.AccountID != a.Owner {
		return a, checkout.ErrRecovery
	}
	found := false
	for _, item := range o.Created.Choice.Items {
		if item.OfferID == a.View.OfferID {
			found = true
		}
	}
	if !found {
		return a, checkout.ErrRecovery
	}
	if o.View.Status != "paid" {
		return a, assessments.ErrAccess
	}
	return a, nil
}
func (s *AssessmentStore) Start(ctx context.Context, session identity.Session, key string, in assessments.Start) (out assessments.Attempt, err error) {
	if !canonicalID(key) || in.Validate() != nil {
		return out, assessments.ErrValidation
	}
	_, err = s.change(ctx, session, key, "assessment_start", "", in, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		o, e := s.offerAt(ctx, tx, in.OfferID, false)
		if e != nil {
			return nil, e
		}
		if o.Nonproduction && s.production {
			return nil, assessments.ErrNotFound
		}
		rows, e := tx.Query(ctx, `SELECT o.id::text FROM app.assessment_orders o JOIN app.assessment_order_items i ON i.order_id=o.id WHERE o.account_id=$1 AND i.offer_id=$2 ORDER BY o.created_at,o.id`, session.Account.ID, in.OfferID)
		if e != nil {
			return nil, e
		}
		ids, e := pgx.CollectRows(rows, pgx.RowTo[string])
		if e != nil {
			return nil, e
		}
		order := ""
		for _, id := range ids {
			v, e := s.orderAt(ctx, tx, id)
			if e != nil {
				return nil, e
			}
			if v.View.Status == "paid" {
				order = id
				break
			}
		}
		if order == "" {
			return nil, assessments.ErrAccess
		}
		var count int
		var latest *time.Time
		var active bool
		e = tx.QueryRow(ctx, `SELECT count(*),max(started_at),coalesce(bool_or(status='in_progress' AND deadline_at>clock_timestamp()),false) FROM app.assessment_attempts a JOIN app.assessment_offers o ON o.id=a.offer_id WHERE a.account_id=$1 AND a.access_order_id IS NOT NULL AND o.subject_id=$2`, session.Account.ID, o.SubjectID).Scan(&count, &latest, &active)
		if e != nil {
			return nil, e
		}
		var now time.Time
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); e != nil {
			return nil, e
		}
		if count >= o.MaxAttempts || active || (latest != nil && now.Before(latest.Add(time.Duration(o.RetakeDelaySeconds)*time.Second))) {
			return nil, assessments.ErrLimit
		}
		a := assessmentStarted{ID: key, AccountID: session.Account.ID, OrderID: order, OfferID: in.OfferID, Name: in.Name, Profile: in.Profile, Request: hashBytes(assessmentJSON(in)), StartedAt: now, DeadlineAt: now.Add(time.Duration(o.DurationSeconds) * time.Second)}
		_, e = tx.Exec(ctx, `INSERT INTO app.assessment_attempts(id,offer_id,request_hash,name,profile,started_at,deadline_at,account_id,access_order_id,access_operation_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$1)`, key, in.OfferID, a.Request, in.Name, in.Profile, a.StartedAt, a.DeadlineAt, a.AccountID, order)
		return a, e
	})
	if err != nil {
		return out, err
	}
	return s.Attempt(ctx, session, key)
}
func assessmentCompletionKey(id string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("lawyerbano/assessment/complete/"+id)).String()
}
func (s *AssessmentStore) complete(ctx context.Context, session identity.Session, id string, revision int64, expiredOnly bool) error {
	for n := 0; ; n++ {
		err := s.completeOnce(ctx, session, id, revision, expiredOnly)
		if !errors.Is(err, checkout.ErrRecovery) || n == 4 {
			return err
		}
		// Concurrent submissions share one receipt. Retry its full proof, never bypass it.
		var own bool
		if e := s.payments.pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.financial_operations WHERE id=$1 AND actor_id=$2 AND kind='assessment_bind')", assessmentCompletionKey(id), session.Account.ID).Scan(&own); e != nil || !own {
			return err
		}
		timer := time.NewTimer(time.Duration(n+1) * 10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
func (s *AssessmentStore) completeOnce(ctx context.Context, session identity.Session, id string, revision int64, expiredOnly bool) error {
	key := assessmentCompletionKey(id)
	ctx = context.WithValue(ctx, assessmentOperationContext{}, key)
	_, err := s.payments.criticalReview(ctx, key, "assessment_bind", session, "", nil, struct{ ID string }{id}, func(ctx context.Context, tx pgx.Tx) error {
		a, e := s.paidAttemptAt(ctx, tx, session, id)
		if e != nil {
			return e
		}
		expired := !a.View.ServerNow.Before(a.View.DeadlineAt)
		if a.View.Status != "in_progress" || (expiredOnly && !expired) || (!expired && revision != a.View.Revision) {
			return assessments.ErrConflict
		}
		return nil
	}, func(ctx context.Context, tx pgx.Tx) (any, error) {
		a, e := s.paidAttemptAt(ctx, tx, session, id)
		if e != nil {
			return nil, e
		}
		o, e := s.offerAt(ctx, tx, a.View.OfferID, false)
		if e != nil {
			return nil, e
		}
		b, e := s.bankAt(ctx, tx, o)
		if e != nil {
			return nil, e
		}
		result, e := assessments.Score(b, a.View.Answers, o.PassPercent)
		if e != nil {
			return nil, e
		}
		a.View.Result = &result
		a.View.Revision++
		e = tx.QueryRow(ctx, `UPDATE app.assessment_attempts SET status=CASE WHEN deadline_at<=clock_timestamp() THEN 'timed_out' ELSE 'submitted' END,result=$2,revision=$3,bind_operation_id=$4 WHERE id=$1 RETURNING status,clock_timestamp()`, id, assessmentText(result), a.View.Revision, key).Scan(&a.View.Status, &a.View.ServerNow)
		return a.binding(), e
	}, func(ctx context.Context, tx pgx.Tx, _ financialAuthorityPhase) error {
		_, e := s.paidAttemptAt(ctx, tx, session, id)
		return e
	})
	return err
}
func (s *AssessmentStore) attemptChange(ctx context.Context, session identity.Session, id string, fn func(context.Context, pgx.Tx, *assessmentAttempt) error) (out assessments.Attempt, err error) {
	if !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	if s == nil || s.payments == nil {
		return out, assessments.ErrUnavailable
	}
	// This probe routes a retry only. All content and authority are checked below.
	var pending bool
	if err = s.payments.pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.financial_operations WHERE id=$1 AND state<>'confirmed')", assessmentCompletionKey(id)).Scan(&pending); err != nil {
		return out, err
	}
	if pending {
		if err = s.complete(ctx, session, id, 0, false); err != nil {
			return out, err
		}
	}
	expired := false
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		a, e := s.paidAttemptAt(ctx, tx, session, id)
		if e != nil {
			return e
		}
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&a.View.ServerNow); e != nil {
			return e
		}
		if a.View.Status == "in_progress" && !a.View.ServerNow.Before(a.View.DeadlineAt) {
			expired = true
			return nil
		}
		if fn != nil {
			if e = fn(ctx, tx, &a); e != nil {
				if errors.Is(e, errAssessmentDeadline) {
					expired = true
					return nil
				}
				return e
			}
		}
		out = a.View
		return nil
	})
	if err == nil && expired {
		if err = s.complete(ctx, session, id, 0, true); err != nil {
			return out, err
		}
		return s.Attempt(ctx, session, id)
	}
	return
}
func (s *AssessmentStore) Attempt(ctx context.Context, session identity.Session, id string) (assessments.Attempt, error) {
	return s.attemptChange(ctx, session, id, nil)
}
func (s *AssessmentStore) Save(ctx context.Context, session identity.Session, id string, in assessments.Save) (assessments.Attempt, error) {
	return s.attemptChange(ctx, session, id, func(ctx context.Context, tx pgx.Tx, a *assessmentAttempt) error {
		if in.Revision < 1 || a.View.Status != "in_progress" {
			return assessments.ErrConflict
		}
		o, e := s.offerAt(ctx, tx, a.View.OfferID, false)
		if e != nil {
			return e
		}
		b, e := s.bankAt(ctx, tx, o)
		if e != nil {
			return e
		}
		if _, e = assessments.Score(b, in.Answers, o.PassPercent); e != nil {
			return e
		}
		if in.Answers == nil {
			in.Answers = []assessments.Answer{}
		}
		if in.Revision != a.View.Revision {
			if in.Revision+1 == a.View.Revision && sameAssessmentJSON(assessmentJSON(in.Answers), assessmentJSON(a.View.Answers)) {
				return nil
			}
			return assessments.ErrConflict
		}
		a.View.Answers = in.Answers
		a.View.Revision++
		e = tx.QueryRow(ctx, "UPDATE app.assessment_attempts SET answers=$2,revision=$3 WHERE id=$1 AND deadline_at>clock_timestamp() RETURNING clock_timestamp()", id, assessmentText(in.Answers), a.View.Revision).Scan(&a.View.ServerNow)
		if errors.Is(e, pgx.ErrNoRows) {
			return errAssessmentDeadline
		}
		return e
	})
}
func (s *AssessmentStore) Submit(ctx context.Context, session identity.Session, id string, in assessments.Submit) (out assessments.Attempt, err error) {
	if !canonicalID(id) || in.Revision < 1 {
		return out, assessments.ErrValidation
	}
	if s == nil || s.payments == nil {
		return out, assessments.ErrUnavailable
	}
	if err = s.complete(ctx, session, id, in.Revision, false); err != nil {
		return out, err
	}
	return s.Attempt(ctx, session, id)
}
func (s *AssessmentStore) Bind(ctx context.Context, session identity.Session, id, key string) (assessments.Attempt, error) {
	if !canonicalID(key) {
		return assessments.Attempt{}, assessments.ErrValidation
	}
	return s.Attempt(ctx, session, id)
}
