package db

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func certificateQueueExclusionFixture(t *testing.T) (liveTestFixture, *CertificateStore, *certificateAttendanceDouble, string, int64) {
	t.Helper()
	f, store, change, attendance := newCertificateFinalizationFixture(t)
	if _, err := f.owner.Exec(f.ctx, "DELETE FROM pgmq.q_lawyerbano_jobs"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Change(f.ctx, f.session, change); err != nil {
		t.Fatal("fixture finalization", err)
	}
	var message int64
	if err := f.owner.QueryRow(f.ctx, "SELECT msg_id FROM app.certificate_tasks WHERE id=$1", change.Key).Scan(&message); err != nil {
		t.Fatal(err)
	}
	t.Log("TEST ONLY relational queue fixture; attendance and journal are isolated doubles")
	return f, store, attendance, change.Key, message
}

func certificateQueueRows(t *testing.T, f liveTestFixture, ids []int64) []byte {
	t.Helper()
	return certificateQueueSnapshot(t, f.ctx, f.owner, ids)
}

func certificateQueueSnapshot(t *testing.T, ctx context.Context, reader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, ids []int64) []byte {
	t.Helper()
	var raw []byte
	if err := reader.QueryRow(ctx, `SELECT jsonb_build_object(
 'queue',(SELECT jsonb_agg(to_jsonb(q) ORDER BY msg_id) FROM pgmq.q_lawyerbano_jobs q WHERE msg_id=ANY($1)),
 'archive',(SELECT jsonb_agg(to_jsonb(a) ORDER BY msg_id) FROM pgmq.a_lawyerbano_jobs a WHERE msg_id=ANY($1)),
 'failures',(SELECT jsonb_agg(to_jsonb(f) ORDER BY msg_id,read_count) FROM app.job_failures f WHERE msg_id=ANY($1)),
 'tasks',(SELECT jsonb_agg(to_jsonb(t) ORDER BY id) FROM app.certificate_tasks t WHERE msg_id=ANY($1)))`, ids).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func certificateQueueSnapshotControl(t *testing.T, f liveTestFixture, message int64) {
	t.Helper()
	ids := []int64{message}
	before := certificateQueueRows(t, f, ids)
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var queueBefore, queueAfter []byte
	if err = tx.QueryRow(f.ctx, "SELECT to_jsonb(q) FROM pgmq.q_lawyerbano_jobs q WHERE msg_id=$1", message).Scan(&queueBefore); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "INSERT INTO app.job_failures(msg_id,read_count,reason,terminal) VALUES($1,1,'handler_failed',false)", message); err != nil {
		t.Fatal("TEST ONLY separate failure mutation", err)
	}
	if bytes.Equal(before, certificateQueueSnapshot(t, f.ctx, tx, ids)) {
		t.Fatal("snapshot missed separate failure with queue fixed")
	}
	if err = tx.QueryRow(f.ctx, "SELECT to_jsonb(q) FROM pgmq.q_lawyerbano_jobs q WHERE msg_id=$1", message).Scan(&queueAfter); err != nil || !bytes.Equal(queueBefore, queueAfter) {
		t.Fatal("negative control changed the queue row", err)
	}
	if err = tx.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, certificateQueueRows(t, f, ids)) {
		t.Fatal("negative control did not restore original state")
	}
}

