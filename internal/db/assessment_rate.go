package db

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"github.com/Ayash-Bera/lawyerbano/internal/assessments"
	"github.com/jackc/pgx/v5"
	"net"
)

func (s *Store) AllowAssessmentRequest(ctx context.Context, purpose, address string) error {
	ip := net.ParseIP(address)
	if ip == nil {
		return assessments.ErrValidation
	}
	if s == nil || s.pool == nil || len(s.key) < 32 {
		return assessments.ErrUnavailable
	}
	limit := 120
	if purpose == "start" {
		limit = 6
	} else if purpose != "read" && purpose != "write" {
		return assessments.ErrValidation
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, scope := range []struct {
			value string
			limit int
		}{{"global", 1200}, {ip.String(), limit}} {
			mac := hmac.New(sha256.New, s.key)
			_, _ = mac.Write([]byte("assessment:" + purpose + ":" + scope.value))
			var hits int
			if e := tx.QueryRow(ctx, `INSERT INTO app.rate_windows(key_hash,window_start,hits) VALUES($1,date_trunc('minute',clock_timestamp()),1) ON CONFLICT(key_hash,window_start) DO UPDATE SET hits=app.rate_windows.hits+1 RETURNING hits`, mac.Sum(nil)).Scan(&hits); e != nil {
				return e
			}
			if hits > scope.limit {
				return assessments.ErrRateLimited
			}
		}
		return nil
	})
}
