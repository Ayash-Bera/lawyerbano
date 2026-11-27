package db

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/coursework"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type submissionFixtureTx struct {
	pgx.Tx
	row      pgx.Row
	queue    []pgx.Row
	queries  int
	execSQL  string
	execArgs []any
}

func (tx *submissionFixtureTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tx.execSQL, tx.execArgs = sql, args
	return pgconn.NewCommandTag("INSERT 0 1"), nil
}

func TestSubmissionUploadOperationProducerUsesOriginalScope(t *testing.T) {
	id := "10000000-0000-4000-8000-000000000001"
	assignment := "10000000-0000-4000-8000-000000000002"
	session := identity.Session{ID: id}
	session.Account.ID = id
	u := attachments.Upload{ID: id, Revision: 3, Binding: attachments.Binding{Purpose: attachments.Submission, OwnerID: id, BatchID: id, AssignmentID: assignment, AssignmentRevision: 7}}
	tx := &submissionFixtureTx{}
	if err := recordUploadOperation(context.Background(), tx, session, id, "upload_complete", []byte("original request"), u, "pending"); err != nil {
		t.Fatal(err)
	}
	if len(tx.execArgs) != 8 || tx.execArgs[2] != session.ID || tx.execArgs[4] != u.Binding.BatchID || tx.execArgs[5] != assignment {
		t.Fatal("submission operation lost original scope", tx.execSQL)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(tx.execArgs[7].(string)), &result); err != nil || result["assignment_id"] != assignment || result["upload_id"] != u.ID || result["revision"] != float64(3) || result["material_id"] != nil {
		t.Fatal("submission result changed scope", err)
	}
	u.Binding.AssignmentRevision = 0
	if err := recordSubmissionUploadOperation(context.Background(), tx, session, id, "upload_complete", nil, u, "pending"); !errors.Is(err, attachments.ErrIntegrity) {
		t.Fatal("producer accepted missing original revision", err)
	}
	t.Log("reached purpose dispatcher and submission operation producer")
}

func (tx *submissionFixtureTx) QueryRow(context.Context, string, ...any) pgx.Row {
	tx.queries++
	if len(tx.queue) > 0 {
		row := tx.queue[0]
		tx.queue = tx.queue[1:]
		return row
	}
	return tx.row
}

func (tx *submissionFixtureTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return submissionFixtureRows{}, nil
}

type submissionFixtureRows struct{ pgx.Rows }

func (submissionFixtureRows) Next() bool { return false }
func (submissionFixtureRows) Err() error { return nil }
func (submissionFixtureRows) Close()     {}

