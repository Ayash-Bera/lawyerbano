package db

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"sort"

	"github.com/Ayash-Bera/lawyerbano/internal/media"
	"github.com/jackc/pgx/v5"
)

type mediaSourceAnchorPlan struct {
	caller, base, all []string
	original          []byte
}

func mediaSourceAnchorIDs(groups ...[]string) ([]string, error) {
	seen := map[string]bool{}
	for _, group := range groups {
		for _, id := range group {
			if !canonicalID(id) {
				return nil, media.ErrRecovery
			}
			seen[id] = true
			if len(seen) > 500 {
				return nil, media.ErrRecovery
			}
		}
	}
	ids := make([]string, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

func mediaSourceGrantorsAt(ctx context.Context, tx pgx.Tx, base []string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT grantor_id FROM app.instructor_assignments WHERE account_id=ANY($1::uuid[])
 UNION SELECT granted_by FROM app.permission_grants WHERE account_id=ANY($1::uuid[]) ORDER BY 1 LIMIT 501`, base)
	if err != nil {
		return nil, fmt.Errorf("read source authority grantors: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
		if len(ids) > 500 {
			return nil, media.ErrRecovery
		}
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return mediaSourceAnchorIDs(base, ids)
}

// Planning reads grant no authority. The caller holds security_guard before these reads.
func (s *MediaStore) mediaSourceAnchorPlanAt(ctx context.Context, tx pgx.Tx, ref media.SourceVerificationReference, caller []string) (mediaSourceAnchorPlan, error) {
	chain, err := mediaChainAt(ctx, tx, ref.TaskID)
	if err != nil {
		return mediaSourceAnchorPlan{}, err
	}
	r := chain[0]
	if r.Work.Verification == nil || r.Plan.ResultID != ref.ResultOperationID ||
		fmt.Sprintf("%x", hashBytes(r.ResultBody)) != ref.ResultSHA256 {
		return mediaSourceAnchorPlan{}, media.ErrRecovery
	}
	events, err := s.live.liveEventRecords(ctx, tx, "")
	if err != nil {
		return mediaSourceAnchorPlan{}, err
	}
	var event *liveAppliedEvent
	for i := range events {
		if events[i].Event.ReceiptID == r.Plan.EventReceiptID {
			if event != nil {
				return mediaSourceAnchorPlan{}, media.ErrRecovery
			}
			event = &events[i]
		}
	}
	if event == nil || event.Event.Event != "recording.completed" || event.ClassID != r.Work.ClassID || event.ClassRevision != r.Work.ClassRevision {
		return mediaSourceAnchorPlan{}, media.ErrRecovery
	}
	schedule, err := s.live.liveEventSchedule(ctx, tx, *event)
	if err != nil {
		return mediaSourceAnchorPlan{}, err
	}
	if schedule.Mutation.Work.Authority != r.Work.Authority || schedule.Mutation.BatchID != r.Work.BatchID {
		return mediaSourceAnchorPlan{}, media.ErrRecovery
	}
	anchors, keys, err := scheduleLockPlan(ctx, tx, schedule.Mutation)
	if err != nil {
		return mediaSourceAnchorPlan{}, err
	}
	// An absent substitute has no account; all present IDs still require canonical form.
	present := []string{}
	for i, id := range anchors {
		if id == "" && i == 3 {
			continue
		}
		present = append(present, id)
	}
	base, err := mediaSourceAnchorIDs(caller, present)
	if err != nil {
		return mediaSourceAnchorPlan{}, err
	}
	all, err := mediaSourceGrantorsAt(ctx, tx, base)
	if err != nil {
		return mediaSourceAnchorPlan{}, err
	}
	sort.Strings(keys)
	original := scheduleJSON(struct {
		Chain    []mediaRequest
		Event    liveAppliedEvent
		Schedule scheduleRequest
		Keys     []string
	}{chain, *event, schedule, keys})
	if err = ctx.Err(); err != nil {
		return mediaSourceAnchorPlan{}, err
	}
	return mediaSourceAnchorPlan{caller: append([]string{}, caller...), base: base, all: all, original: original}, nil
}

func mediaSourceSameAnchors(a, b mediaSourceAnchorPlan) bool {
	return reflect.DeepEqual(a.caller, b.caller) && reflect.DeepEqual(a.base, b.base) &&
		reflect.DeepEqual(a.all, b.all) && bytes.Equal(a.original, b.original)
}

func (s *MediaStore) mediaSourcePrepareAnchors(ctx context.Context, tx pgx.Tx, ref media.SourceVerificationReference) (context.Context, mediaSourceAnchorPlan, error) {
	if err := s.live.accounts.lockGuard(ctx, tx); err != nil {
		return nil, mediaSourceAnchorPlan{}, err
	}
	carrier, _ := ctx.Value(liveAuthorityAnchorKey{}).(liveAuthorityAnchorPlan)
	caller, err := mediaSourceAnchorIDs(carrier.ids)
	if err != nil {
		return nil, mediaSourceAnchorPlan{}, err
	}
	plan, err := s.mediaSourceAnchorPlanAt(ctx, tx, ref, caller)
	if err != nil {
		return nil, mediaSourceAnchorPlan{}, err
	}
	if err = lockAnchors(ctx, tx, false, append([]string{}, plan.all...)...); err != nil {
		return nil, mediaSourceAnchorPlan{}, err
	}
	// Shared readers expand direct grantors again; keep the unexpanded base to avoid recursion.
	ctx = withLiveAuthorityAnchors(ctx, plan.base...)
	if err = s.mediaSourceCheckAnchors(ctx, tx, ref, plan); err != nil {
		return nil, mediaSourceAnchorPlan{}, err
	}
	return ctx, plan, nil
}

func (s *MediaStore) mediaSourceCheckAnchors(ctx context.Context, tx pgx.Tx, ref media.SourceVerificationReference, plan mediaSourceAnchorPlan) error {
	current, err := s.mediaSourceAnchorPlanAt(ctx, tx, ref, plan.caller)
	if err != nil {
		return err
	}
	carrier, ok := ctx.Value(liveAuthorityAnchorKey{}).(liveAuthorityAnchorPlan)
	if !ok || !reflect.DeepEqual(carrier.ids, plan.base) || !mediaSourceSameAnchors(plan, current) {
		return media.ErrRecovery
	}
	return ctx.Err()
}
