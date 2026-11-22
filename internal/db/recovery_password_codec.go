package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/passwordchange"
	"github.com/jackc/pgx/v5"
)

func passwordResult(o operation) (passwordFloorEvidence, error) {
	if o.Kind != passwordchange.Kind || o.Epoch < 1 || len(o.Intent) > 128<<10 || (o.State != "prepared" && o.State != "applied" && o.State != "confirmed") {
		return passwordFloorEvidence{}, identity.ErrRecoveryUnavailable
	}
	var header struct {
		OperationID   string                 `json:"operation_id"`
		Kind          string                 `json:"kind"`
		Actor         string                 `json:"actor_id"`
		Target        string                 `json:"target_id"`
		Epoch         int64                  `json:"epoch"`
		RequestSHA256 string                 `json:"request_sha256"`
		Request       passwordchange.Command `json:"request"`
	}
	decoder := json.NewDecoder(bytes.NewReader(o.Intent))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&header) != nil || header.OperationID != o.ID || header.Kind != passwordchange.Kind || header.Actor != "" || header.Target != "" || header.Epoch != o.Epoch || o.ActorID != "" || o.TargetID != "" || !validPasswordCommand(header.Request) || header.Request.OperationID != o.ID {
		return passwordFloorEvidence{}, identity.ErrRecoveryUnavailable
	}
	request, _ := json.Marshal(header.Request)
	hash := sha256.Sum256(append([]byte(passwordchange.Kind+"|||"), request...))
	if header.RequestSHA256 != hex.EncodeToString(hash[:]) || !bytes.Equal(o.Hash, hash[:]) {
		return passwordFloorEvidence{}, identity.ErrRecoveryUnavailable
	}
	canonical, err := encodeSecurityIntent(o.ID, o.Kind, "", "", o.Epoch, hash, request)
	if err != nil || !bytes.Equal(canonical, o.Intent) {
		return passwordFloorEvidence{}, identity.ErrRecoveryUnavailable
	}
	if o.State == "prepared" {
		if len(o.Result) != 0 {
			return passwordFloorEvidence{}, identity.ErrRecoveryUnavailable
		}
		return passwordFloorEvidence{}, nil
	}
	var r operationResult
	decoder = json.NewDecoder(bytes.NewReader(o.Result))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&r) != nil || r.PasswordFloor == nil || !boundedSecurityResult(o) {
		return passwordFloorEvidence{}, identity.ErrRecoveryUnavailable
	}
	canonical, err = json.Marshal(r)
	if err != nil || !bytes.Equal(canonical, o.Result) {
		return passwordFloorEvidence{}, identity.ErrRecoveryUnavailable
	}
	e := *r.PasswordFloor
	if e.Version != 1 || e.Issuer != header.Request.Issuer || e.Subject != header.Request.Subject || e.SemanticSHA256 != header.Request.SemanticSHA256 || e.ResetAt != header.Request.ResetAt || r.Error != "" || r.SessionID != "" || r.Generation != 0 || r.Grant != nil || r.ResourceType != "" || r.ResourceID != "" || len(r.Catalogue) != 0 {
		return e, identity.ErrRecoveryUnavailable
	}
	if !e.Known {
		if e.Advanced || e.FloorAt != "" || e.FloorOperationID != "" || e.FloorSemanticSHA256 != "" || e.FloorRevision != 0 || r.AccountID != "" || r.Revision != 0 {
			return e, identity.ErrRecoveryUnavailable
		}
		return e, nil
	}
	floor, err := passwordchange.ParseReset(e.FloorAt)
	requested, requestErr := passwordchange.ParseReset(e.ResetAt)
	digest, hashErr := hex.DecodeString(e.FloorSemanticSHA256)
	if err != nil || requestErr != nil || floor.Before(requested) || !canonicalID(e.FloorOperationID) || hashErr != nil || len(digest) != 32 || e.FloorSemanticSHA256 != hex.EncodeToString(digest) || e.FloorRevision < 1 || !canonicalID(r.AccountID) || r.Revision < 1 {
		return e, identity.ErrRecoveryUnavailable
	}
	if e.Advanced && (e.FloorAt != e.ResetAt || e.FloorOperationID != o.ID || e.FloorSemanticSHA256 != e.SemanticSHA256) {
		return e, identity.ErrRecoveryUnavailable
	}
	return e, nil
}

func passwordFloorProjectionAt(ctx context.Context, tx pgx.Tx, key identity.Key) (*time.Time, error) {
	var floor *time.Time
	var operationID *string
	var digest []byte
	var revision int64
	if err := tx.QueryRow(ctx, `SELECT password_reset_floor_at,password_reset_floor_operation_id,password_reset_floor_semantic_hash,password_reset_floor_revision FROM app.identity_security WHERE issuer=$1 AND subject=$2`, key.Issuer, key.Subject).Scan(&floor, &operationID, &digest, &revision); err != nil {
		return nil, err
	}
	if floor == nil {
		if operationID != nil || len(digest) != 0 || revision != 0 {
			return nil, identity.ErrRecoveryUnavailable
		}
		return nil, nil
	}
	if operationID == nil || len(digest) != 32 || revision < 1 {
		return nil, identity.ErrRecoveryUnavailable
	}
	var o operation
	if err := tx.QueryRow(ctx, `SELECT id,kind,coalesce(actor_id::text,''),coalesce(target_id::text,''),request_hash,CASE WHEN octet_length(intent_body)<=131072 THEN intent_body END,CASE WHEN octet_length(result_body)<=131072 THEN result_body END,state FROM app.security_operations WHERE id=$1`, *operationID).Scan(&o.ID, &o.Kind, &o.ActorID, &o.TargetID, &o.Hash, &o.Intent, &o.Result, &o.State); err != nil {
		return nil, identity.ErrRecoveryUnavailable
	}
	var header struct {
		Epoch int64 `json:"epoch"`
	}
	if o.Kind != passwordchange.Kind || o.State != "confirmed" || json.Unmarshal(o.Intent, &header) != nil || header.Epoch < 1 {
		return nil, identity.ErrRecoveryUnavailable
	}
	o.Epoch = header.Epoch
	e, err := passwordResult(o)
	if err != nil || !e.Advanced || e.Issuer != key.Issuer || e.Subject != key.Subject || e.FloorAt != floor.UTC().Format("2006-01-02T15:04:05.000Z") || e.FloorOperationID != *operationID || e.FloorRevision != revision || e.FloorSemanticSHA256 != hex.EncodeToString(digest) {
		return nil, identity.ErrRecoveryUnavailable
	}
	return floor, nil
}
