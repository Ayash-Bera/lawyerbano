package db

import (
	"context"
	"crypto/sha256"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/notifications"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type notificationBindingTx struct {
	pgx.Tx
	t     *testing.T
	work  notificationWork
	err   error
	reads int
	lock  bool
}

func (tx *notificationBindingTx) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	tx.t.Helper()
	tx.reads++
	if !strings.Contains(query, "w.publication_event_id") || !strings.Contains(query, "FROM app.notification_work w JOIN app.notification_sources") || len(args) != 1 {
		tx.t.Fatal("unexpected lookup", query, args)
	}
	if strings.HasSuffix(query, " FOR UPDATE OF w") != tx.lock {
		tx.t.Fatal("work lock changed")
	}
	return notificationBindingRow{work: tx.work, err: tx.err}
}

type notificationBindingRow struct {
	work notificationWork
	err  error
}

func (row notificationBindingRow) Scan(dest ...any) error {
	if row.err != nil {
		return row.err
	}
	w := row.work
	values := []any{w.ID, w.Account, w.State, w.Reason, w.Generation, w.Failures, w.Holds, w.CreatedAt, w.ConsentEpoch, w.PreferenceRevision, w.OptedIn, w.PublicationEventID,
		w.Source.ID, w.Source.Kind, w.Source.EventID, w.Source.OperationID, w.Source.ResourceID, w.Source.Category, w.Source.Revision, w.Source.Hash, w.Source.At}
	if len(dest) != len(values) {
		return errors.New("unexpected notification row shape")
	}
	for i, value := range values {
		reflect.ValueOf(dest[i]).Elem().Set(reflect.ValueOf(value))
	}
	return nil
}

func notificationBindingFixture(kind notifications.SourceKind, category notifications.Category) notificationWork {
	at := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	w := notificationWork{
		Account: "20000000-0000-4000-8000-000000000001", State: "pending", CreatedAt: at,
		ConsentEpoch: 2, PreferenceRevision: 3, OptedIn: true,
		Source: notificationSource{Kind: kind, Category: category, Revision: 1, At: at,
			ResourceID: "20000000-0000-4000-8000-000000000002", EventID: "20000000-0000-4000-8000-000000000003"},
	}
	if kind == notifications.PurchaseEffect {
		w.Source.OperationID = "20000000-0000-4000-8000-000000000004"
		w.Source.EventID = uuid.NewSHA1(uuid.NameSpaceOID, []byte("purchase:"+w.Source.ResourceID+":purchase_notification")).String()
	}
	w.Source.ID = uuid.NewSHA1(uuid.NameSpaceOID, []byte("notification-source:v1:"+string(kind)+":"+w.Source.EventID)).String()
	w.ID, _ = notifications.Identity(kind, w.Source.EventID, w.Account)
	if kind == notifications.AnnouncementPublication {
		publication := w.Source.EventID
		w.PublicationEventID = &publication
	}
	hash := sha256.Sum256([]byte("original notification source fixture"))
	w.Source.Hash = hash[:]
	return w
}

