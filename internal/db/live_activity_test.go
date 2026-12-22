package db_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/google/uuid"
)

func activitySigned(t *testing.T, f registrationFixture, inbox *db.LiveInbox, kind string, at time.Time, object map[string]any) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"event": kind, "event_ts": at.UnixMilli(), "payload": map[string]any{"account_id": "synthetic-provider-account", "object": object}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	stamp := strconv.FormatInt(now.Unix(), 10)
	mac := hmac.New(sha256.New, []byte("synthetic-activity-secret"))
	mac.Write(append([]byte("v0:"+stamp+":"), raw...))
	verifier, err := live.NewWebhookVerifier("synthetic-activity-secret", "synthetic-provider-account")
	if err != nil {
		t.Fatal(err)
	}
	event, err := verifier.Verify(raw, stamp, "v0="+hex.EncodeToString(mac.Sum(nil)), now)
	if err != nil {
		t.Fatal(err)
	}
	if err = inbox.IngestLiveWebhook(f.ctx, raw, event); err != nil {
		t.Fatal(err)
	}
	var id string
	if err = f.owner.QueryRow(f.ctx, "SELECT id FROM app.live_webhook_receipts WHERE body_hash=$1", event.Digest[:]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err = db.NewLiveEventService(f.store, inbox).Process(f.ctx, id); err != nil {
		t.Fatal("signed activity application", err)
	}
}

