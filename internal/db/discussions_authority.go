package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/jackc/pgx/v5"
)

// All authority anchors precede resource locks. The existing guards also fence
// security and purchase history changes while their verified bytes are used.
func (s *DiscussionStore) lockAuthority(ctx context.Context, tx pgx.Tx, p learningProof, ids ...string) error {
	epoch, revision, err := s.access.payments.lock(ctx, tx)
	if err != nil {
		return err
	}
	if epoch != p.Security.Epoch || epoch != p.Finance.Epoch || revision != p.Finance.Revision {
		return identity.ErrRecoveryUnavailable
	}
	if err = exportSecurityCurrent(ctx, tx, p.Security); err != nil {
		return err
	}
	if err = learningFinanceCurrent(ctx, tx, p.Finance); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT granted_by FROM app.permission_grants WHERE account_id=ANY($1::uuid[])
 UNION SELECT grantor_id FROM app.instructor_assignments WHERE account_id=ANY($1::uuid[])`, ids)
	if err != nil {
		return err
	}
	anchors := append([]string{}, ids...)
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		anchors = append(anchors, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	return lockAnchors(ctx, tx, false, anchors...)
}

func (s *DiscussionStore) actor(ctx context.Context, tx pgx.Tx, session identity.Session) (models.Account, error) {
	a, _, err := s.access.browserActor(ctx, tx, session)
	return a, err
}

func discussionAssignment(ctx context.Context, tx pgx.Tx, account, course, batch string) error {
	rows, err := tx.Query(ctx, `SELECT i.id,i.grantor_id,i.starts_at,i.expires_at,o.actor_id,o.intent_body,o.result_body
 FROM app.instructor_assignments i JOIN app.security_operations o ON o.id=i.operation_id AND o.state='confirmed' AND o.kind='catalogue_assignment_create'
 JOIN app.accounts g ON g.id=i.grantor_id AND g.role='super_admin' AND NOT g.blocked AND g.security_pending IS NULL
 WHERE i.account_id=$1 AND i.course_id=$2 AND i.batch_id=$3 AND i.revoked_at IS NULL
 AND i.starts_at<=clock_timestamp() AND (i.expires_at IS NULL OR i.expires_at>clock_timestamp()) ORDER BY i.id`, account, course, batch)
	if err != nil {
		return err
	}
	defer rows.Close()
	allowed := false
	for rows.Next() {
		var id, grantor, actor string
		var start time.Time
		var end *time.Time
		var intent, result []byte
		if err = rows.Scan(&id, &grantor, &start, &end, &actor, &intent, &result); err != nil {
			return err
		}
		var in struct {
			Request catalog.Change `json:"request"`
		}
		var out operationResult
		if json.Unmarshal(intent, &in) != nil || json.Unmarshal(result, &out) != nil {
			return identity.ErrRecoveryUnavailable
		}
		c := in.Request
		if c.OperationID != id || c.Kind != "assignment_create" || c.CourseID != course || c.Assignment.AccountID != account || c.Assignment.Scope.Kind != "batch" || c.Assignment.Scope.ID != batch || !c.Assignment.StartsAt.Equal(start) || !sameExportTime(c.Assignment.ExpiresAt, end) || grantor != actor || out.Error != "" || out.ResourceID != id || out.ResourceType != "assignment" {
			return identity.ErrRecoveryUnavailable
		}
		allowed = true
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if !allowed {
		return identity.ErrForbidden
	}
	return nil
}

func (s *DiscussionStore) batch(ctx context.Context, tx pgx.Tx, session identity.Session, batch string, p learningProof) (models.Account, error) {
	a, err := s.actor(ctx, tx, session)
	if err != nil {
		return a, err
	}
	var course string
	if err = tx.QueryRow(ctx, "SELECT course_id FROM app.batches WHERE id=$1 FOR SHARE", batch).Scan(&course); errors.Is(err, pgx.ErrNoRows) {
		return a, discussions.ErrNotFound
	}
	if err != nil {
		return a, err
	}
	switch a.Role {
	case "student":
		_, err = s.access.learningAt(ctx, tx, session, batch, true, p)
	case "instructor":
		err = discussionAssignment(ctx, tx, a.ID, course, batch)
	case "super_admin":
	default:
		err = identity.ErrForbidden
	}
	return a, err
}

func discussionActions(a models.Account, q discussions.Question) discussions.Actions {
	return discussions.Actions{Edit: a.Role == "student" && a.ID == q.OwnerID && !q.Hidden, Reply: (a.Role == "instructor" || a.Role == "super_admin") && !q.Hidden, Moderate: a.Role == "super_admin"}
}
