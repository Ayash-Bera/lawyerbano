package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
)

type assessmentAttempt struct {
	View                 assessments.Attempt
	Owner, BindOperation string
	Browser, Request     []byte
}

func (s *AssessmentStore) attemptAt(ctx context.Context, tx pgx.Tx, id string) (assessmentAttempt, error) {
	var a assessmentAttempt
	var answers, result []byte
	err := tx.QueryRow(ctx, `SELECT id,offer_id,name,profile,status,revision,started_at,deadline_at,answers,result,coalesce(account_id::text,''),coalesce(bind_operation_id::text,''),browser_hash,request_hash FROM app.assessment_attempts WHERE id=$1 FOR UPDATE`, id).Scan(&a.View.ID, &a.View.OfferID, &a.View.Name, &a.View.Profile, &a.View.Status, &a.View.Revision, &a.View.StartedAt, &a.View.DeadlineAt, &answers, &result, &a.Owner, &a.BindOperation, &a.Browser, &a.Request)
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
	if a.View.Bound {
		if a.View.Result == nil {
			return a, checkout.ErrRecovery
		}
		if err = assessmentReceipt(ctx, tx, a.BindOperation, "assessment_bind", assessmentBinding{AttemptID: a.View.ID, AccountID: a.Owner, OfferID: a.View.OfferID, Name: a.View.Name, Result: *a.View.Result, Answers: a.View.Answers, StartedAt: a.View.StartedAt, DeadlineAt: a.View.DeadlineAt}); err != nil {
			return a, err
		}
	}
	return a, nil
}
func (s *AssessmentStore) finalize(ctx context.Context, tx pgx.Tx, a *assessmentAttempt, status string) error {
	o, e := s.offerAt(ctx, tx, a.View.OfferID, false)
	if e != nil {
		return e
	}
	b, e := s.bankAt(ctx, tx, o)
	if e != nil {
		return e
	}
	result, e := assessments.Score(b, a.View.Answers, o.PassPercent)
	if e != nil {
		return e
	}
	a.View.Result = &result
	a.View.Status = status
	a.View.Revision++
	_, e = tx.Exec(ctx, "UPDATE app.assessment_attempts SET status=$2,result=$3,revision=$4 WHERE id=$1", a.View.ID, status, assessmentText(result), a.View.Revision)
	return e
}
func (s *AssessmentStore) Start(ctx context.Context, browser []byte, key string, in assessments.Start) (out assessments.Attempt, err error) {
	if len(browser) != 32 || !canonicalID(key) || in.Validate() != nil {
		return out, assessments.ErrValidation
	}
	request := hashBytes(assessmentJSON(in))
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		a, e := s.attemptAt(ctx, tx, key)
		if e == nil {
			if !assessmentHashEqual(a.Browser, browser) || !assessmentHashEqual(a.Request, request) {
				return assessments.ErrConflict
			}
			out = a.View
			return nil
		}
		if !errors.Is(e, assessments.ErrNotFound) {
			return e
		}
		o, e := s.offerAt(ctx, tx, in.OfferID, true)
		if e != nil {
			return e
		}
		var count int
		var latest *time.Time
		var active bool
		e = tx.QueryRow(ctx, `SELECT count(*),max(started_at),coalesce(bool_or(status='in_progress' AND deadline_at>clock_timestamp()),false) FROM app.assessment_attempts a JOIN app.assessment_offers o ON o.id=a.offer_id WHERE browser_hash=$1 AND o.subject_id=$2`, browser, o.SubjectID).Scan(&count, &latest, &active)
		if e != nil {
			return e
		}
		var now time.Time
		if e = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); e != nil {
			return e
		}
		if count >= o.MaxAttempts || active || (latest != nil && now.Before(latest.Add(time.Duration(o.RetakeDelaySeconds)*time.Second))) {
			return assessments.ErrLimit
		}
		_, e = tx.Exec(ctx, `INSERT INTO app.assessment_attempts(id,browser_hash,offer_id,request_hash,name,profile,started_at,deadline_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, key, browser, in.OfferID, request, in.Name, in.Profile, now, now.Add(time.Duration(o.DurationSeconds)*time.Second))
		if e != nil {
			return e
		}
		a, e = s.attemptAt(ctx, tx, key)
		out = a.View
		return e
	})
	return
}
func (s *AssessmentStore) attemptChange(ctx context.Context, browser []byte, id string, fn func(context.Context, pgx.Tx, *assessmentAttempt) error) (out assessments.Attempt, err error) {
	if len(browser) != 32 || !canonicalID(id) {
		return out, assessments.ErrValidation
	}
	err = s.read(ctx, func(ctx context.Context, tx pgx.Tx) error {
		a, e := s.attemptAt(ctx, tx, id)
		if e != nil {
			return e
		}
		if !assessmentHashEqual(a.Browser, browser) {
			return assessments.ErrNotFound
		}
		if a.View.Status == "in_progress" && !a.View.ServerNow.Before(a.View.DeadlineAt) {
			if e = s.finalize(ctx, tx, &a, "timed_out"); e != nil {
				return e
			}
			out = a.View
			return nil
		}
		if fn != nil {
			if e = fn(ctx, tx, &a); e != nil {
				return e
			}
		}
		out = a.View
		return nil
	})
	return
}
func (s *AssessmentStore) Attempt(ctx context.Context, browser []byte, id string) (assessments.Attempt, error) {
	return s.attemptChange(ctx, browser, id, nil)
}
func (s *AssessmentStore) Save(ctx context.Context, browser []byte, id string, in assessments.Save) (assessments.Attempt, error) {
	return s.attemptChange(ctx, browser, id, func(ctx context.Context, tx pgx.Tx, a *assessmentAttempt) error {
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
		if in.Revision != a.View.Revision {
			if in.Revision+1 == a.View.Revision && sameAssessmentJSON(assessmentJSON(in.Answers), assessmentJSON(a.View.Answers)) {
				return nil
			}
			return assessments.ErrConflict
		}
		if in.Answers == nil {
			in.Answers = []assessments.Answer{}
		}
		a.View.Answers = in.Answers
		a.View.Revision++
		_, e = tx.Exec(ctx, "UPDATE app.assessment_attempts SET answers=$2,revision=$3 WHERE id=$1", id, assessmentText(in.Answers), a.View.Revision)
		return e
	})
}
func (s *AssessmentStore) Submit(ctx context.Context, browser []byte, id string, in assessments.Submit) (assessments.Attempt, error) {
	return s.attemptChange(ctx, browser, id, func(ctx context.Context, tx pgx.Tx, a *assessmentAttempt) error {
		if a.View.Status != "in_progress" {
			return nil
		}
		if in.Revision != a.View.Revision {
			return assessments.ErrConflict
		}
		return s.finalize(ctx, tx, a, "submitted")
	})
}

type assessmentBinding struct {
	AttemptID, AccountID, OfferID, Name string
	Result                              assessments.Result
	Answers                             []assessments.Answer
	StartedAt, DeadlineAt               time.Time
}

func (s *AssessmentStore) Bind(ctx context.Context, session identity.Session, browser []byte, id, key string) (out assessments.Attempt, err error) {
	if !canonicalID(id) || len(browser) != 32 {
		return out, assessments.ErrValidation
	}
	_, err = s.change(ctx, session, key, "assessment_bind", "", struct {
		ID      string
		Browser []byte
	}{id, browser}, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		a, e := s.attemptAt(ctx, tx, id)
		if e != nil {
			return nil, e
		}
		if !assessmentHashEqual(a.Browser, browser) {
			return nil, assessments.ErrNotFound
		}
		if a.View.Status == "in_progress" && !a.View.ServerNow.Before(a.View.DeadlineAt) {
			if e = s.finalize(ctx, tx, &a, "timed_out"); e != nil {
				return nil, e
			}
		}
		if a.Owner != "" || a.View.Result == nil {
			return nil, assessments.ErrConflict
		}
		o, e := s.offerAt(ctx, tx, a.View.OfferID, false)
		if e != nil {
			return nil, e
		}
		var count int
		var last *time.Time
		e = tx.QueryRow(ctx, `SELECT count(*),max(started_at) FROM app.assessment_attempts a JOIN app.assessment_offers o ON o.id=a.offer_id WHERE a.account_id=$1 AND o.subject_id=$2`, session.Account.ID, o.SubjectID).Scan(&count, &last)
		if e != nil {
			return nil, e
		}
		if count >= o.MaxAttempts || (last != nil && a.View.StartedAt.Before(last.Add(time.Duration(o.RetakeDelaySeconds)*time.Second))) {
			return nil, assessments.ErrConflict
		}
		_, e = tx.Exec(ctx, "UPDATE app.assessment_attempts SET account_id=$2,bind_operation_id=$3 WHERE id=$1", id, session.Account.ID, key)
		return assessmentBinding{AttemptID: id, AccountID: session.Account.ID, OfferID: a.View.OfferID, Name: a.View.Name, Result: *a.View.Result, Answers: a.View.Answers, StartedAt: a.View.StartedAt, DeadlineAt: a.View.DeadlineAt}, e
	})
	if err != nil {
		return out, err
	}
	return s.Attempt(ctx, browser, id)
}
