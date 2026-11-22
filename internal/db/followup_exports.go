package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/followup"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func followupHash(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256(raw)
	return h[:], nil
}
func (s *FollowupStore) CreateExport(ctx context.Context, session identity.Session, key string, in followup.ExportRequest) (followup.Export, error) {
	if !followup.ID(key) || in.ExpectedRevision != 0 || in.Query.After != "" || followupListQuery(in.Query) != nil {
		return followup.Export{}, followup.ErrValidation
	}
	hash, err := followupHash(in)
	if err != nil {
		return followup.Export{}, err
	}
	return followupTx(ctx, s, session, "export", in.Query.Scope, func(ctx context.Context, tx pgx.Tx, p followupProof, a models.Account) (followup.Export, error) {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "followup-export:"+key); err != nil {
			return followup.Export{}, err
		}
		old, _, oldHash, err := loadFollowupExport(ctx, tx, key)
		if err == nil {
			if !bytes.Equal(oldHash, hash) {
				return followup.Export{}, followup.ErrConflict
			}
			return old, nil
		}
		if !errors.Is(err, followup.ErrNotFound) {
			return followup.Export{}, err
		}
		page, err := s.leadsAt(ctx, tx, p, in.Query, followup.ExportMaxRows)
		if err != nil {
			return followup.Export{}, err
		}
		if page.NextCursor != "" {
			return followup.Export{}, followup.ErrLimit
		}
		contacts := make([]followup.Contact, 0, len(page.Leads))
		ids := make([]string, 0, len(page.Leads))
		for _, v := range page.Leads {
			if v.State == "unknown" {
				return followup.Export{}, followup.ErrUnavailable
			}
			contacts = append(contacts, v.Contact)
			ids = append(ids, v.SourceID)
		}
		data, err := followup.ContactCSV(ctx, contacts)
		if err != nil {
			return followup.Export{}, err
		}
		digest := sha256.Sum256(data)
		resource, err := followupResource(ctx, tx, in.Query.Scope)
		if err != nil {
			return followup.Export{}, err
		}
		query, err := json.Marshal(in.Query)
		if err != nil {
			return followup.Export{}, err
		}
		securityHash, err := followupHash(p.security.Records)
		if err != nil {
			return followup.Export{}, err
		}
		financeHash, err := followupHash(p.finance.Records)
		if err != nil {
			return followup.Export{}, err
		}
		proof, err := json.Marshal(map[string]any{"security_epoch": p.security.Epoch, "security_sha256": hex.EncodeToString(securityHash), "finance_epoch": p.finance.Epoch, "finance_revision": p.finance.Revision, "finance_sha256": hex.EncodeToString(financeHash), "actor_revision": a.Revision, "actor_role": a.Role})
		if err != nil {
			return followup.Export{}, err
		}
		out := followup.Export{ID: key, Query: in.Query, AsOf: page.AsOf, RowCount: len(contacts), SourceIDs: ids, SHA256: hex.EncodeToString(digest[:]), Revision: 1, ExpiresAt: page.AsOf.Add(24 * time.Hour)}
		_, err = tx.Exec(ctx, `INSERT INTO app.followup_exports(id,actor_id,request_hash,scope_kind,course_id,batch_id,query,proof,as_of,expires_at,row_count,csv,csv_hash) VALUES($1,$2,$3,$4,nullif($5,'')::uuid,nullif($6,'')::uuid,$7,$8,$9,$10,$11,$12,$13)`, key, a.ID, hash, in.Query.Scope.Kind, resource.CourseID, resource.BatchID, query, proof, out.AsOf, out.ExpiresAt, out.RowCount, data, digest[:])
		var pgerr *pgconn.PgError
		if errors.As(err, &pgerr) && pgerr.Code == "23505" {
			return followup.Export{}, followup.ErrConflict
		}
		if err != nil {
			return followup.Export{}, err
		}
		for i, source := range ids {
			kind, id, _ := strings.Cut(source, ":")
			callback, account := "", ""
			if kind == "callback" {
				callback = id
			} else {
				account = id
			}
			if _, err = tx.Exec(ctx, `INSERT INTO app.followup_export_rows(export_id,actor_id,ordinal,source_kind,source_id,callback_id,account_id) VALUES($1,$2,$3,$4,$5,nullif($6,'')::uuid,nullif($7,'')::uuid)`, key, a.ID, i, kind, id, callback, account); err != nil {
				return followup.Export{}, err
			}
		}
		return out, nil
	})
}
func loadFollowupExport(ctx context.Context, tx pgx.Tx, id string) (followup.Export, []byte, []byte, error) {
	out := followup.Export{Revision: 1, SourceIDs: []string{}}
	var query, data, digest, hash []byte
	var kind, course, batch string
	err := tx.QueryRow(ctx, `SELECT id,query,scope_kind,coalesce(course_id::text,''),coalesce(batch_id::text,''),as_of,expires_at,row_count,csv,csv_hash,request_hash FROM app.followup_exports WHERE id=$1`, id).Scan(&out.ID, &query, &kind, &course, &batch, &out.AsOf, &out.ExpiresAt, &out.RowCount, &data, &digest, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil, nil, followup.ErrNotFound
	}
	if err != nil {
		return out, nil, nil, err
	}
	computed := sha256.Sum256(data)
	if json.Unmarshal(query, &out.Query) != nil || followupListQuery(out.Query) != nil || !bytes.Equal(computed[:], digest) {
		return out, nil, nil, followup.ErrUnavailable
	}
	scopeID := ""
	if kind == "course" {
		scopeID = course
	}
	if kind == "batch" {
		scopeID = batch
	}
	if out.Query.Scope != (followup.Scope{Kind: kind, ID: scopeID}) {
		return out, nil, nil, followup.ErrUnavailable
	}
	out.SHA256 = hex.EncodeToString(digest)
	rows, err := tx.Query(ctx, "SELECT source_kind||':'||source_id::text FROM app.followup_export_rows WHERE export_id=$1 ORDER BY ordinal LIMIT 501", id)
	if err != nil {
		return out, nil, nil, err
	}
	out.SourceIDs, err = pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return out, nil, nil, err
	}
	csvRows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil || len(csvRows) != out.RowCount+1 || len(out.SourceIDs) != out.RowCount {
		return out, nil, nil, followup.ErrUnavailable
	}
	for i, source := range out.SourceIDs {
		if len(csvRows[i+1]) != 5 || csvRows[i+1][0] != source {
			return out, nil, nil, followup.ErrUnavailable
		}
	}
	return out, data, hash, nil
}
func (s *FollowupStore) exportRead(ctx context.Context, session identity.Session, id string) (followup.Export, []byte, error) {
	type result struct {
		view followup.Export
		data []byte
	}
	if !followup.ID(id) {
		return followup.Export{}, nil, followup.ErrValidation
	}
	v, err := followupTx(ctx, s, session, "scopes", followup.Scope{Kind: "platform"}, func(ctx context.Context, tx pgx.Tx, p followupProof, _ models.Account) (result, error) {
		e, data, _, err := loadFollowupExport(ctx, tx, id)
		if err != nil {
			return result{}, err
		}
		if _, err = s.authority(ctx, tx, session, "export", e.Query.Scope); err != nil {
			return result{}, err
		}
		if !p.verified {
			return result{}, followup.ErrUnavailable
		}
		now, err := scheduleClock(ctx, tx)
		if err != nil {
			return result{}, err
		}
		if !now.Before(e.ExpiresAt) {
			return result{}, followup.ErrNotFound
		}
		if _, err = s.authority(ctx, tx, session, "export", e.Query.Scope); err != nil {
			return result{}, err
		}
		return result{e, data}, nil
	})
	return v.view, v.data, err
}
func (s *FollowupStore) Export(ctx context.Context, session identity.Session, id string) (followup.Export, error) {
	e, _, err := s.exportRead(ctx, session, id)
	return e, err
}
func (s *FollowupStore) Download(ctx context.Context, session identity.Session, id string) (followup.Download, error) {
	e, data, err := s.exportRead(ctx, session, id)
	if err != nil {
		return followup.Download{}, err
	}
	return followup.Download{Filename: "contacts-" + e.ID + ".csv", ContentType: "text/csv;charset=utf-8", Content: string(data)}, nil
}