func TestDisposableCertificateGenericQueueExclusion(t *testing.T) {
	f, certificate, attendance, task, message := certificateQueueExclusionFixture(t)
	certificateQueueSnapshotControl(t, f, message)
	base := NewStore(f.store.pool, bytes.Repeat([]byte{1}, 32))
	readers := []struct {
		name  string
		queue jobs.Queue
	}{
		{"generic", base},
		{"live_wrapper", NewLiveQueue(base, nil, false, false, false)},
		{"product", NewProductQueue(NewMediaDiscoveryQueue(base, nil, false, false, false, false), nil, false)},
	}
	ids := []int64{message}
	for _, kind := range []string{"certificate_evaluate", "certificate_render"} {
		var id int64
		if err := f.owner.QueryRow(f.ctx, "SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind',$1::text,'operation_key',$2::text))", kind, uuid.NewString()).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	var original []byte
	if err := f.owner.QueryRow(f.ctx, "SELECT message FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", message).Scan(&original); err != nil {
		t.Fatal(err)
	}
	for _, body := range [][]byte{original, []byte(`{"kind":"prune_rate_windows","operation_key":"TEST ONLY substituted"}`), []byte(`{"operation_key":"TEST ONLY missing kind"}`), []byte(`null`)} {
		if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET message=$2::jsonb WHERE msg_id=$1", message, string(body)); err != nil {
			t.Fatal(err)
		}
		before := certificateQueueRows(t, f, ids)
		for _, reader := range readers {
			if got, err := reader.queue.Next(f.ctx); err != nil || got != nil {
				t.Fatal("generic reader leased certificate", reader.name, got, err)
			}
			if !bytes.Equal(before, certificateQueueRows(t, f, ids)) {
				t.Fatal("generic reader changed certificate delivery", reader.name)
			}
			var ordinary int64
			if err := f.owner.QueryRow(f.ctx, "SELECT pgmq.send('lawyerbano_jobs',jsonb_build_object('kind','prune_rate_windows','operation_key',$1::text))", "TEST ONLY "+reader.name).Scan(&ordinary); err != nil {
				t.Fatal(err)
			}
			got, err := reader.queue.Next(f.ctx)
			if err != nil || got == nil || got.ID != ordinary || got.ReadCount != 1 || got.Kind != "prune_rate_windows" || got.OperationKey != "TEST ONLY "+reader.name {
				t.Fatal("ordinary eligible message did not lease", reader.name, got, err)
			}
			if !bytes.Equal(before, certificateQueueRows(t, f, ids)) {
				t.Fatal("ordinary lease changed certificate rows", reader.name)
			}
			if _, err := f.owner.Exec(f.ctx, "DELETE FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", ordinary); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := f.owner.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET message=$2::jsonb WHERE msg_id=$1", message, string(original)); err != nil {
		t.Fatal(err)
	}
	before := certificateQueueRows(t, f, ids)
	for _, reader := range readers {
		for _, raw := range []string{`{"kind":"unknown","operation_key":"TEST ONLY"}`, `{"operation_key":"TEST ONLY"}`, `{"kind":null,"operation_key":"TEST ONLY"}`, `null`} {
			var ordinary int64
			if err := f.owner.QueryRow(f.ctx, "SELECT pgmq.send('lawyerbano_jobs',$1::jsonb)", raw).Scan(&ordinary); err != nil {
				t.Fatal(err)
			}
			got, err := reader.queue.Next(f.ctx)
			if !errors.Is(err, jobs.ErrInvalidContract) || got == nil || got.ID != ordinary || got.ReadCount != 1 {
				t.Fatal("ordinary malformed message semantics changed", reader.name, raw, got, err)
			}
			if !bytes.Equal(before, certificateQueueRows(t, f, ids)) {
				t.Fatal("ordinary malformed lease changed certificate state", reader.name)
			}
			if _, err := f.owner.Exec(f.ctx, "DELETE FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", ordinary); err != nil {
				t.Fatal(err)
			}
		}
	}
	attendance.current = false
	if got, err := certificate.Next(f.ctx); err == nil || got != nil {
		t.Fatal("dedicated reader ignored current proof", got, err)
	}
	if !bytes.Equal(before, certificateQueueRows(t, f, ids)) {
		t.Fatal("held dedicated proof spent delivery")
	}
	attendance.current = true
	got, err := certificate.Next(f.ctx)
	if err != nil || got == nil || got.ID != message || got.OperationKey != task || got.ReadCount != 1 || got.Kind != "certificate_evaluate" {
		t.Fatal("restored dedicated original reader", got, err)
	}
	var seconds float64
	if err := f.owner.QueryRow(f.ctx, "SELECT extract(epoch FROM vt-clock_timestamp()) FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1", message).Scan(&seconds); err != nil || seconds <= 150 || seconds > 180 {
		t.Fatal("dedicated visibility changed", seconds, err)
	}
}

func certificateReaderDefinitions(t *testing.T, f liveTestFixture) (body, metadata, dedicated []byte) {
	t.Helper()
	err := f.owner.QueryRow(f.ctx, `SELECT jsonb_agg(prosrc ORDER BY proname),
 jsonb_agg(jsonb_build_object('oid',oid,'owner',proowner,'security',prosecdef,'config',proconfig,'acl',proacl,'language',prolang,'volatile',provolatile,'parallel',proparallel,'args',proargtypes::text) ORDER BY proname)
 FROM pg_proc WHERE oid IN('app.read_job()'::regprocedure,'app.read_product_job(boolean,boolean,boolean,boolean,boolean)'::regprocedure)`).Scan(&body, &metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.owner.QueryRow(f.ctx, "SELECT convert_to(pg_get_functiondef('app.read_certificate_job(uuid)'::regprocedure),'UTF8')").Scan(&dedicated); err != nil {
		t.Fatal(err)
	}
	return body, metadata, dedicated
}

func TestDisposableCertificateQueueExclusionMigration(t *testing.T) {
	f, _, _, _, message := certificateQueueExclusionFixture(t)
	up, err := migrations.ReadFile("migrations/000047_certificate_queue_exclusion.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	down, err := migrations.ReadFile("migrations/000047_certificate_queue_exclusion.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	before, metadata, dedicated := certificateReaderDefinitions(t, f)
	queued := certificateQueueRows(t, f, []int64{message})
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err = tx.Exec(f.ctx, string(down)); err != nil {
		t.Fatal("047 down", err)
	}
	predecessor, err := migrations.ReadFile("migrations/000032_product_queue.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"read_job", "read_product_job"} {
		var source string
		if err = tx.QueryRow(f.ctx, "SELECT prosrc FROM pg_proc WHERE pronamespace='app'::regnamespace AND proname=$1", name).Scan(&source); err != nil || !strings.Contains(string(predecessor), "AS $$"+source+"$$;") {
			t.Fatal("047 down did not restore exact predecessor", name, err)
		}
		query := "SELECT msg_id,read_count FROM app.read_job()"
		if name == "read_product_job" {
			query = "SELECT msg_id,read_count FROM app.read_product_job(false,false,false,false,false)"
		}
		var id int64
		var count int
		if err = tx.QueryRow(f.ctx, query).Scan(&id, &count); err != nil || id != message || count != 1 {
			t.Fatal("predecessor counterexample not reached", name, id, count, err)
		}
		if _, err = tx.Exec(f.ctx, "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=0,vt=clock_timestamp()-interval '1 second',last_read_at=NULL WHERE msg_id=$1", message); err != nil {
			t.Fatal(err)
		}
	}
	if err = tx.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(queued, certificateQueueRows(t, f, []int64{message})) {
		t.Fatal("rollback retained predecessor lease")
	}
	after, afterMeta, afterDedicated := certificateReaderDefinitions(t, f)
	if !bytes.Equal(before, after) || !bytes.Equal(metadata, afterMeta) || !bytes.Equal(dedicated, afterDedicated) {
		t.Fatal("rollback changed function identity or guards")
	}
	tx, err = f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, migration := range [][]byte{down, up, up} {
		if _, err = tx.Exec(f.ctx, string(migration)); err != nil {
			t.Fatal("047 down/up/up", err)
		}
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	after, afterMeta, afterDedicated = certificateReaderDefinitions(t, f)
	if !bytes.Equal(before, after) || !bytes.Equal(metadata, afterMeta) || !bytes.Equal(dedicated, afterDedicated) {
		t.Fatal("replacement changed predecessor metadata or dedicated reader")
	}
	for _, query := range []string{"SELECT msg_id FROM app.read_job()", "SELECT msg_id FROM app.read_product_job(false,false,false,false,false)"} {
		var id int64
		if err = f.store.pool.QueryRow(f.ctx, query).Scan(&id); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal("runtime exclusion after down/up/up", id, err)
		}
	}
	if !bytes.Equal(queued, certificateQueueRows(t, f, []int64{message})) {
		t.Fatal("migration changed retained delivery")
	}
}