func TestSubmissionWorkLoaderRetainsOriginalReceiptBinding(t *testing.T) {
	id := "10000000-0000-4000-8000-000000000001"
	now := time.Now()
	tx := &submissionFixtureTx{queue: []pgx.Row{
		submissionFixtureRow{values: []any{id, int64(1), uint64(3), int64(1000), "scan", "complete", "etag", "v1", "", true}},
		submissionFixtureRow{values: []any{id, id, id, "", id, attachments.Submission, uint64(7), "answer.txt", int64(3), attachments.Released, uint64(3), now, ""}},
		submissionFixtureRow{values: []any{id, "frozen/" + id + "/" + id, "v1", "etag", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", int64(3), now}},
	}}
	work, err := readAttachmentWork(context.Background(), tx, attachments.Work{})
	if err != nil || tx.queries != 3 || len(tx.queue) != 0 || work.Upload.Binding.AssignmentRevision != 7 || work.Upload.Receipt == nil || work.Upload.Receipt.ValidateFor(work.Upload.Binding) != nil {
		t.Fatal("work lost original receipt binding", err)
	}
	if work.Upload.Receipt.Binding.AssignmentRevision != 7 || work.Budget != time.Second || work.Source.Bytes != 3 {
		t.Fatal("work synthesized receipt ancestry")
	}
	t.Log("reached work, upload and receipt loaders with original assignment revision")
}

func TestSubmissionLoadersRetainPinnedRevision(t *testing.T) {
	id := "10000000-0000-4000-8000-000000000001"
	now := time.Now()
	tx := &submissionFixtureTx{row: submissionFixtureRow{values: []any{id, id, id, "", id, attachments.Submission, uint64(7), "answer.txt", int64(3), attachments.Released, uint64(3), now, ""}}}
	u, err := readAttachmentUpload(context.Background(), tx, id, false)
	if err != nil || tx.queries != 1 || u.Binding.AssignmentRevision != 7 || u.Binding.Validate() != nil {
		t.Fatal("original upload binding lost", u, err)
	}
	tx.row = submissionFixtureRow{values: []any{id, "frozen/" + id + "/" + id, "v1", "etag", "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", int64(3), now}}
	r, err := readAttachmentReceipt(context.Background(), tx, u)
	if err != nil || tx.queries != 2 || r.ValidateFor(u.Binding) != nil || r.Binding.AssignmentRevision != 7 {
		t.Fatal("original receipt binding lost", r, err)
	}
	changed := u.Binding
	changed.AssignmentRevision++
	if r.ValidateFor(changed) == nil {
		t.Fatal("receipt rebound to a later assignment")
	}
	tx.row = submissionFixtureRow{values: []any{id, id, id, id, uint64(3)}}
	h, err := readSubmissionHead(context.Background(), tx, id, true)
	if err != nil || tx.queries != 3 || h.ID != id || h.OwnerID != id || h.Revision != 3 {
		t.Fatal("head loader lost ancestry", h, err)
	}
	for _, tc := range []struct {
		original string
		err      error
	}{{id, nil}, {"other", coursework.ErrConflict}} {
		tx.row = submissionFixtureRow{values: []any{tc.original}}
		if err = submissionOriginalOperationAt(context.Background(), tx, id, 3, id); !errors.Is(err, tc.err) {
			t.Fatal("operation ancestry mismatch", err)
		}
	}
	t.Log("reached upload, receipt, head and original operation loaders")
}

type submissionFixtureRow struct {
	values []any
	err    error
}

func (r submissionFixtureRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return errors.New("fixture column count mismatch")
	}
	for i, v := range r.values {
		d := reflect.ValueOf(dest[i]).Elem()
		if v == nil {
			d.SetZero()
		} else {
			d.Set(reflect.ValueOf(v))
		}
	}
	return nil
}

func TestSubmissionGrantLoaderAndClosedPurpose(t *testing.T) {
	for _, tc := range []struct {
		name, purpose string
		want          bool
		err           error
	}{
		{"material", "material", false, nil}, {"submission", "submission", true, nil}, {"incomplete", "", false, attachments.ErrIntegrity}, {"mixed", "mixed", false, attachments.ErrIntegrity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := submissionDownloadPurpose(submissionFixtureRow{values: []any{tc.purpose}})
			if got != tc.want || !errors.Is(err, tc.err) {
				t.Fatal(got, err)
			}
		})
	}
	if _, err := submissionDownloadPurpose(submissionFixtureRow{err: pgx.ErrNoRows}); !errors.Is(err, attachments.ErrNotFound) {
		t.Fatal(err)
	}
	id := "10000000-0000-4000-8000-000000000001"
	now := time.Now()
	row := submissionFixtureRow{values: []any{id, id, id, id, id, uint64(3), now, now.Add(time.Minute), (*time.Time)(nil), id, id, uint64(7), id, uint64(2), make([]byte, 32), "reset", make([]byte, 32)}}
	g, err := scanSubmissionGrant(row)
	if err != nil || g.outcome.SubmissionRevision != 3 || g.assignmentRevision != 7 || g.generation != 2 || g.consumed != nil || g.outcomeAt(now).State != "issued" {
		t.Fatal("original loader mapping changed", g, err)
	}
	row.values[8] = &now
	g, err = scanSubmissionGrant(row)
	if err != nil || g.outcomeAt(now).State != "consumed" {
		t.Fatal("consumed loader mapping changed", err)
	}
	// Material identity is coalesced only for the account-operation collision lookup.
	row.values[4] = ""
	row.values[5] = uint64(0)
	row.values[10] = ""
	row.values[11] = uint64(0)
	row.values[12] = ""
	row.values[13] = uint64(0)
	row.values[14] = []byte(nil)
	row.values[15] = ""
	g, err = scanSubmissionGrant(row)
	if err != nil || g.outcome.SubmissionRevision != 0 || g.matchesSession(identity.Session{ID: id, Generation: 2}) {
		t.Fatal("cross-purpose loader accepted submission identity", err)
	}
}