func TestDisposableLiveActivityPurchasedPrivacy(t *testing.T) {
	f, scheduledStart := newRegistrationFixtureBeforeWindow(t)
	peer := f.actor(t, "student")
	peerPurchase := f.financeFixture
	peerPurchase.session = peer
	quote, err := peerPurchase.quotes.CreateQuote(f.ctx, peer, uuid.NewString(), f.request)
	if err != nil {
		t.Fatal("peer quote", err)
	}
	peerOrder, _, err := peerPurchase.store.PrepareOrder(f.ctx, peer, uuid.NewString(), checkout.CreateRequest{QuoteID: quote.ID, AcceptTerms: true})
	if err != nil {
		t.Fatal("peer order", err)
	}
	if won, err := peerPurchase.store.ClaimDispatch(f.ctx, peer, peerOrder.Order.ID); err != nil || !won {
		t.Fatal("peer purchase dispatch", won, err)
	}
	observation := capturedObservation(peerOrder)
	observation.Order.ID, observation.Payment.OrderID, observation.Payment.ID = "order_activity_peer", "order_activity_peer", "pay_activity_peer"
	if err := peerPurchase.store.Associate(f.ctx, peerOrder.Order.ID, observation.Order); err != nil {
		t.Fatal("peer provider association", err)
	}
	if err := peerPurchase.store.Observe(f.ctx, peerOrder.Order.ID, observation); err != nil {
		t.Fatal("peer capture", err)
	}
	f.currentWindow(t, scheduledStart)
	request, w := f.createRegistration(t)
	if _, won, err := f.store.ClaimRegistrationDispatch(f.ctx, request); err != nil || !won {
		t.Fatal("registration permission", won, err)
	}
	if err := f.store.RecordRegistrationResult(f.ctx, request, live.RegistrationResult{Outcome: "approved", RegistrantID: "activity-student", Email: w.Email, Status: "approved", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal("actual registration binding", err)
	}
	peerKey := uuid.NewString()
	if _, err := f.store.ChangeRegistration(f.ctx, peer, peerKey, f.class, db.RegistrationChange{ExpectedRevision: 1, Action: "create"}); err != nil {
		t.Fatal("peer registration", err)
	}
	peerWork, won, err := f.store.ClaimRegistrationDispatch(f.ctx, peerKey)
	if err != nil || !won {
		t.Fatal("peer permission", won, err)
	}
	if err = f.store.RecordRegistrationResult(f.ctx, peerKey, live.RegistrationResult{Outcome: "approved", RegistrantID: "activity-peer", Email: peerWork.Email, Status: "approved", ObservedAt: time.Now().UTC()}); err != nil {
		t.Fatal("peer binding", err)
	}
	cipher, err := identity.NewTokenCipher(bytes.Repeat([]byte{27}, 32))
	if err != nil {
		t.Fatal(err)
	}
	inbox := db.NewLiveInbox(f.pool, cipher, "synthetic-provider-account")
	t.Cleanup(func() {
		if _, err := f.owner.Exec(context.Background(), "TRUNCATE app.live_webhook_receipts CASCADE"); err != nil {
			t.Error(err)
		}
	})
	start := time.Now().UTC().Add(-10 * time.Second).Truncate(time.Millisecond)
	object := func() map[string]any {
		return map[string]any{"id": "98765432101", "uuid": "activity-occurrence", "host_id": "access-owner", "type": 2, "start_time": start.Format(time.RFC3339Nano)}
	}
	activitySigned(t, f, inbox, "meeting.started", start, object())
	for i, reg := range []string{"activity-student", "unbound-peer", "activity-peer"} {
		body := object()
		body["participant"] = map[string]any{"participant_uuid": reg, "user_id": strconv.Itoa(51 + i), "registrant_id": reg, "email": "untrusted@example.test", "user_name": "Untrusted name"}
		activitySigned(t, f, inbox, "meeting.participant_joined", start.Add(time.Duration(i+1)*time.Second), body)
	}
	staff, err := f.store.Activity(f.ctx, f.sa, f.class)
	if err != nil || len(staff.Participants) != 3 || staff.Boundaries == nil || staff.Incidents == nil {
		t.Fatal("staff activity", staff, err)
	}
	bound := 0
	for _, p := range staff.Participants {
		if p.AccountID != nil {
			bound++
			if (*p.AccountID != f.session.Account.ID && *p.AccountID != peer.Account.ID) || p.BindingStatus != "bound" {
				t.Fatal("exact binding", p)
			}
		} else if p.BindingStatus != "pending_review" {
			t.Fatal("unknown binding", p)
		}
	}
	if bound != 2 {
		t.Fatal("binding count", bound)
	}
	student, err := f.store.Activity(f.ctx, f.session, f.class)
	if err != nil || len(student.Participants) != 1 || student.Participants[0].AccountID == nil || *student.Participants[0].AccountID != f.session.Account.ID || student.Boundaries == nil || len(student.Boundaries) != 0 {
		t.Fatal("student private projection", student, err)
	}
	if out, err := f.store.Activity(f.ctx, f.actor(t, "admin"), f.class); err != nil || len(out.Participants) != 3 {
		t.Fatal("admin metadata scope", out, err)
	}
	if out, err := f.store.Activity(f.ctx, f.actor(t, "instructor"), f.class); !errors.Is(err, live.ErrNotFound) || out.ClassID != "" {
		t.Fatal("unassigned instructor scope", out, err)
	}
	if out, err := f.store.Activity(f.ctx, f.actor(t, "student"), f.class); !errors.Is(err, live.ErrNotFound) || out.ClassID != "" {
		t.Fatal("foreign scope", out, err)
	}
	f.journal.mu.Lock()
	saved := f.journal.records[request+"applied"]
	delete(f.journal.records, request+"applied")
	f.journal.mu.Unlock()
	if out, err := f.store.Activity(f.ctx, f.sa, f.class); !errors.Is(err, live.ErrRecovery) || out.ClassID != "" || out.Participants != nil {
		t.Fatal("missing receipt exposes private activity", out, err)
	}
	f.journal.mu.Lock()
	f.journal.records[request+"applied"] = saved
	f.journal.mu.Unlock()
	if _, err := f.store.Activity(f.ctx, f.sa, f.class); err != nil {
		t.Fatal("restored exact proof", err)
	}
}
