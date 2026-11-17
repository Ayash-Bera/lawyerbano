package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type LiveInbox struct {
	pool      *pgxpool.Pool
	cipher    identity.TokenCipher
	accountID string
}

func NewLiveInbox(pool *pgxpool.Pool, cipher identity.TokenCipher, accountID string) *LiveInbox {
	return &LiveInbox{pool: pool, cipher: cipher, accountID: accountID}
}

func (s *LiveInbox) IngestLiveWebhook(ctx context.Context, raw []byte, event live.VerifiedWebhook) error {
	if s == nil || s.pool == nil || s.cipher == nil || !inboxText(s.accountID) {
		return live.ErrUnavailable
	}
	if !validInboxEvent(raw, event, s.accountID) || !freshInboxSignature(event.SignatureAt, time.Now()) {
		return live.ErrValidation
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	r := live.WebhookReceipt{ID: uuid.NewString(), AccountID: event.AccountID, Event: event.Event, EventAt: event.EventAt, SignatureAt: event.SignatureAt, Digest: event.Digest}
	encrypted, err := s.cipher.Seal(string(raw), inboxBinding(r))
	if err != nil {
		return live.ErrUnavailable
	}
	err = s.intakeTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO app.live_webhook_receipts(id,account_id,event,event_at,signature_at,body_hash,raw_ciphertext)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(account_id,body_hash) DO NOTHING`, r.ID, r.AccountID, r.Event, r.EventAt, r.SignatureAt, r.Digest[:], encrypted)
		if err != nil {
			return err
		}
		var id string
		if err = tx.QueryRow(ctx, "SELECT id FROM app.live_webhook_receipts WHERE account_id=$1 AND body_hash=$2", s.accountID, r.Digest[:]).Scan(&id); err != nil {
			return err
		}
		stored, err := s.loadInbox(ctx, tx, id)
		if err != nil {
			return err
		}
		if !bytes.Equal(stored.Raw, raw) || stored.Event != event.Event || !stored.EventAt.Equal(event.EventAt) {
			return live.ErrRecovery
		}
		var now time.Time
		if err = tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
			return err
		}
		if !freshInboxSignature(event.SignatureAt, now) {
			return live.ErrValidation
		}
		if tag.RowsAffected() > 0 {
			_, err = tx.Exec(ctx, "SELECT app.enqueue_live_webhook($1)", id)
			return err
		}
		var queued bool
		if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app.live_webhook_queue WHERE receipt_id=$1)", id).Scan(&queued); err != nil {
			return err
		}
		if !queued {
			return live.ErrRecovery
		}
		return nil
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (s *LiveInbox) intakeTx(ctx context.Context, apply func(context.Context, pgx.Tx) error) (result error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin live intake: %w", err)
	}
	defer func() {
		// Intake cleanup must fit inside the provider acknowledgement budget.
		cleanup, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		if err := tx.Rollback(cleanup); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			result = errors.Join(result, fmt.Errorf("rollback live intake: %w", err))
		}
	}()
	if _, err = tx.Exec(ctx, "SET LOCAL statement_timeout='1800ms'; SET LOCAL lock_timeout='1500ms'"); err != nil {
		return fmt.Errorf("bound live intake: %w", err)
	}
	for _, check := range []func(context.Context, pgx.Tx) error{checkLiveDelivery, checkPaymentDelivery, checkRefundResultDeadline} {
		if err = check(ctx, tx); err != nil {
			return err
		}
	}
	if err = apply(ctx, tx); err != nil {
		return err
	}
	for _, check := range []func(context.Context, pgx.Tx) error{checkLiveDelivery, checkPaymentDelivery, checkRefundResultDeadline} {
		if err = check(ctx, tx); err != nil {
			return err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit live intake: %w", err)
	}
	return nil
}

func (s *LiveInbox) LoadLiveWebhook(ctx context.Context, id string) (live.WebhookReceipt, error) {
	if s == nil || s.pool == nil || s.cipher == nil || !inboxText(s.accountID) {
		return live.WebhookReceipt{}, live.ErrUnavailable
	}
	if !canonicalID(id) {
		return live.WebhookReceipt{}, live.ErrValidation
	}
	v, err := withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (live.WebhookReceipt, error) { return s.loadInbox(ctx, tx, id) })
	if err != nil {
		return live.WebhookReceipt{}, err
	}
	return v, nil
}

func (s *LiveInbox) loadInbox(ctx context.Context, tx pgx.Tx, id string) (live.WebhookReceipt, error) {
	var r live.WebhookReceipt
	var hash, encrypted []byte
	err := tx.QueryRow(ctx, `SELECT id,account_id,event,event_at,signature_at,received_at,body_hash,raw_ciphertext
 FROM app.live_webhook_receipts WHERE id=$1 AND account_id=$2 FOR SHARE`, id, s.accountID).Scan(&r.ID, &r.AccountID, &r.Event, &r.EventAt, &r.SignatureAt, &r.ReceivedAt, &hash, &encrypted)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, live.ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if len(hash) != len(r.Digest) {
		return live.WebhookReceipt{}, live.ErrRecovery
	}
	copy(r.Digest[:], hash)
	raw, err := s.cipher.Open(encrypted, inboxBinding(r))
	if err != nil || len(raw) == 0 || len(raw) > 1<<20 || sha256.Sum256([]byte(raw)) != r.Digest {
		return live.WebhookReceipt{}, live.ErrRecovery
	}
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal([]byte(raw), &envelope) != nil {
		return live.WebhookReceipt{}, live.ErrRecovery
	}
	event := live.VerifiedWebhook{AccountID: r.AccountID, Event: r.Event, EventAt: r.EventAt, SignatureAt: r.SignatureAt, Digest: r.Digest, Payload: envelope.Payload}
	if !validInboxEvent([]byte(raw), event, s.accountID) {
		return live.WebhookReceipt{}, live.ErrRecovery
	}
	r.Raw = []byte(raw)
	return r, nil
}

func validInboxEvent(raw []byte, v live.VerifiedWebhook, account string) bool {
	if len(raw) == 0 || len(raw) > 1<<20 || !utf8.Valid(raw) || v.AccountID != account || !inboxText(v.Event) || sha256.Sum256(raw) != v.Digest ||
		v.SignatureAt.IsZero() || v.SignatureAt.Nanosecond() != 0 || v.SignatureAt.Year() < 1970 || v.SignatureAt.Year() > 9999 {
		return false
	}
	var envelope struct {
		Event   string          `json:"event"`
		Millis  int64           `json:"event_ts"`
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Event != v.Event || envelope.Millis <= 0 || envelope.Millis > 253402300799999 ||
		!time.UnixMilli(envelope.Millis).Equal(v.EventAt) || !bytes.Equal(envelope.Payload, v.Payload) {
		return false
	}
	var payload struct {
		AccountID  string          `json:"account_id"`
		Object     json.RawMessage `json:"object"`
		PlainToken string          `json:"plainToken"`
	}
	if json.Unmarshal(envelope.Payload, &payload) != nil {
		return false
	}
	if v.Event == "endpoint.url_validation" {
		return len(payload.PlainToken) > 0 && len(payload.PlainToken) <= 1024
	}
	object := bytes.TrimSpace(payload.Object)
	return payload.AccountID == account && len(object) > 0 && object[0] == '{'
}

func inboxText(v string) bool {
	return len(v) > 0 && len(v) <= 128 && utf8.ValidString(v) && strings.IndexFunc(v, unicode.IsControl) < 0
}
func freshInboxSignature(at, now time.Time) bool {
	delta := now.Sub(at)
	return delta >= -5*time.Minute && delta <= 5*time.Minute
}
func inboxBinding(r live.WebhookReceipt) string {
	return strings.Join([]string{"live-inbox/v1", r.ID, r.AccountID, r.Event, strconv.FormatInt(r.EventAt.UnixMilli(), 10), strconv.FormatInt(r.SignatureAt.Unix(), 10), hex.EncodeToString(r.Digest[:])}, "\x00")
}
