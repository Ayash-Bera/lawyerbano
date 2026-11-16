package db

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/Ayash-Bera/lawyerbano/internal/catalog"
	"github.com/Ayash-Bera/lawyerbano/internal/leads"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct {
	pool *pgxpool.Pool
	key  []byte
}

func NewStore(pool *pgxpool.Pool, key []byte) *Store {
	return &Store{pool: pool, key: append([]byte(nil), key...)}
}

func (s *Store) List(ctx context.Context, q catalog.Query) (catalog.Page, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (catalog.Page, error) {
		if q.Limit < 1 || q.Limit > 100 {
			return catalog.Page{}, errors.New("invalid catalogue limit")
		}
		rows, err := tx.Query(ctx, `SELECT id,slug,title,summary,description,image_url FROM app.public_courses WHERE slug>$1 AND ($2='' OR position(lower($2) in lower(title||' '||summary))>0) ORDER BY slug LIMIT $3`, q.After, q.Search, q.Limit+1)
		if err != nil {
			return catalog.Page{}, fmt.Errorf("list courses: %w", err)
		}
		courses, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (catalog.Course, error) {
			var c catalog.Course
			err := row.Scan(&c.ID, &c.Slug, &c.Title, &c.Summary, &c.Description, &c.ImageURL)
			c.Batches = []catalog.Batch{}
			return c, err
		})
		if err != nil {
			return catalog.Page{}, fmt.Errorf("read courses: %w", err)
		}
		page := catalog.Page{Courses: courses}
		if len(courses) > q.Limit {
			page.Courses = courses[:q.Limit]
			cursor := catalog.EncodeCursor(page.Courses[q.Limit-1].Slug)
			page.NextCursor = &cursor
		}
		if page.Courses == nil {
			page.Courses = []catalog.Course{}
		}
		if err := s.batches(ctx, tx, page.Courses); err != nil {
			return catalog.Page{}, err
		}
		return page, nil
	})
}

func (s *Store) Find(ctx context.Context, slug string) (catalog.Course, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (catalog.Course, error) {
		var c catalog.Course
		err := tx.QueryRow(ctx, "SELECT id,slug,title,summary,description,image_url FROM app.public_courses WHERE slug=$1", slug).Scan(&c.ID, &c.Slug, &c.Title, &c.Summary, &c.Description, &c.ImageURL)
		if errors.Is(err, pgx.ErrNoRows) {
			return c, catalog.ErrNotFound
		}
		if err != nil {
			return c, fmt.Errorf("find course: %w", err)
		}
		courses := []catalog.Course{c}
		if err := s.batches(ctx, tx, courses); err != nil {
			return c, err
		}
		return courses[0], nil
	})
}

func (s *Store) FindBatch(ctx context.Context, id string) (catalog.BatchOffer, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (catalog.BatchOffer, error) {
		var c catalog.Course
		err := tx.QueryRow(ctx, `SELECT c.id,c.slug,c.title FROM app.public_courses c JOIN app.public_batches b ON b.course_id=c.id WHERE b.id=$1`, id).Scan(&c.ID, &c.Slug, &c.Title)
		if errors.Is(err, pgx.ErrNoRows) {
			return catalog.BatchOffer{}, catalog.ErrNotFound
		}
		if err != nil {
			return catalog.BatchOffer{}, fmt.Errorf("find batch offer: %w", err)
		}
		courses := []catalog.Course{c}
		if err := s.batches(ctx, tx, courses); err != nil {
			return catalog.BatchOffer{}, err
		}
		for _, b := range courses[0].Batches {
			if b.ID == id {
				return catalog.BatchOffer{Course: catalog.CourseSummary{ID: c.ID, Slug: c.Slug, Title: c.Title}, Batch: b}, nil
			}
		}
		return catalog.BatchOffer{}, catalog.ErrNotFound
	})
}

func (s *Store) batches(ctx context.Context, tx pgx.Tx, courses []catalog.Course) error {
	if len(courses) == 0 {
		return nil
	}
	ids := make([]string, len(courses))
	index := map[string]int{}
	for i := range courses {
		ids[i] = courses[i].ID
		index[ids[i]] = i
		courses[i].Batches = []catalog.Batch{}
	}
	rows, err := tx.Query(ctx, `SELECT id,course_id,title,starts_at,ends_at,sales_close_at,price_paise,currency,tax_inclusive,access_years,instructor_names,price_version_id,policy_version_id,refund_terms,schedule_disclosure FROM app.public_batches WHERE course_id=ANY($1::uuid[]) ORDER BY starts_at,id`, ids)
	if err != nil {
		return fmt.Errorf("list batches: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var b catalog.Batch
		var courseID string
		if err := rows.Scan(&b.ID, &courseID, &b.Title, &b.StartsAt, &b.EndsAt, &b.SalesCloseAt, &b.PricePaise, &b.Currency, &b.TaxInclusive, &b.AccessYears, &b.InstructorNames, &b.PriceVersionID, &b.PolicyVersionID, &b.RefundTerms, &b.ScheduleDisclosure); err != nil {
			return fmt.Errorf("read batch: %w", err)
		}
		b.Timezone = "Asia/Kolkata"
		b.ClassAttendancePercent = catalog.ClassAttendancePercent
		b.CertificateClassesPercent = catalog.CertificateClassesPercent
		i := index[courseID]
		courses[i].Batches = append(courses[i].Batches, b)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate batches: %w", err)
	}
	return nil
}

func (s *Store) Create(ctx context.Context, in leads.Input, ip string) (leads.Receipt, error) {
	return withTx(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (receipt leads.Receipt, result error) {
		var courseID *string
		if in.CourseSlug != "" {
			var id string
			err := tx.QueryRow(ctx, "SELECT id FROM app.public_courses WHERE slug=$1", in.CourseSlug).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				return receipt, leads.ErrCourseUnavailable
			}
			if err != nil {
				return receipt, fmt.Errorf("validate callback course: %w", err)
			}
			courseID = &id
		}
		for _, limit := range []struct {
			kind, value string
			max         int
		}{{"ip", ip, 12}, {"phone", in.Phone, 3}} {
			mac := hmac.New(sha256.New, s.key)
			_, _ = mac.Write([]byte(limit.kind + ":" + limit.value))
			var hits int
			err := tx.QueryRow(ctx, `INSERT INTO app.rate_windows(key_hash,window_start,hits) VALUES($1,date_trunc('hour',now()),1) ON CONFLICT(key_hash,window_start) DO UPDATE SET hits=app.rate_windows.hits+1 RETURNING hits`, mac.Sum(nil)).Scan(&hits)
			if err != nil {
				return receipt, fmt.Errorf("limit callback intake: %w", err)
			}
			if hits > limit.max {
				return receipt, leads.ErrRateLimited
			}
		}
		receipt = leads.Receipt{ID: uuid.NewString(), Status: "received"}
		_, err := tx.Exec(ctx, "INSERT INTO app.callback_requests(id,name,phone,email,message,course_id) VALUES($1,$2,$3,$4,$5,$6)", receipt.ID, in.Name, in.Phone, in.Email, in.Message, courseID)
		if err != nil {
			return receipt, fmt.Errorf("persist callback: %w", err)
		}
		return receipt, nil
	})
}
