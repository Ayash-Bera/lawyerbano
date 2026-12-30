package db

import (
	"context"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Insert a legitimately expired test receipt without changing a stored deadline or trigger.
func SeedExpiredQuizForTest(ctx context.Context, s *AssessmentStore, session identity.Session, offer string) (string, error) {
	key := uuid.NewString()
	in := assessments.Start{OfferID: offer, Name: "Expired fixture learner"}
	_, err := s.change(ctx, session, key, "assessment_start", "", in, false, func(ctx context.Context, tx pgx.Tx) (any, error) {
		o, order, err := s.paidOfferAt(ctx, tx, session.Account.ID, offer)
		if err != nil {
			return nil, err
		}
		b, err := s.bankAt(ctx, tx, o)
		if err != nil {
			return nil, err
		}
		selection, err := assessments.NewSelection(b, o)
		if err != nil {
			return nil, err
		}
		selected, err := assessments.SelectedBank(b, o, selection)
		if err != nil {
			return nil, err
		}
		var now time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return nil, err
		}
		deadline := now.Add(-time.Second)
		a := assessmentStarted{ID: key, AccountID: session.Account.ID, OrderID: order, OfferID: offer, Name: in.Name, Request: hashBytes(assessmentJSON(in)), StartedAt: deadline.Add(-time.Duration(o.DurationSeconds) * time.Second), DeadlineAt: deadline, Selection: selection}
		answers := []assessments.Answer{}
		for _, q := range selected.Questions[:8] {
			answers = append(answers, assessments.Answer{QuestionID: q.ID, OptionID: q.CorrectOptionID})
		}
		_, err = tx.Exec(ctx, `INSERT INTO app.assessment_attempts(id,offer_id,request_hash,name,profile,started_at,deadline_at,account_id,access_order_id,access_operation_id,selection,answers,revision) VALUES($1,$2,$3,$4,'',$5,$6,$7,$8,$1,$9,$10,2)`, key, offer, a.Request, a.Name, a.StartedAt, a.DeadlineAt, session.Account.ID, order, assessmentText(selection), assessmentText(answers))
		return a, err
	})
	return key, err
}
