package db

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/models"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type certificateStaffTrace struct {
	actors, after  int
	until          time.Time
	armed, reached bool
}
type certificateStaffTraceKey struct{}

func (tr *certificateStaffTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if tr.armed && strings.Contains(d.SQL, "s.access_expires_at>clock_timestamp()") {
		tr.actors++
	}
	return context.WithValue(ctx, certificateStaffTraceKey{}, tr.armed && tr.actors >= tr.after && strings.Contains(d.SQL, "FROM app.instructor_assignments i JOIN"))
}
func (tr *certificateStaffTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	matched, _ := ctx.Value(certificateStaffTraceKey{}).(bool)
	if !matched || !tr.armed {
		return
	}
	tr.armed, tr.reached = false, true
	timer := time.NewTimer(time.Until(tr.until.Add(20 * time.Millisecond)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
	}
}

func TestDisposableCertificateStaffCombinedExpiry(t *testing.T) {
	for _, method := range []string{"review", "batches", "progress", "history"} {
		for _, cutoff := range []string{"access", "absolute", "idle", "security", "assignment"} {
			t.Run(method+"/"+cutoff, func(t *testing.T) {
				f := newCertificateLifecycleFixture(t)
				issued := f.issue(t)
				instructor := scheduleSession(t, f.scheduleFixture, "instructor")
				assign := func(end time.Time) {
					t.Helper()
					course, err := f.store.accounts.CatalogueCourse(f.ctx, f.session, f.course, false)
					if err != nil {
						t.Fatal(err)
					}
					_, err = f.store.accounts.CatalogueChange(f.ctx, f.session, catalog.Change{OperationID: uuid.NewString(), Kind: "assignment_create", CourseID: f.course, ExpectedRevision: course.Revision, Reason: "TEST ONLY combined expiry", Assignment: catalog.InstructorAssignment{AccountID: instructor.Account.ID, Scope: models.Scope{Kind: "batch", ID: f.batch}, StartsAt: time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond), ExpiresAt: &end}})
					if err != nil {
						t.Fatal(err)
					}
				}
				until := time.Now().Add(2 * time.Second).UTC().Truncate(time.Microsecond)
				assignmentUntil := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
				if cutoff == "assignment" {
					assignmentUntil = until
				}
				assign(assignmentUntil)
				read := func() (int, error) {
					switch method {
					case "review":
						v, e := f.cert.Review(f.ctx, instructor, f.batch, certificates.Query{Limit: 20})
						return len(v.Certificates.Items), e
					case "batches":
						v, e := f.cert.Batches(f.ctx, instructor, certificates.Query{Limit: 20})
						return len(v.Items), e
					case "progress":
						v, e := f.cert.Progress(f.ctx, instructor, f.batch, certificates.Query{Limit: 20})
						return len(v.Items), e
					default:
						v, e := f.cert.History(f.ctx, instructor, f.batch, issued.FamilyID, certificates.Query{Limit: 20})
						return len(v.Items), e
					}
				}
				if count, err := read(); err != nil || count == 0 {
					t.Fatal("unexpired positive", count, err)
				}
				if cutoff != "assignment" {
					until = time.Now().Add(2 * time.Second).UTC().Truncate(time.Microsecond)
				}
				var err error
				if cutoff == "security" {
					_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=$3 WHERE issuer=$1 AND subject=$2", instructor.Key.Issuer, instructor.Key.Subject, until.Add(-5*time.Minute))
				} else if cutoff != "assignment" {
					column := map[string]string{"access": "access_expires_at", "absolute": "absolute_expires_at", "idle": "idle_expires_at"}[cutoff]
					_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET "+column+"=$2 WHERE id=$1", instructor.ID, until)
				}
				if err != nil {
					t.Fatal(err)
				}
				tr := &certificateStaffTrace{after: 3, until: until, armed: true}
				if method == "review" {
					tr.after = 2
				}
				config := f.cert.pool.Config()
				config.ConnConfig.Tracer = tr
				pool, err := pgxpool.NewWithConfig(f.ctx, config)
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()
				f.cert.pool = pool
				count, readErr := read()
				if !tr.reached {
					t.Fatal("final scope wait not reached", tr.actors, readErr)
				}
				if readErr == nil || count != 0 {
					t.Fatal("expired staff read exposed data", count, readErr)
				}
				if cutoff == "security" {
					_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_security SET checked_at=clock_timestamp() WHERE issuer=$1 AND subject=$2", instructor.Key.Issuer, instructor.Key.Subject)
				} else if cutoff == "assignment" {
					assign(time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond))
				} else {
					column := map[string]string{"access": "access_expires_at", "absolute": "absolute_expires_at", "idle": "idle_expires_at"}[cutoff]
					_, err = f.owner.Exec(f.ctx, "UPDATE app.identity_sessions SET "+column+"=clock_timestamp()+interval '1 hour' WHERE id=$1", instructor.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
				if count, err = read(); err != nil || count == 0 {
					t.Fatal("restored positive", count, err)
				}
			})
		}
	}
}
