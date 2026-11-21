package db

import (
	"bytes"
	"slices"
	"sync"
	"testing"
)

func (f discoveryFixture) damage(t *testing.T, table, statement string, args ...any) {
	t.Helper()
	tx, err := f.owner.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(f.ctx)
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" DISABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, statement, args...); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(f.ctx, "ALTER TABLE app."+table+" ENABLE TRIGGER USER"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDisposableRecordingDiscoveryAliasConsumption(t *testing.T) {
	for _, mode := range []string{"missing", "damaged", "rebound"} {
		for _, phase := range []string{"unplanned", "confirmed"} {
			t.Run(mode+"/"+phase, func(t *testing.T) {
				f := newDiscoveryFixture(t)
				if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
					t.Fatal(err)
				}
				d := f.retained(t, 1)
				var other discoveryRequest
				if mode == "rebound" {
					f.recording(t, []string{"file-a", "file-b", "file-c"}, "new set")
					if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
						t.Fatal(err)
					}
					other = f.retained(t, 2)
				}
				_, delivery := f.next(t)
				if phase == "confirmed" {
					if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
						t.Fatal(err)
					}
				}
				switch mode {
				case "missing":
					f.damage(t, "media_discovery_receipts", "DELETE FROM app.media_discovery_receipts WHERE receipt_id=$1", f.receipt)
				case "damaged":
					f.damage(t, "media_discovery_receipts", "UPDATE app.media_discovery_receipts SET event_body=convert_to('{}','UTF8'),event_sha256=sha256(convert_to('{}','UTF8')) WHERE receipt_id=$1", f.receipt)
				case "rebound":
					f.damage(t, "media_discovery_receipts", "UPDATE app.media_discovery_receipts SET request_id=$1 WHERE receipt_id=$2", other.ID, f.receipt)
				}
				if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err == nil {
					t.Error("replay accepted or replaced invalid retained alias")
				}
				if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err == nil {
					t.Error("planning accepted invalid primary alias")
				}
				if _, err := f.media.LoadWork(f.ctx, d.Request.Work.TaskID); err == nil {
					t.Error("work usable without valid primary alias")
				}
				got := f.retained(t, 1)
				if got.ID != d.ID || !bytes.Equal(got.Request.Raw, d.Request.Raw) {
					t.Fatal("refusal replaced retained request")
				}
			})
		}
	}
}

func TestDisposableRecordingDiscoveryAcknowledgementTamper(t *testing.T) {
	for _, action := range []string{"complete", "archive"} {
		for _, phase := range []string{"after-prepare", "during-proof"} {
			for _, mode := range []string{"manifest", "snapshot", "original-snapshot"} {
				t.Run(action+"/"+phase+"/"+mode, func(t *testing.T) {
					f := newDiscoveryFixture(t)
					if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
						t.Fatal(err)
					}
					d := f.retained(t, 1)
					msg, delivery := f.next(t)
					if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
						t.Fatal(err)
					}
					if action == "archive" {
						if err := f.store.CompleteLiveDelivery(delivery); err != nil {
							t.Fatal(err)
						}
					}
					damaged := false
					tamper := func() {
						switch mode {
						case "manifest":
							f.damage(t, "media_discovery_requests", "UPDATE app.media_discovery_requests SET file_ids=ARRAY['foreign'] WHERE id=$1", d.ID)
						case "snapshot":
							f.damage(t, "media_discovery_requests", "UPDATE app.media_discovery_requests SET snapshot_body=convert_to('{}','UTF8'),snapshot_sha256=sha256(convert_to('{}','UTF8')) WHERE id=$1", d.ID)
						case "original-snapshot":
							f.damage(t, "class_revisions", "UPDATE app.class_revisions SET body=convert_to('{}','UTF8') WHERE class_id=$1 AND revision=1", f.class)
						}
						damaged = true
					}
					if phase == "during-proof" {
						var once sync.Once
						journal := f.store.payments.journal.(*liveTestJournal)
						journal.verify = func() { once.Do(tamper) }
					} else {
						tamper()
					}
					var err error
					if action == "complete" {
						err = f.store.CompleteLiveDelivery(delivery)
					} else {
						err = f.queue().Archive(f.ctx, msg)
					}
					if !damaged || err == nil {
						t.Error("invalid retained request acknowledged", damaged, err)
					}
					var queued, completed bool
					if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1),EXISTS(SELECT 1 FROM app.live_delivery_attempts WHERE message_id=$1 AND completed_at IS NOT NULL)", msg.ID).Scan(&queued, &completed); err != nil || !queued || action == "complete" && completed {
						t.Error("invalid discovery acknowledgement retained", queued, completed, err)
					}
				})
			}
		}
	}
}

