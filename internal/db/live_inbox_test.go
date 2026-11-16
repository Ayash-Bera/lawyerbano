package db_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
)

func inboxFixture(t *testing.T) (financeFixture, *db.LiveInbox, []byte, live.VerifiedWebhook) {
	t.Helper()
	f := newFinanceFixture(t)
	cipher, err := identity.NewTokenCipher(bytes.Repeat([]byte{13}, 32))
	if err != nil {
		t.Fatal(err)
	}
	account := "inbox_" + uuid.NewString()
	verifier, err := live.NewWebhookVerifier("local-secret", account)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(fmt.Sprintf(`{"event":"recording.completed","event_ts":%d,"payload":{"account_id":%q,"object":{"id":"12345678901","download_token":"private-raw-token"}}}`, time.Now().Add(-time.Hour).UnixMilli(), account))
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte("local-secret"))
	mac.Write(append([]byte("v0:"+timestamp+":"), raw...))
	event, err := verifier.Verify(raw, timestamp, "v0="+hex.EncodeToString(mac.Sum(nil)), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := f.owner.Exec(context.Background(), "TRUNCATE app.live_webhook_receipts CASCADE"); err != nil {
			t.Error(err)
		}
	})
	return f, db.NewLiveInbox(f.pool, cipher, account), raw, event
}

func TestDisposableLiveInboxDurabilityAndConcurrentReplay(t *testing.T) {
	f, s, raw, event := inboxFixture(t)
	if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true"); err != nil {
		t.Fatal(err)
	}
	if err := s.IngestLiveWebhook(f.ctx, raw, event); err != nil {
		t.Fatal("held intake", err)
	}
	var id string
	var ciphertext []byte
	if err := f.pool.QueryRow(f.ctx, "SELECT id,raw_ciphertext FROM app.live_webhook_receipts WHERE account_id=$1", event.AccountID).Scan(&id, &ciphertext); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ciphertext, []byte("private-raw-token")) || bytes.Equal(ciphertext, raw) {
		t.Fatal("raw secret persisted in plaintext")
	}
	v, err := s.LoadLiveWebhook(f.ctx, id)
	if err != nil || !bytes.Equal(v.Raw, raw) || v.Digest != event.Digest || v.AccountID != event.AccountID || v.Event != event.Event || v.ReceivedAt.IsZero() {
		t.Fatal("stored evidence", err)
	}
	event.SignatureAt = event.SignatureAt.Add(time.Second)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- s.IngestLiveWebhook(f.ctx, raw, event) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal("duplicate intake", err)
		}
	}
	var receipts, messages int
	if err = f.pool.QueryRow(f.ctx, "SELECT count(*) FROM app.live_webhook_receipts WHERE account_id=$1", event.AccountID).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE message->>'kind'='live_webhook' AND message->>'operation_key'=$1", id).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if receipts != 1 || messages != 1 {
		t.Fatal("duplicate receipt or dispatch", receipts, messages)
	}
	for range 2 {
		if _, err = f.pool.Exec(f.ctx, "SELECT app.enqueue_live_webhook($1)", id); err != nil {
			t.Fatal("queue association replay", err)
		}
	}
	if err = f.owner.QueryRow(f.ctx, "SELECT count(*) FROM pgmq.q_lawyerbano_jobs WHERE message->>'operation_key'=$1", id).Scan(&messages); err != nil || messages != 1 {
		t.Fatal("queue association duplicated", messages, err)
	}
	for _, sql := range []string{"UPDATE app.live_webhook_receipts SET event='changed' WHERE id=$1", "UPDATE app.live_webhook_receipts SET id=id WHERE id=$1", "DELETE FROM app.live_webhook_receipts WHERE id=$1", "UPDATE app.live_webhook_queue SET message_id=0 WHERE receipt_id=$1"} {
		if _, err = f.pool.Exec(f.ctx, sql, id); err == nil {
			t.Fatal("runtime changed immutable evidence")
		}
	}
}