func TestNotificationDispatchBindingOriginalReplay(t *testing.T) {
	cases := []struct {
		kind     notifications.SourceKind
		category notifications.Category
		state    string
		reason   string
	}{
		{notifications.PurchaseEffect, notifications.Operational, "pending", ""},
		{notifications.PurchaseEffect, notifications.Operational, "in_app_stored", ""},
		{notifications.AnnouncementPublication, notifications.Operational, "in_app_stored", ""},
		{notifications.AnnouncementPublication, notifications.Promotional, "in_app_stored", ""},
		{notifications.AnnouncementPublication, notifications.Promotional, "suppressed", "opted_out"},
		{notifications.AnnouncementPublication, notifications.Promotional, "suppressed", "consent_epoch"},
		{notifications.AnnouncementPublication, notifications.Promotional, "suppressed", "frequency_cap"},
		{notifications.AnnouncementPublication, "unclassified", "held", "unclassified"},
		{notifications.PurchaseEffect, notifications.Operational, "held", "source_unavailable"},
		{notifications.PurchaseEffect, notifications.Operational, "held", "recipient_unavailable"},
		{notifications.PurchaseEffect, notifications.Operational, "held", "recovery"},
		{notifications.PurchaseEffect, notifications.Operational, "held", "binding_mismatch"},
		{notifications.PurchaseEffect, notifications.Operational, "held", "technical_failure"},
		{notifications.PurchaseEffect, notifications.Operational, "failed_unresolved", "retry_exhausted"},
		{notifications.AnnouncementPublication, "unclassified", "failed_unresolved", "hold_exhausted"},
		{notifications.PurchaseEffect, notifications.Operational, "failed_unresolved", "invalid_contract"},
	}
	for _, tc := range cases {
		t.Run(string(tc.kind)+"/"+string(tc.category)+"/"+tc.state+"/"+tc.reason, func(t *testing.T) {
			original := notificationBindingFixture(tc.kind, tc.category)
			original.State, original.Reason = tc.state, tc.reason
			if tc.state != "pending" {
				original.Generation = 1
			}
			tx := &notificationBindingTx{t: t, work: original}
			for attempt := range 3 {
				tx.lock = attempt%2 == 0
				got, err := notificationWorkAt(context.Background(), tx, original.ID, tx.lock)
				if err != nil || !reflect.DeepEqual(got, original) || !reflect.DeepEqual(tx.work, original) {
					t.Fatal("original changed across replay", got, err)
				}
			}
			if tx.reads != 3 {
				t.Fatal("replay skipped a fresh lookup", tx.reads)
			}
		})
	}
}

func TestNotificationDispatchBindingFailureRestore(t *testing.T) {
	cases := []struct {
		name   string
		change func(*notificationWork)
	}{
		{"work_identity", func(w *notificationWork) { w.ID = w.Source.ResourceID }},
		{"recipient", func(w *notificationWork) { w.Account = w.Source.ResourceID }},
		{"event", func(w *notificationWork) { w.Source.EventID = w.Source.ResourceID }},
		{"source_identity", func(w *notificationWork) { w.Source.ID = w.Source.ResourceID }},
		{"source_kind", func(w *notificationWork) { w.Source.Kind = "unknown" }},
		{"resource", func(w *notificationWork) { w.Source.ResourceID = "" }},
		{"hash", func(w *notificationWork) { w.Source.Hash = nil }},
		{"source_revision", func(w *notificationWork) { w.Source.Revision = 0 }},
		{"source_time", func(w *notificationWork) { w.Source.At = time.Time{} }},
		{"work_time", func(w *notificationWork) { w.CreatedAt = time.Time{} }},
		{"consent_epoch", func(w *notificationWork) { w.ConsentEpoch = 0 }},
		{"preference_revision", func(w *notificationWork) { w.PreferenceRevision = 0 }},
		{"unsafe_preference_revision", func(w *notificationWork) { w.PreferenceRevision = 1 << 53 }},
		{"generation", func(w *notificationWork) { w.Generation = -1 }},
		{"failures", func(w *notificationWork) { w.Failures = 6 }},
		{"holds", func(w *notificationWork) { w.Holds = 25 }},
		{"category", func(w *notificationWork) { w.Source.Category = "critical" }},
		{"foreign_operation", func(w *notificationWork) { w.Source.OperationID = w.Source.ResourceID }},
		{"unknown_state", func(w *notificationWork) { w.State = "delivered" }},
		{"pending_reason", func(w *notificationWork) { w.Reason = "opted_out" }},
		{"missing_schedule", func(w *notificationWork) { w.State = "in_app_stored" }},
		{"unclassified_stored", func(w *notificationWork) {
			w.State, w.Generation, w.Source.Category = "in_app_stored", 1, "unclassified"
		}},
		{"stored_reason", func(w *notificationWork) { w.State, w.Generation, w.Reason = "in_app_stored", 1, "opted_out" }},
		{"operational_suppression", func(w *notificationWork) { w.State, w.Generation, w.Reason = "suppressed", 1, "opted_out" }},
		{"false_unclassified", func(w *notificationWork) { w.State, w.Generation, w.Reason = "held", 1, "unclassified" }},
		{"unclassified_terminal", func(w *notificationWork) { w.State, w.Generation, w.Reason = "failed_unresolved", 1, "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			original := notificationBindingFixture(notifications.AnnouncementPublication, notifications.Operational)
			tx := &notificationBindingTx{t: t, work: original}
			tc.change(&tx.work)
			got, err := notificationWorkAt(context.Background(), tx, original.ID, false)
			if !errors.Is(err, notifications.ErrUnavailable) || !reflect.DeepEqual(got, notificationWork{}) {
				t.Fatal("substituted work escaped loader", got, err)
			}
			tx.work = original
			for range 2 {
				got, err = notificationWorkAt(context.Background(), tx, original.ID, false)
				if err != nil || !reflect.DeepEqual(got, original) {
					t.Fatal("original restore or replay refused", got, err)
				}
			}
		})
	}
}