func TestDisposableRecordingDiscoveryAliasSemanticReplay(t *testing.T) {
	f := newDiscoveryFixture(t)
	alias := f.recording(t, []string{"file-a", "file-b"}, "same set")
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	first := f.retained(t, 1)
	if alias == first.Event.Event.ReceiptID {
		alias = f.receipt
	}
	f.recording(t, []string{"file-a", "file-b", "file-c"}, "new set")
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal(err)
	}
	second := f.retained(t, 2)
	f.damage(t, "media_discovery_receipts", "UPDATE app.media_discovery_receipts SET request_id=$1 WHERE receipt_id=$2", second.ID, alias)
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err == nil {
		t.Fatal("replay accepted foreign file set with both primary aliases intact")
	}
	for i, expected := range []discoveryRequest{first, second} {
		got := f.retained(t, i+1)
		if got.ID != expected.ID || !bytes.Equal(got.Request.Raw, expected.Request.Raw) {
			t.Fatal("alias refusal replaced immutable request")
		}
	}
}

func TestDisposableRecordingDiscoveryAcknowledgementLease(t *testing.T) {
	for _, action := range []string{"complete", "archive"} {
		for _, mode := range []string{"read-count", "expired"} {
			t.Run(action+"/"+mode, func(t *testing.T) {
				f := newDiscoveryFixture(t)
				if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
					t.Fatal(err)
				}
				msg, delivery := f.next(t)
				if err := f.media.PrepareRecordingDiscovery(delivery, f.class); err != nil {
					t.Fatal(err)
				}
				if action == "archive" {
					if err := f.store.CompleteLiveDelivery(delivery); err != nil {
						t.Fatal(err)
					}
				}
				var once sync.Once
				changed := false
				f.store.payments.journal.(*liveTestJournal).verify = func() {
					once.Do(func() {
						query := "UPDATE pgmq.q_lawyerbano_jobs SET read_ct=read_ct+1 WHERE msg_id=$1"
						if mode == "expired" {
							query = "UPDATE pgmq.q_lawyerbano_jobs SET vt=clock_timestamp()-interval '1 second' WHERE msg_id=$1"
						}
						if _, err := f.owner.Exec(f.ctx, query, msg.ID); err != nil {
							t.Fatal(err)
						}
						changed = true
					})
				}
				var err error
				if action == "complete" {
					err = f.store.CompleteLiveDelivery(delivery)
				} else {
					err = f.queue().Archive(f.ctx, msg)
				}
				if !changed || err == nil {
					t.Fatal("stale delivery acknowledged after proof wait", changed, err)
				}
				var queued, completed bool
				if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pgmq.q_lawyerbano_jobs WHERE msg_id=$1),EXISTS(SELECT 1 FROM app.live_delivery_attempts WHERE message_id=$1 AND completed_at IS NOT NULL)", msg.ID).Scan(&queued, &completed); err != nil || !queued || action == "complete" && completed {
					t.Fatal("stale delivery changed acknowledgement", queued, completed, err)
				}
			})
		}
	}
}

func TestDisposableRecordingDiscoveryOpaqueFileOrdering(t *testing.T) {
	files := []string{"a", "B", "_part", "-part", "Z.part"}
	f := newDiscoveryFixtureAfter(t, nil, files...)
	var provider, locale string
	if err := f.owner.QueryRow(f.ctx, "SELECT datlocprovider::text,coalesce(datlocale,datcollate) FROM pg_database WHERE datname=current_database()").Scan(&provider, &locale); err != nil {
		t.Fatal(err)
	}
	var databaseOrder []string
	if err := f.owner.QueryRow(f.ctx, "SELECT array_agg(value ORDER BY value) FROM unnest($1::text[]) AS file(value)", files).Scan(&databaseOrder); err != nil {
		t.Fatal(err)
	}
	expected := slices.Clone(files)
	slices.Sort(expected)
	t.Log("database collation", provider, locale, "byte ordering differs", !slices.Equal(databaseOrder, expected))
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal("opaque file manifest", err)
	}
	d := f.retained(t, 1)
	slices.Reverse(files)
	f.recording(t, files, "reordered duplicate")
	if err := f.media.EnqueueRecordingDiscovery(f.ctx, 10); err != nil {
		t.Fatal("reordered duplicate manifest", err)
	}
	var requests, aliases, schedules int
	if err := f.owner.QueryRow(f.ctx, "SELECT (SELECT count(*) FROM app.media_discovery_requests),(SELECT count(*) FROM app.media_discovery_receipts),(SELECT count(*) FROM app.live_job_schedules WHERE kind='live_media_prepare')").Scan(&requests, &aliases, &schedules); err != nil || requests != 1 || aliases != 2 || schedules != 1 {
		t.Fatal("opaque file manifests did not coalesce", requests, aliases, schedules, err)
	}
	got := f.retained(t, 1)
	if !slices.Equal(got.Semantic.Files, expected) || got.ID != d.ID || !bytes.Equal(got.Request.Raw, d.Request.Raw) {
		t.Fatal("reordered manifest changed immutable work")
	}
}
