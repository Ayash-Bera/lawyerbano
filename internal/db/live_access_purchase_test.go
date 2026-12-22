package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/live"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/Ayash-Bera/lawyerbano/internal/scheduling"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestDisposableLiveAccessOwnerExpiryAfterPurchaseWait(t *testing.T) {
	for _, expire := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "owner_expired"}[expire], func(t *testing.T) {
			f := newFinanceBaseFixture(t)
			sa, instructor := f.actor(t, "super_admin"), f.actor(t, "instructor")
			if _, err := f.owner.Exec(f.ctx, "UPDATE app.recovery_barrier SET held=false"); err != nil {
				t.Fatal(err)
			}
			course := ""
			apply := func(change catalog.Change) string {
				t.Helper()
				change.OperationID, change.CourseID, change.Reason = uuid.NewString(), course, "Synthetic purchased access fixture"
				if course != "" {
					c, err := f.accounts.CatalogueCourse(f.ctx, sa, course, false)
					if err != nil {
						t.Fatal(err)
					}
					change.ExpectedRevision = c.Revision
				}
				if change.BatchID != "" {
					b, err := f.accounts.CatalogueBatch(f.ctx, sa, change.BatchID)
					if err != nil {
						t.Fatal(err)
					}
					change.ExpectedRevision = b.Revision
				}
				op, err := f.accounts.CatalogueChange(f.ctx, sa, change)
				if err != nil {
					t.Fatal(change.Kind, err)
				}
				return op.ResourceID
			}
			course = apply(catalog.Change{Kind: "course_create", Course: catalog.StaffCourse{Slug: "access-" + uuid.NewString(), Title: "Access course", Summary: "Local summary", Description: "Local description", ContentApprovalRef: "synthetic"}})
			start := time.Now().UTC().Truncate(time.Minute).Add(2 * time.Hour)
			until := start.Add(2 * time.Hour)
			batch := catalog.StaffBatch{Title: "Access batch", StartsAt: start, SalesOpenAt: start.Add(-3 * time.Hour), SalesCloseAt: start.Add(-time.Hour), ScheduleDisclosure: "Synthetic schedule", ScheduleApprovalRef: "synthetic"}
			f.request.BatchID = apply(catalog.Change{Kind: "batch_create", Batch: batch})
			f.request.PolicyVersionID = apply(catalog.Change{Kind: "policy_create", Policy: catalog.PolicyVersion{Terms: "Local test policy", ApprovalRef: "synthetic"}})
			f.request.PriceVersionID = apply(catalog.Change{Kind: "price_create", BatchID: f.request.BatchID, Price: catalog.PriceVersion{TotalPaise: 11800, Currency: "INR", TaxInclusive: true, TaxApprovalRef: "synthetic"}})
			apply(catalog.Change{Kind: "assignment_create", Assignment: catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: models.Scope{Kind: "course", ID: course}, StartsAt: start.Add(-3 * time.Hour), ExpiresAt: &until}})
			batch.PriceVersionID, batch.PolicyVersionID = &f.request.PriceVersionID, &f.request.PolicyVersionID
			apply(catalog.Change{Kind: "batch_edit", BatchID: f.request.BatchID, Batch: batch})
			apply(catalog.Change{Kind: "course_publication", Published: true})
			apply(catalog.Change{Kind: "batch_publication", BatchID: f.request.BatchID, Published: true})
			s := db.NewLiveStore(f.pool, f.accounts, f.store, f.liveJournal, db.LiveOptions{ProviderAccountID: "local-account"})
			ready := func(account, user string) string {
				id, key := uuid.NewString(), uuid.NewString()
				if _, err := s.ChangeHost(f.ctx, sa, key, id, scheduling.HostChange{AccountID: account, ProviderUserID: user, Label: "Local host", Enabled: true, Reason: "Synthetic access fixture"}); err != nil {
					t.Fatal(err)
				}
				yes, capacity := true, 80
				facts := live.HostFacts{UserID: user, AccountID: "local-account", Email: user + "@example.test", Active: true, Licensed: true, Capacity: &capacity, CloudRecording: &yes, AutomaticCloudRecording: &yes, ParticipantNotice: &yes, HostConfirmation: &yes, VoiceNotice: &yes, ObservedAt: time.Now().UTC()}
				if err := s.RecordHostFacts(f.ctx, key, facts); err != nil {
					t.Fatal(err)
				}
				if _, err := s.SetHostReadiness(f.ctx, sa, uuid.NewString(), id, scheduling.HostReadiness{ExpectedRevision: 1, PurchasedCapacity: 80, StorageAvailable: true, ObservedAt: time.Now().UTC(), ApprovalReference: "synthetic", Reason: "Synthetic storage evidence"}); err != nil {
					t.Fatal(err)
				}
				return id
			}
			host := ready(sa.Account.ID, "owner")
			ready(instructor.Account.ID, "instructor")
			change := scheduling.Change{OperationID: uuid.NewString(), Kind: "create", BatchID: f.request.BatchID, Reason: "Synthetic scheduling evidence", Proposal: scheduling.Proposal{Title: "Local class", StartsAt: start, EndsAt: start.Add(time.Hour), HostAccountID: host, InstructorID: instructor.Account.ID}}
			if _, err := s.ScheduleChange(f.ctx, sa, change); err != nil {
				t.Fatal(err)
			}
			work, won, err := s.ClaimScheduleDispatch(f.ctx, change.OperationID)
			if err != nil || !won {
				t.Fatal("dispatch", won, err)
			}
			no, approval, cloud := false, 1, "cloud"
			meeting := live.MeetingSnapshot{ID: "12345678901", UUID: "local-occurrence", OwnerID: work.ProviderOwnerID, Topic: work.Proposal.Title, Correlation: work.CorrelationID, Status: "waiting", Timezone: "UTC", Type: 2, StartsAt: start, DurationMinutes: 60, ObservedAt: time.Now().UTC(), Settings: live.MeetingSettings{UsePMI: &no, JoinBeforeHost: &no, ApprovalType: &approval, AutoRecording: &cloud, AlternativeHosts: []string{work.ProviderInstructorEmail}, RegistrantNotifications: &no, RegistrantConfirmation: &no, AlternativeHostNotifications: &no}}
			if err = s.RecordScheduleResult(f.ctx, change.OperationID, scheduling.Result{Outcome: "scheduled", Meeting: meeting, ObservedAt: meeting.ObservedAt}); err != nil {
				t.Fatal(err)
			}
			f.quotes, err = db.NewDefaultQuoteRepository(f.store, s)
			if err != nil {
				t.Fatal(err)
			}
			f.captured(t)
			if id, e := db.LiveAccessAccountForTest(f.ctx, s, f.session, change.OperationID); e != nil || id != f.session.Account.ID {
				t.Fatal("purchased positive", id, e)
			}
			boundary := time.Now().Add(2 * time.Second)
			if expire {
				if _, err = f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=$3 WHERE issuer=$1 AND subject=$2", sa.Key.Issuer, sa.Key.Subject, boundary.Add(-5*time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			locker, err := pgx.Connect(f.ctx, f.owner.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			defer locker.Close(f.ctx)
			tx, err := locker.Begin(f.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = tx.Exec(f.ctx, "SELECT order_id FROM app.purchase_enrollments WHERE student_id=$1 AND batch_id=$2 FOR UPDATE", f.session.Account.ID, f.request.BatchID); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(f.ctx)
			type result struct {
				id  string
				err error
			}
			done, joined := make(chan result, 1), false
			defer func() {
				cancel()
				_ = tx.Rollback(f.ctx)
				if !joined {
					<-done
				}
			}()
			go func() {
				id, e := db.LiveAccessAccountForTest(ctx, s, f.session, change.OperationID)
				done <- result{id, e}
			}()
			deadline := time.Now().Add(time.Second)
			for {
				var waiting bool
				if err = f.owner.QueryRow(f.ctx, "SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='transactionid' AND NOT granted AND $1=ANY(pg_blocking_pids(pid)))", locker.PgConn().PID()).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("access did not wait on enrollment")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if expire {
				for time.Now().Before(boundary.Add(20 * time.Millisecond)) {
					time.Sleep(10 * time.Millisecond)
				}
			}
			if err = tx.Commit(f.ctx); err != nil {
				t.Fatal(err)
			}
			got := <-done
			joined = true
			if expire {
				if got.err == nil || got.id != "" {
					t.Fatalf("stale owner admitted after purchase wait: %+v", got)
				}
			} else if got.err != nil || got.id != f.session.Account.ID {
				t.Fatalf("current authority denied: %+v", got)
			}
		})
	}
}