func TestNotificationDispatchBindingPurchaseOriginal(t *testing.T) {
	for _, change := range []func(*notificationWork){
		func(w *notificationWork) { w.Source.OperationID = "" },
		func(w *notificationWork) { w.Source.Category = notifications.Promotional },
		func(w *notificationWork) { w.Source.Revision = 2 },
		func(w *notificationWork) { w.Source.ResourceID = w.Account },
	} {
		original := notificationBindingFixture(notifications.PurchaseEffect, notifications.Operational)
		tx := &notificationBindingTx{t: t, work: original}
		change(&tx.work)
		if _, err := notificationWorkAt(context.Background(), tx, original.ID, false); !errors.Is(err, notifications.ErrUnavailable) {
			t.Fatal("changed purchase original accepted", err)
		}
	}
}

func TestNotificationDispatchBindingPublicationRef(t *testing.T) {
	announcement := notificationBindingFixture(notifications.AnnouncementPublication, notifications.Operational)
	cross := "20000000-0000-4000-8000-000000000099"
	if cross == announcement.Source.EventID || cross == announcement.Account {
		t.Fatal("cross-event fixture collided")
	}
	tx := &notificationBindingTx{t: t, work: announcement}
	tx.work.PublicationEventID = &cross
	if tx.work.Account != announcement.Account || tx.work.Source.EventID != announcement.Source.EventID || tx.work.ID != announcement.ID {
		t.Fatal("same-recipient cross-event fixture drifted")
	}
	got, err := notificationWorkAt(context.Background(), tx, announcement.ID, false)
	if !errors.Is(err, notifications.ErrUnavailable) || !reflect.DeepEqual(got, notificationWork{}) {
		t.Fatal("same-recipient cross-event accepted", got, err)
	}
	tx.work = announcement
	tx.work.PublicationEventID = nil
	got, err = notificationWorkAt(context.Background(), tx, announcement.ID, false)
	if !errors.Is(err, notifications.ErrUnavailable) || !reflect.DeepEqual(got, notificationWork{}) {
		t.Fatal("null announcement publication accepted", got, err)
	}
	purchase := notificationBindingFixture(notifications.PurchaseEffect, notifications.Operational)
	if purchase.PublicationEventID != nil {
		t.Fatal("purchase fixture publication was not null")
	}
	tx.work = purchase
	published := purchase.Source.EventID
	tx.work.PublicationEventID = &published
	got, err = notificationWorkAt(context.Background(), tx, purchase.ID, false)
	if !errors.Is(err, notifications.ErrUnavailable) || !reflect.DeepEqual(got, notificationWork{}) {
		t.Fatal("purchase publication accepted", got, err)
	}
	for _, original := range []notificationWork{announcement, purchase} {
		tx.work = original
		for range 2 {
			got, err = notificationWorkAt(context.Background(), tx, original.ID, false)
			if err != nil || !reflect.DeepEqual(got, original) {
				t.Fatal("exact publication restore refused", got, err)
			}
		}
	}
}

func TestNotificationDispatchBindingLookupFailure(t *testing.T) {
	for _, failure := range []error{pgx.ErrNoRows, context.Canceled, context.DeadlineExceeded, errors.New("fixture store unavailable")} {
		original := notificationBindingFixture(notifications.PurchaseEffect, notifications.Operational)
		tx := &notificationBindingTx{t: t, work: original, err: failure}
		want := failure
		if errors.Is(failure, pgx.ErrNoRows) {
			want = notifications.ErrNotFound
		}
		got, err := notificationWorkAt(context.Background(), tx, original.ID, false)
		if !errors.Is(err, want) || !reflect.DeepEqual(got, notificationWork{}) {
			t.Fatal("lookup failure returned work", got, err)
		}
		tx.err = nil
		if _, err = notificationWorkAt(context.Background(), tx, original.ID, false); err != nil {
			t.Fatal("restored store refused", err)
		}
	}
}
