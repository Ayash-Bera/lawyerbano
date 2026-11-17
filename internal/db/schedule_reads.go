package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func scheduleError(err error) error {
	if err == nil {
		return nil
	}
	for _, e := range []error{context.Canceled, context.DeadlineExceeded, checkout.ErrPending, live.ErrRecovery, identity.ErrRecoveryUnavailable, ErrStaleAttempt} {
		if errors.Is(err, e) {
			return e
		}
	}
	for _, item := range liveBusinessErrors {
		if errors.Is(err, item.err) {
			return item.err
		}
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return live.ErrConflict
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return live.ErrNotFound
	}
	return live.ErrUnavailable
}
func scheduleText(s string, min, max int) bool {
	return len(s) <= max*4 && utf8.ValidString(s) && !strings.ContainsRune(s, 0) && strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) >= min && utf8.RuneCountInString(s) <= max
}
func scheduleJSON(v any) []byte { b, _ := json.Marshal(v); return b }
func scheduleKey(kind, id string, body any) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, append([]byte("scheduling:"+kind+":v1|"+id+"|"), hashBytes(scheduleJSON(body))...)).String()
}
func scheduleLocks(ctx context.Context, tx pgx.Tx, keys ...string) error {
	sort.Strings(keys)
	for i, key := range keys {
		if i > 0 && key == keys[i-1] {
			continue
		}
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,724021))", key); err != nil {
			return err
		}
	}
	return nil
}
func scheduleClock(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	var now time.Time
	err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now)
	return now.UTC(), err
}
func scheduleFresh(at, now time.Time) bool {
	return !at.IsZero() && !at.After(now) && at.After(now.Add(-scheduling.HostEvidenceLifetime))
}

func scheduleReadAnchors(ctx context.Context, tx pgx.Tx, actor string) error {
	rows, err := tx.Query(ctx, "SELECT account_id FROM app.host_accounts ORDER BY account_id LIMIT 501")
	if err != nil {
		return err
	}
	ids := []string{actor}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if len(ids) > 501 {
		return live.ErrRecovery
	}
	return lockAnchors(ctx, tx, false, ids...)
}

func scheduleOperation(ctx context.Context, tx pgx.Tx, id, kind, resourceKind, resourceID string, body any) (liveOperation, live.Authority, error) {
	o, err := scanLive(tx.QueryRow(ctx, "SELECT "+liveColumns+" FROM app.live_operations WHERE id=$1", id))
	if err != nil {
		return o, live.Authority{}, err
	}
	a, err := operationAuthority(o)
	var in liveIntent
	if err != nil || json.Unmarshal(o.Intent, &in) != nil || o.Kind != kind || o.ResourceKind != resourceKind || o.ResourceID != resourceID || body != nil && !bytes.Equal(in.Request, scheduleJSON(body)) {
		return o, a, live.ErrRecovery
	}
	return o, a, nil
}
func scheduleApplied(o liveOperation, body any) error {
	if o.State != "applied" && o.State != "confirmed" {
		return live.ErrRecovery
	}
	data, err := decodeLive(o)
	if err != nil || !bytes.Equal(data, scheduleJSON(body)) {
		return live.ErrRecovery
	}
	return nil
}
func scheduleRejected(o liveOperation) bool {
	if o.State != "confirmed" {
		return false
	}
	var result liveResult
	return json.Unmarshal(o.Result, &result) == nil && result.Error != "" && liveCodeError(result.Error) != live.ErrRecovery
}
func scheduleDone(id, kind, resourceKind, resourceID string, err error) (live.Operation, error) {
	if err != nil {
		return live.Operation{}, scheduleError(err)
	}
	return live.Operation{OperationID: id, Kind: kind, Status: "confirmed", ResourceKind: &resourceKind, ResourceID: &resourceID}, nil
}

// Recovery closes actions, but does not erase metadata from currently authorized staff.
func (s *LiveStore) scheduleRead(ctx context.Context, session identity.Session, read func(context.Context, pgx.Tx, bool) error) error {
	p, proofErr := s.proof(ctx, "", "")
	security := p.Security
	if proofErr != nil {
		var err error
		security, err = s.securityProof(ctx)
		if err != nil {
			return err
		}
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		verified := proofErr == nil
		if verified {
			if err := s.checkProof(ctx, tx, p); err != nil {
				return err
			}
		} else {
			if err := s.accounts.lockGuard(ctx, tx); err != nil {
				return err
			}
			var epoch, revision int64
			if err := tx.QueryRow(ctx, "SELECT app.lock_recovery_epoch()").Scan(&epoch); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, "SELECT app.lock_live_guard()").Scan(&revision); err != nil {
				return err
			}
			if err := exportSecurityCurrent(ctx, tx, security); err != nil {
				return err
			}
		}
		if err := scheduleReadAnchors(ctx, tx, session.Account.ID); err != nil {
			return err
		}
		if _, _, err := s.browserActor(ctx, tx, session, "super_admin", "admin"); err != nil {
			return err
		}
		if err := read(ctx, tx, verified); err != nil {
			return err
		}
		_, _, err := s.browserActor(ctx, tx, session, "super_admin", "admin")
		return err
	})
}
