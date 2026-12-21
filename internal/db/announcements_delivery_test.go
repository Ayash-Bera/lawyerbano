package db_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/announcements"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/discussions"
	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/google/uuid"
)

type announcementSender struct {
	requests []announcements.SendRequest
	fail     string
}

func (*announcementSender) Binding() string { return strings.Repeat("a", 64) }
func (s *announcementSender) Send(_ context.Context, r announcements.SendRequest) (string, error) {
	s.requests = append(s.requests, r)
	if r.Channel == s.fail {
		return "", errors.New("private provider response")
	}
	return uuid.NewString(), nil
}

func announcementDeliveryFixture(t *testing.T) (financeFixture, *db.AnnouncementStore, string) {
	t.Helper()
	f := newFinanceFixture(t)
	f.captured(t)
	s := db.NewAnnouncementStore(f.pool, f.accounts, f.store)
	super := f.actor(t, "super_admin")
	scope := announcements.Scope{Kind: "batch", ID: f.request.BatchID}
	draft, err := s.Change(f.ctx, super, announcements.Change{Kind: "create", Key: uuid.NewString(), Scope: scope, Title: "Update", Body: "Private lesson update"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Change(f.ctx, super, announcements.Change{Kind: "publish", Category: "operational", Key: uuid.NewString(), ID: draft.ID, ExpectedRevision: 1, Scope: scope})
	if err != nil || p.Publication.DeliveryStatus != "pending_delivery" {
		t.Fatal("publication changed")
	}
	return f, s, p.Publication.EventID
}

func TestDisposableAnnouncementDeliveryPartialRetry(t *testing.T) {
	f, s, event := announcementDeliveryFixture(t)
	sender := &announcementSender{fail: "push"}
	worker := &announcements.Worker{Repository: s}
	if err := worker.Cycle(f.ctx); err != nil {
		t.Fatal(err)
	}
	var generation int
	if err := f.pool.QueryRow(f.ctx, "SELECT generation FROM app.announcement_outbox WHERE event_id=$1", event).Scan(&generation); err != nil || generation != 0 {
		t.Fatal("unset provider claimed work")
	}
	worker.Sender = sender
	if err := worker.Cycle(f.ctx); err == nil {
		t.Fatal("provider error reported success")
	}
	var status string
	var email, push *string
	if err := f.pool.QueryRow(f.ctx, "SELECT delivery_status,email_receipt,push_receipt FROM app.announcement_outbox WHERE event_id=$1", event).Scan(&status, &email, &push); err != nil || status != "pending_delivery" || email == nil || push != nil {
		t.Fatal("partial success lost or marked sent")
	}
	if _, err := f.pool.Exec(f.ctx, "UPDATE app.announcement_outbox SET lease_until=clock_timestamp()-interval '1 second',next_attempt_at=clock_timestamp()-interval '1 second' WHERE event_id=$1", event); err != nil {
		t.Fatal(err)
	}
	sender.fail = ""
	if err := worker.Cycle(f.ctx); err != nil {
		t.Fatal(err)
	}
	if len(sender.requests) != 3 || sender.requests[0].Channel != "email" || sender.requests[1].Channel != "push" || sender.requests[2].IdempotencyKey != sender.requests[1].IdempotencyKey {
		t.Fatal("retry repeated successful channel or changed identity")
	}
	if err := f.pool.QueryRow(f.ctx, "SELECT delivery_status FROM app.announcement_outbox WHERE event_id=$1", event).Scan(&status); err != nil || status != "sent" {
		t.Fatal("accepted channels not completed")
	}
	if err := worker.Cycle(f.ctx); err != nil || len(sender.requests) != 3 {
		t.Fatal("completed delivery repeated")
	}
	if _, err := s.Notice(f.ctx, f.session, event); err != nil {
		t.Fatal("delivery hid notice")
	}
	list, err := s.List(f.ctx, f.actor(t, "super_admin"), announcements.Scope{Kind: "batch", ID: f.request.BatchID}, discussions.Query{Limit: 20})
	if err != nil || len(list.Items) != 1 || list.Items[0].Publication.DeliveryStatus != "sent" {
		t.Fatal("staff delivery projection missing")
	}
	n := db.NewNotificationStore(f.pool, f.accounts, f.store)
	if err := n.Sync(f.ctx, 100); err != nil {
		t.Fatal("delivery hid in-app projection", err)
	}
	if _, err := n.List(f.ctx, f.session, notifications.Query{Limit: 20}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(f.ctx, "UPDATE app.announcement_outbox SET email_receipt=NULL WHERE event_id=$1", event); err == nil {
		t.Fatal("receipt could be erased")
	}
}

func TestDisposableAnnouncementDeliveryLeaseAndAuthority(t *testing.T) {
	for _, mode := range []string{"expired", "replaced", "blocked", "recovery", "provider", "horizon"} {
		t.Run(mode, func(t *testing.T) {
			f, s, event := announcementDeliveryFixture(t)
			sender := &announcementSender{}
			d, err := s.ClaimDelivery(f.ctx, sender.Binding())
			if err != nil || d == nil {
				t.Fatal("claim", err)
			}
			if other, e := s.ClaimDelivery(f.ctx, sender.Binding()); e != nil || other != nil {
				t.Fatal("active lease reclaimed")
			}
			switch mode {
			case "expired", "replaced":
				_, err = f.pool.Exec(f.ctx, "UPDATE app.announcement_outbox SET lease_until=clock_timestamp()-interval '1 second' WHERE event_id=$1", event)
				if mode == "replaced" && err == nil {
					_, err = s.ClaimDelivery(f.ctx, sender.Binding())
				}
			case "blocked":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.accounts SET blocked=true WHERE id=$1", f.session.Account.ID)
			case "recovery":
				_, err = f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=true WHERE singleton")
			case "provider":
				d.ProviderBinding = strings.Repeat("b", 64)
			case "horizon":
				// Time is immutable after admission, including to the runtime role.
				_, err = f.pool.Exec(f.ctx, "UPDATE app.announcement_outbox SET first_attempt_at=clock_timestamp()-interval '25 hours' WHERE event_id=$1", event)
				if err == nil {
					t.Fatal("admission horizon could be rewritten")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = s.DeliverChannel(f.ctx, *d, "email", sender); err == nil || len(sender.requests) != 0 {
				t.Fatal("stale authority reached provider")
			}
			if mode == "expired" && s.RetryDelivery(f.ctx, *d, time.Minute) == nil {
				t.Fatal("expired delivery changed retry")
			}
		})
	}
}

func TestDisposableAnnouncementDeliveryExpiredHorizon(t *testing.T) {
	f, s, event := announcementDeliveryFixture(t)
	sender := &announcementSender{}
	_, err := f.pool.Exec(f.ctx, `UPDATE app.announcement_outbox SET generation=1,provider_binding=$2,
 first_attempt_at=clock_timestamp()-interval '25 hours',lease_until=clock_timestamp()-interval '1 second'
 WHERE event_id=$1`, event, sender.Binding())
	if err != nil {
		t.Fatal(err)
	}
	if d, err := s.ClaimDelivery(f.ctx, sender.Binding()); err != nil || d != nil {
		t.Fatal("expired horizon reclaimed")
	}
	d := announcements.Delivery{EventID: event, AccountID: f.session.Account.ID, ProviderBinding: sender.Binding(), Generation: 1}
	if err := s.DeliverChannel(f.ctx, d, "email", sender); err == nil || len(sender.requests) != 0 {
		t.Fatal("expired horizon reached provider")
	}
}
