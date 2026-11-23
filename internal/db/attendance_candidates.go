package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/jackc/pgx/v5"
)

func attendanceCandidateAt(ctx context.Context, tx pgx.Tx, id, kind, requestSHA string, target any) (bool, error) {
	var raw []byte
	var storedKind, storedRequest, digest string
	err := tx.QueryRow(ctx, "SELECT kind,request_sha256,body,body_sha256 FROM app.attendance_command_candidates WHERE id=$1", id).Scan(&storedKind, &storedRequest, &raw, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if storedKind != kind || storedRequest != requestSHA {
		return false, live.ErrConflict
	}
	if live.AttendanceDigest(raw) != digest || json.Unmarshal(raw, target) != nil || !bytes.Equal(raw, scheduleJSON(target)) {
		return false, live.ErrRecovery
	}
	return true, nil
}

func freezeAttendanceCandidateAt(ctx context.Context, tx pgx.Tx, id, kind, requestSHA string, candidate any) error {
	raw := scheduleJSON(candidate)
	if len(raw) == 0 || len(raw) > 16<<20 {
		return live.ErrUnavailable
	}
	_, err := tx.Exec(ctx, "INSERT INTO app.attendance_command_candidates(id,kind,request_sha256,body,body_sha256) VALUES($1,$2,$3,$4,$5)", id, kind, requestSHA, raw, live.AttendanceDigest(raw))
	return err
}
