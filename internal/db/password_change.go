package db

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/passwordchange"
	"github.com/jackc/pgx/v5"
)

type passwordFloorEvidence struct {
	Version             int    `json:"version"`
	Issuer              string `json:"issuer"`
	Subject             string `json:"subject"`
	SemanticSHA256      string `json:"semantic_sha256"`
	ResetAt             string `json:"reset_at"`
	Known               bool   `json:"known"`
	Advanced            bool   `json:"advanced"`
	FloorAt             string `json:"floor_at,omitempty"`
	FloorOperationID    string `json:"floor_operation_id,omitempty"`
	FloorSemanticSHA256 string `json:"floor_semantic_sha256,omitempty"`
	FloorRevision       int64  `json:"floor_revision"`
}

func validPasswordCommand(c passwordchange.Command) bool {
	return passwordchange.ValidateCommand(c) == nil
}

func passwordFloorAllows(reset string, floor *time.Time) bool {
	if floor == nil {
		return true
	}
	t, err := time.Parse(time.RFC3339Nano, reset)
	return err == nil && !t.Before(*floor)
}

func passwordIssuedAfterFloor(issued time.Time, floor *time.Time) bool {
	if issued.IsZero() || issued.After(time.Now()) {
		return false
	}
	if floor == nil {
		return true
	}
	return issued.Unix() > floor.Unix()
}

func (s *IdentityStore) ApplyPasswordChanged(ctx context.Context, accepted passwordchange.Accepted) (passwordchange.Outcome, error) {
	command := accepted.Command()
	reset, err := passwordchange.ParseReset(command.ResetAt)
	if err != nil || !accepted.Current(time.Now()) || !validPasswordCommand(command) || reset.After(time.Now()) {
		return 0, identity.ErrUnauthenticated
	}
	digest, _ := hex.DecodeString(command.SemanticSHA256)
	authorize := func(ctx context.Context, tx pgx.Tx) error {
		if !accepted.Current(time.Now()) {
			return identity.ErrUnauthenticated
		}
		var account string
		err := tx.QueryRow(ctx, "SELECT id FROM app.accounts WHERE provider_issuer=$1 AND provider_subject=$2", command.Issuer, command.Subject).Scan(&account)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if account != "" {
			if err := lockAnchors(ctx, tx, true, account); err != nil {
				return err
			}
		}
		if !accepted.Current(time.Now()) {
			return identity.ErrUnauthenticated
		}
		return nil
	}
	_, err = s.criticalWithAuthority(ctx, command.OperationID, passwordchange.Kind, "", "", command, func(ctx context.Context, tx pgx.Tx) (operationResult, error) {
		e := passwordFloorEvidence{Version: 1, Issuer: command.Issuer, Subject: command.Subject, SemanticSHA256: command.SemanticSHA256, ResetAt: command.ResetAt}
		var account string
		err := tx.QueryRow(ctx, "SELECT id FROM app.accounts WHERE provider_issuer=$1 AND provider_subject=$2", command.Issuer, command.Subject).Scan(&account)
		if errors.Is(err, pgx.ErrNoRows) {
			return operationResult{PasswordFloor: &e}, nil
		}
		if err != nil {
			return operationResult{}, err
		}
		var floor *time.Time
		var original *string
		var hash []byte
		var revision int64
		err = tx.QueryRow(ctx, `SELECT password_reset_floor_at,password_reset_floor_operation_id,password_reset_floor_semantic_hash,password_reset_floor_revision,revision FROM app.identity_security WHERE issuer=$1 AND subject=$2 FOR UPDATE`, command.Issuer, command.Subject).Scan(&floor, &original, &hash, &e.FloorRevision, &revision)
		if err != nil {
			return operationResult{}, err
		}
		e.Known = true
		if _, err := passwordFloorProjectionAt(ctx, tx, identity.Key{Issuer: command.Issuer, Subject: command.Subject}); err != nil {
			return operationResult{}, err
		}
		if floor == nil || reset.After(*floor) {
			_, err = tx.Exec(ctx, `UPDATE app.identity_security SET password_reset_floor_at=$3,password_reset_floor_operation_id=$4,password_reset_floor_semantic_hash=$5,password_reset_floor_revision=password_reset_floor_revision+1,revision=revision+1,checked_at=NULL,lease_id=NULL,lease_until=NULL WHERE issuer=$1 AND subject=$2`, command.Issuer, command.Subject, reset, command.OperationID, digest)
			if err != nil {
				return operationResult{}, err
			}
			if _, err = tx.Exec(ctx, "UPDATE app.identity_sessions SET revoked=true,rotation_id=NULL WHERE account_id=$1", account); err != nil {
				return operationResult{}, err
			}
			if _, err = tx.Exec(ctx, "UPDATE app.accounts SET security_pending=$2 WHERE id=$1", account, command.OperationID); err != nil {
				return operationResult{}, err
			}
			e.Advanced = true
			e.FloorRevision++
			floor = &reset
			original = &command.OperationID
			hash = digest
			revision++
		}
		e.FloorAt = floor.UTC().Format("2006-01-02T15:04:05.000Z")
		e.FloorOperationID = *original
		e.FloorSemanticSHA256 = hex.EncodeToString(hash)
		return operationResult{AccountID: account, Revision: uint64(revision), PasswordFloor: &e}, nil
	}, authorize)
	if err != nil {
		return 0, err
	}
	return passwordchange.Confirmed, nil
}
