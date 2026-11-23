package db

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"net"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/jackc/pgx/v5"
)

func (s *CertificateStore) AllowCertificateRequest(ctx context.Context, purpose, address string) error {
	if s == nil || s.pool == nil || len(s.options.RateKey) < 32 {
		return certificates.ErrUnavailable
	}
	limit := 60
	if purpose == "file" {
		limit = 20
	} else if purpose != "public" {
		return certificates.ErrValidation
	}
	ip := net.ParseIP(address)
	if ip == nil {
		return certificates.ErrValidation
	}
	return withTxErr(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, scope := range []struct {
			key   string
			limit int
		}{{"global", 600}, {ip.String(), limit}} {
			mac := hmac.New(sha256.New, s.options.RateKey)
			mac.Write([]byte("certificate:" + purpose + ":" + scope.key))
			var hits int
			if err := tx.QueryRow(ctx, `INSERT INTO app.rate_windows(key_hash,window_start,hits) VALUES($1,date_trunc('minute',clock_timestamp()),1) ON CONFLICT(key_hash,window_start) DO UPDATE SET hits=app.rate_windows.hits+1 RETURNING hits`, mac.Sum(nil)).Scan(&hits); err != nil {
				return err
			}
			if hits > scope.limit {
				return certificates.ErrRateLimited
			}
		}
		return nil
	})
}