func TestDisposableLiveInboxRejectsUnboundEvidenceAndRollsBackQueueFailure(t *testing.T) {
	f, s, raw, event := inboxFixture(t)
	for _, change := range []func(*live.VerifiedWebhook){
		func(v *live.VerifiedWebhook) { v.Digest[0] ^= 1 }, func(v *live.VerifiedWebhook) { v.Event = "meeting.ended" },
		func(v *live.VerifiedWebhook) { v.AccountID = "foreign" }, func(v *live.VerifiedWebhook) { v.EventAt = v.EventAt.Add(time.Second) },
		func(v *live.VerifiedWebhook) { v.SignatureAt = time.Now().Add(-6 * time.Minute) },
	} {
		v := event
		change(&v)
		if err := s.IngestLiveWebhook(f.ctx, raw, v); err == nil {
			t.Fatal("unbound verified event accepted")
		}
	}
	if _, err := f.owner.Exec(f.ctx, "REVOKE EXECUTE ON FUNCTION app.enqueue_live_webhook(uuid) FROM lawyerbano_runtime"); err != nil {
		t.Fatal(err)
	}
	defer f.owner.Exec(context.Background(), "GRANT EXECUTE ON FUNCTION app.enqueue_live_webhook(uuid) TO lawyerbano_runtime")
	if err := s.IngestLiveWebhook(f.ctx, raw, event); err == nil {
		t.Fatal("queue failure acknowledged")
	}
	var n int
	if err := f.owner.QueryRow(f.ctx, "SELECT count(*) FROM app.live_webhook_receipts WHERE account_id=$1", event.AccountID).Scan(&n); err != nil || n != 0 {
		t.Fatal("partial receipt committed", n, err)
	}
	if _, err := f.owner.Exec(f.ctx, "GRANT EXECUTE ON FUNCTION app.enqueue_live_webhook(uuid) TO lawyerbano_runtime"); err != nil {
		t.Fatal(err)
	}
	if err := s.IngestLiveWebhook(f.ctx, raw, event); err != nil {
		t.Fatal("retry after rollback", err)
	}
	var id string
	if err := f.pool.QueryRow(f.ctx, "SELECT id FROM app.live_webhook_receipts WHERE account_id=$1", event.AccountID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	cipher, _ := identity.NewTokenCipher(bytes.Repeat([]byte{13}, 32))
	other := db.NewLiveInbox(f.pool, cipher, "foreign")
	if value, err := other.LoadLiveWebhook(f.ctx, id); !errors.Is(err, live.ErrNotFound) || len(value.Raw) != 0 {
		t.Fatal("foreign reader returned payload")
	}
	wrongCipher, _ := identity.NewTokenCipher(bytes.Repeat([]byte{14}, 32))
	other = db.NewLiveInbox(f.pool, wrongCipher, event.AccountID)
	if value, err := other.LoadLiveWebhook(f.ctx, id); err == nil || len(value.Raw) != 0 {
		t.Fatal("wrong key returned payload")
	}
}

func TestDisposableLiveInboxChallengeAndMigration(t *testing.T) {
	f, s, _, event := inboxFixture(t)
	verifier, err := live.NewWebhookVerifier("local-secret", event.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(fmt.Sprintf(`{"event":"endpoint.url_validation","event_ts":%d,"payload":{"plainToken":"private-challenge"}}`, time.Now().UnixMilli()))
	timestamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte("local-secret"))
	mac.Write(append([]byte("v0:"+timestamp+":"), raw...))
	event, err = verifier.Verify(raw, timestamp, "v0="+hex.EncodeToString(mac.Sum(nil)), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.IngestLiveWebhook(f.ctx, raw, event); err != nil {
		t.Fatal("durable validation challenge", err)
	}
	var id string
	if err = f.pool.QueryRow(f.ctx, "SELECT id FROM app.live_webhook_receipts WHERE account_id=$1", event.AccountID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if v, err := s.LoadLiveWebhook(f.ctx, id); err != nil || !bytes.Equal(v.Raw, raw) {
		t.Fatal("retained validation receipt", err)
	}
	down, err := os.ReadFile("migrations/000023_live_events.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, err := os.ReadFile("migrations/000023_live_events.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err = tx.Exec(f.ctx, string(down)); err != nil {
		t.Fatal("down migration", err)
	}
	if _, err = tx.Exec(f.ctx, string(up)); err != nil {
		t.Fatal("up migration", err)
	}
	var n int
	if err = tx.QueryRow(f.ctx, "SELECT count(*) FROM pg_class WHERE oid IN('app.live_webhook_receipts'::regclass,'app.live_webhook_queue'::regclass) AND relrowsecurity").Scan(&n); err != nil || n != 2 {
		t.Fatal("inbox RLS", n, err)
	}
}

func TestDisposableLiveInboxLockWaitHonorsCallerBudget(t *testing.T) {
	f, s, raw, event := inboxFixture(t)
	if err := s.IngestLiveWebhook(f.ctx, raw, event); err != nil {
		t.Fatal(err)
	}
	blocker, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(f.ctx)
	if _, err = blocker.Exec(f.ctx, "SELECT id FROM app.live_webhook_receipts WHERE account_id=$1 FOR UPDATE", event.AccountID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = s.IngestLiveWebhook(ctx, raw, event)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatal("intake exceeded caller budget", err)
	}
	if err = blocker.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.IngestLiveWebhook(f.ctx, raw, event); err != nil {
		t.Fatal("receipt recovery", err)
	}
}
