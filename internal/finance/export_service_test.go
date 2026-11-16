package finance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/csvexport"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/google/uuid"
)

type exportServiceRepo struct {
	t        *testing.T
	ctx      context.Context
	work     ExportWork
	headers  []string
	rows     [][]csvexport.Cell
	calls    []string
	loads    int
	results  []ExportResult
	onLoad   func(int, *ExportWork) error
	onRows   func() error
	onRecord func(ExportResult) error
}

func (r *exportServiceRepo) called(ctx context.Context, name string) {
	r.t.Helper()
	if ctx != r.ctx {
		r.t.Fatal("caller context replaced", name)
	}
	r.calls = append(r.calls, name)
}

func (r *exportServiceRepo) LoadExportWork(ctx context.Context, id string) (ExportWork, error) {
	r.called(ctx, "load")
	if id != r.work.ID {
		r.t.Fatal("wrong lookup identity", id)
	}
	r.loads++
	w := r.work
	if r.onLoad != nil {
		if err := r.onLoad(r.loads, &w); err != nil {
			return ExportWork{}, err
		}
	}
	return w, nil
}

func (r *exportServiceRepo) ExportRows(ctx context.Context, w ExportWork) ([]string, [][]csvexport.Cell, error) {
	r.called(ctx, "rows")
	if w != r.work {
		r.t.Fatal("projection received different work")
	}
	if r.onRows != nil {
		if err := r.onRows(); err != nil {
			return r.headers, r.rows, err
		}
	}
	return r.headers, r.rows, nil
}

func (r *exportServiceRepo) RecordExportResult(ctx context.Context, id string, v ExportResult) error {
	r.called(ctx, "record")
	if id != r.work.ID || ValidateExportResult(id, v) != nil {
		r.t.Fatal("invalid recorded result", id, v)
	}
	if r.onRecord != nil {
		if err := r.onRecord(v); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.results = append(r.results, v)
	return nil
}

type exportServiceObjects struct {
	repo  *exportServiceRepo
	puts  int
	body  []byte
	onPut func(*Artifact) error
}

func (s *exportServiceObjects) Put(ctx context.Context, key string, body []byte) (Artifact, error) {
	s.repo.called(ctx, "put")
	s.puts++
	s.body = bytes.Clone(body)
	sum := sha256.Sum256(body)
	a := Artifact{ObjectKey: key, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}
	if s.onPut != nil {
		if err := s.onPut(&a); err != nil {
			return Artifact{}, err
		}
	}
	return a, nil
}

func (s *exportServiceObjects) Get(context.Context, Artifact) ([]byte, error) {
	s.repo.t.Fatal("unexpected object read")
	return nil, ErrArtifactUnavailable
}

func newExportServiceFixture(t *testing.T) (*exportServiceRepo, *exportServiceObjects, *ExportService) {
	t.Helper()
	in := ExportRequest{Dataset: "payments", Scope: ExportScope{Kind: "platform"}, From: "2026-01-01", To: "2026-01-02"}
	from, to, err := ValidateExportRequest(in)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	r := &exportServiceRepo{t: t, ctx: context.Background(), work: ExportWork{ID: id, OperationID: id, ActorID: uuid.NewString(), Request: in, From: from.UTC(), To: to.UTC(), CreatedAt: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)}, headers: []string{"description", "amount_paise"}, rows: [][]csvexport.Cell{{{Kind: csvexport.Text, Value: "=1+2"}, {Kind: csvexport.Integer, Value: "9007199254740993"}}}}
	s := &exportServiceObjects{repo: r}
	return r, s, NewExportService(r, s)
}

func TestExportServicePipeline(t *testing.T) {
	for _, empty := range []bool{false, true} {
		t.Run(fmt.Sprint(empty), func(t *testing.T) {
			r, objects, service := newExportServiceFixture(t)
			want := "description,amount_paise\n'=1+2,9007199254740993\n"
			if empty {
				r.rows = nil
				want = "description,amount_paise\n"
			}
			if err := service.Process(r.ctx, r.work.ID); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(r.calls, []string{"load", "rows", "load", "load", "put", "load", "record"}) || objects.puts != 1 || len(r.results) != 1 || string(objects.body) != want {
				t.Fatal(r.calls, objects.puts, r.results, string(objects.body))
			}
			a := r.results[0].Artifact
			sum := sha256.Sum256([]byte(want))
			if a == nil || a.ObjectKey != "finance/exports/"+r.work.ID+".csv" || a.Size != int64(len(want)) || a.SHA256 != hex.EncodeToString(sum[:]) || a.RowCount != len(r.rows) {
				t.Fatal(a)
			}
		})
	}
}

func TestExportServiceRejectsInvalidSetupAndWork(t *testing.T) {
	t.Run("dependencies", func(t *testing.T) {
		r, objects, _ := newExportServiceFixture(t)
		var missingRepo *exportServiceRepo
		var missingObjects *exportServiceObjects
		for _, s := range []*ExportService{nil, NewExportService(nil, objects), NewExportService(r, nil), NewExportService(missingRepo, objects), NewExportService(r, missingObjects)} {
			if err := s.Process(r.ctx, r.work.ID); !errors.Is(err, checkout.ErrUnavailable) {
				t.Fatal(err)
			}
		}
		if len(r.calls) != 0 {
			t.Fatal(r.calls)
		}
	})
	for _, id := range []string{"", "not-an-id", uuid.Nil.String(), "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"} {
		t.Run("id/"+id, func(t *testing.T) {
			r, _, s := newExportServiceFixture(t)
			if err := s.Process(r.ctx, id); !errors.Is(err, ErrValidation) || len(r.calls) != 0 {
				t.Fatal(r.calls, err)
			}
		})
	}
	changes := map[string]func(*ExportWork){
		"id":        func(w *ExportWork) { w.ID = uuid.NewString() },
		"operation": func(w *ExportWork) { w.OperationID = uuid.NewString() },
		"actor":     func(w *ExportWork) { w.ActorID = uuid.Nil.String() },
		"request":   func(w *ExportWork) { w.Request.To = "2026-03-01" },
		"from":      func(w *ExportWork) { w.From = w.From.Add(time.Second) },
		"to":        func(w *ExportWork) { w.To = w.To.Add(time.Second) },
		"created":   func(w *ExportWork) { w.CreatedAt = time.Time{} },
	}
	for name, change := range changes {
		t.Run("work/"+name, func(t *testing.T) {
			r, objects, s := newExportServiceFixture(t)
			r.onLoad = func(_ int, w *ExportWork) error { change(w); return nil }
			if err := s.Process(r.ctx, r.work.ID); !errors.Is(err, checkout.ErrRecovery) || objects.puts != 0 || len(r.results) != 0 || len(r.calls) != 1 {
				t.Fatal(r.calls, err)
			}
		})
	}
}

func TestExportServiceCurrentWorkChecks(t *testing.T) {
	changes := map[string]func(*ExportWork){
		"id":        func(w *ExportWork) { w.ID = uuid.NewString() },
		"operation": func(w *ExportWork) { w.OperationID = uuid.NewString() },
		"actor":     func(w *ExportWork) { w.ActorID = uuid.NewString() },
		"dataset":   func(w *ExportWork) { w.Request.Dataset = "refunds" },
		"scope":     func(w *ExportWork) { w.Request.Scope = ExportScope{Kind: "course", ID: uuid.NewString()} },
		"day":       func(w *ExportWork) { w.Request.To = "2026-01-03" },
		"from":      func(w *ExportWork) { w.From = w.From.Add(time.Second) },
		"to":        func(w *ExportWork) { w.To = w.To.Add(time.Second) },
		"created":   func(w *ExportWork) { w.CreatedAt = w.CreatedAt.Add(time.Second) },
	}
	for _, stage := range []int{2, 3, 4} {
		for name, change := range changes {
			t.Run(fmt.Sprint(stage)+"/"+name, func(t *testing.T) {
				r, objects, s := newExportServiceFixture(t)
				r.onLoad = func(n int, w *ExportWork) error {
					if n == stage {
						change(w)
					}
					return nil
				}
				if err := s.Process(r.ctx, r.work.ID); !errors.Is(err, checkout.ErrConflict) || len(r.results) != 0 {
					t.Fatal(r.calls, err)
				}
				wantPuts := 0
				if stage == 4 {
					wantPuts = 1
				}
				if objects.puts != wantPuts {
					t.Fatal(objects.puts)
				}
			})
		}
	}
}

func TestExportServiceCancellation(t *testing.T) {
	for _, stage := range []string{"early", "load1", "rows", "load2", "load3", "put", "load4", "record"} {
		t.Run(stage, func(t *testing.T) {
			r, objects, s := newExportServiceFixture(t)
			ctx, cancel := context.WithCancel(context.WithValue(context.Background(), struct{}{}, "caller"))
			defer cancel()
			r.ctx = ctx
			if stage == "early" {
				cancel()
			}
			r.onLoad = func(n int, _ *ExportWork) error {
				if stage == fmt.Sprint("load", n) {
					cancel()
				}
				return nil
			}
			r.onRows = func() error {
				if stage == "rows" {
					cancel()
				}
				return nil
			}
			objects.onPut = func(*Artifact) error {
				if stage == "put" {
					cancel()
				}
				return nil
			}
			r.onRecord = func(ExportResult) error {
				if stage == "record" {
					cancel()
				}
				return ctx.Err()
			}
			if err := s.Process(ctx, r.work.ID); err != context.Canceled || len(r.results) != 0 || objects.puts > 1 {
				t.Fatal(r.calls, r.results, err)
			}
			if stage == "early" && len(r.calls) != 0 {
				t.Fatal(r.calls)
			}
			for _, call := range r.calls {
				if stage != "record" && call == "record" {
					t.Fatal("recorded after cancellation", r.calls)
				}
			}
		})
	}
}

func TestExportServiceCSVFailuresDiscardOutput(t *testing.T) {
	cases := []struct {
		name, code string
		change     func(*exportServiceRepo)
	}{
		{"headers", "source_unavailable", func(r *exportServiceRepo) { r.headers = nil }},
		{"partial_shape", "source_unavailable", func(r *exportServiceRepo) {
			r.rows = append(r.rows, []csvexport.Cell{{Kind: csvexport.Text, Value: "private"}})
		}},
		{"integer", "source_unavailable", func(r *exportServiceRepo) { r.rows[0][1].Value = "+01" }},
		{"utf8", "source_unavailable", func(r *exportServiceRepo) { r.rows[0][0].Value = string([]byte{0xff}) }},
		{"kind", "source_unavailable", func(r *exportServiceRepo) { r.rows[0][0].Kind = "formula" }},
		{"headers_limit", "export_limit", func(r *exportServiceRepo) { r.headers = make([]string, 33) }},
		{"columns_limit", "export_limit", func(r *exportServiceRepo) { r.rows[0] = make([]csvexport.Cell, 33) }},
		{"cell_limit", "export_limit", func(r *exportServiceRepo) { r.rows[0][0].Value = strings.Repeat("a", 16385) }},
		{"rows_limit", "export_limit", func(r *exportServiceRepo) { r.rows = make([][]csvexport.Cell, ExportMaxRows+1) }},
		{"raw_limit", "export_limit", func(r *exportServiceRepo) {
			r.headers = []string{"h"}
			r.rows = make([][]csvexport.Cell, 1024)
			cell := csvexport.Cell{Kind: csvexport.Text, Value: strings.Repeat("a", 16384)}
			for i := range r.rows {
				r.rows[i] = []csvexport.Cell{cell}
			}
		}},
		{"encoded_limit", "export_limit", func(r *exportServiceRepo) {
			r.headers = []string{"h"}
			r.rows = make([][]csvexport.Cell, 512)
			cell := csvexport.Cell{Kind: csvexport.Text, Value: strings.Repeat("\"", 16384)}
			for i := range r.rows {
				r.rows[i] = []csvexport.Cell{cell}
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, objects, s := newExportServiceFixture(t)
			tc.change(r)
			if err := s.Process(r.ctx, r.work.ID); err != nil || objects.puts != 0 || objects.body != nil || len(r.results) != 1 || r.results[0] != (ExportResult{ErrorCode: tc.code}) {
				t.Fatal(r.calls, r.results, objects.puts, err)
			}
		})
	}
}

func TestExportServiceStorageFailureAndDescriptor(t *testing.T) {
	for _, change := range []string{"error", "conflict", "key", "hash", "size"} {
		t.Run(change, func(t *testing.T) {
			r, objects, s := newExportServiceFixture(t)
			objects.onPut = func(a *Artifact) error {
				switch change {
				case "error":
					return errors.New("private storage diagnostic")
				case "conflict":
					return fmt.Errorf("private key: %w", ErrArtifactConflict)
				case "key":
					a.ObjectKey += "-wrong"
				case "hash":
					a.SHA256 = strings.Repeat("a", 64)
				case "size":
					a.Size++
				}
				return nil
			}
			if err := s.Process(r.ctx, r.work.ID); err != nil || objects.puts != 1 || len(r.results) != 1 || r.results[0] != (ExportResult{ErrorCode: "storage_unavailable"}) {
				t.Fatal(r.calls, r.results, err)
			}
		})
	}
}

func TestExportServiceStorageInterruptionPreservesAttempt(t *testing.T) {
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, checkout.ErrRecovery, checkout.ErrConflict, checkout.ErrPending, identity.ErrForbidden, identity.ErrSecurityUnavailable, identity.ErrRecoveryUnavailable} {
		for _, joined := range []bool{false, true} {
			t.Run(cause.Error()+fmt.Sprint(joined), func(t *testing.T) {
				r, objects, service := newExportServiceFixture(t)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				r.ctx = ctx
				objects.onPut = func(*Artifact) error {
					if joined {
						return errors.Join(ErrArtifactUnavailable, errors.New("private storage diagnostic"), cause)
					}
					return fmt.Errorf("private storage diagnostic: %w", cause)
				}
				err := service.Process(ctx, r.work.ID)
				if ctx.Err() != nil || err != cause || objects.puts != 1 || len(r.results) != 0 {
					t.Fatal(ctx.Err(), err, objects.puts, r.results)
				}
				if !reflect.DeepEqual(r.calls, []string{"load", "rows", "load", "load", "put"}) {
					t.Fatal(r.calls)
				}
			})
		}
	}
}

func TestExportServiceFailureRequiresCurrentWork(t *testing.T) {
	for _, source := range []string{"rows", "csv", "storage"} {
		for _, lost := range []bool{false, true} {
			t.Run(source+fmt.Sprint(lost), func(t *testing.T) {
				r, objects, s := newExportServiceFixture(t)
				failLoad := 2
				switch source {
				case "rows":
					r.onRows = func() error { return errors.New("private source diagnostic") }
				case "csv":
					r.rows[0][1].Value = "not-integer"
					failLoad = 3
				case "storage":
					objects.onPut = func(*Artifact) error { return errors.New("private storage diagnostic") }
					failLoad = 4
				}
				r.onLoad = func(n int, w *ExportWork) error {
					if n == failLoad {
						if lost {
							return fmt.Errorf("private authority diagnostic: %w", identity.ErrForbidden)
						}
						w.CreatedAt = w.CreatedAt.Add(time.Second)
					}
					return nil
				}
				want := checkout.ErrConflict
				if lost {
					want = identity.ErrForbidden
				}
				if err := s.Process(r.ctx, r.work.ID); err != want || len(r.results) != 0 {
					t.Fatal(r.calls, err)
				}
			})
		}
	}
}

func TestExportServiceSafeRepositoryErrors(t *testing.T) {
	for _, stage := range []string{"load", "reload", "rows", "record"} {
		for _, known := range []bool{false, true} {
			t.Run(stage+fmt.Sprint(known), func(t *testing.T) {
				r, objects, s := newExportServiceFixture(t)
				cause := errors.New("private source diagnostic")
				want := checkout.ErrUnavailable
				if known {
					cause = fmt.Errorf("private context: %w", identity.ErrForbidden)
					want = identity.ErrForbidden
				}
				switch stage {
				case "load":
					r.onLoad = func(int, *ExportWork) error { return cause }
				case "reload":
					r.onLoad = func(n int, _ *ExportWork) error {
						if n == 2 {
							return cause
						}
						return nil
					}
				case "rows":
					r.onRows = func() error { return cause }
				case "record":
					r.onRecord = func(ExportResult) error { return cause }
				}
				err := s.Process(r.ctx, r.work.ID)
				if stage == "rows" && !known {
					if err != nil || len(r.results) != 1 || r.results[0] != (ExportResult{ErrorCode: "source_unavailable"}) {
						t.Fatal(r.results, err)
					}
				} else if err != want || len(r.results) != 0 {
					t.Fatal(r.calls, r.results, err)
				}
				if objects.puts > 1 || strings.Count(strings.Join(r.calls, ","), "record") > 1 {
					t.Fatal("automatic retry", r.calls)
				}
			})
		}
	}
}

func TestExportServiceProjectionSentinels(t *testing.T) {
	for _, cause := range []error{csvexport.ErrLimit, context.Canceled, context.DeadlineExceeded, checkout.ErrRecovery, checkout.ErrConflict, identity.ErrForbidden, identity.ErrSecurityUnavailable, identity.ErrRecoveryUnavailable} {
		t.Run(cause.Error(), func(t *testing.T) {
			r, objects, service := newExportServiceFixture(t)
			r.onRows = func() error { return fmt.Errorf("private projection context: %w", cause) }
			err := service.Process(r.ctx, r.work.ID)
			if cause == csvexport.ErrLimit {
				if err != nil || len(r.results) != 1 || r.results[0] != (ExportResult{ErrorCode: "export_limit"}) {
					t.Fatal(r.results, err)
				}
			} else if err != cause || len(r.results) != 0 {
				t.Fatal(r.results, err)
			}
			if objects.puts != 0 {
				t.Fatal(objects.puts)
			}
		})
	}
}

func TestExportServiceAuthorityLostBeforeWrite(t *testing.T) {
	for _, stage := range []int{2, 3, 4} {
		t.Run(fmt.Sprint(stage), func(t *testing.T) {
			r, objects, service := newExportServiceFixture(t)
			r.onLoad = func(n int, _ *ExportWork) error {
				if n == stage {
					return fmt.Errorf("private authority context: %w", identity.ErrForbidden)
				}
				return nil
			}
			if err := service.Process(r.ctx, r.work.ID); err != identity.ErrForbidden || len(r.results) != 0 {
				t.Fatal(r.results, err)
			}
			wantPuts := 0
			if stage == 4 {
				wantPuts = 1
			}
			if objects.puts != wantPuts {
				t.Fatal(objects.puts)
			}
		})
	}
}

func TestExportServiceInclusiveLimits(t *testing.T) {
	for _, field := range []bool{false, true} {
		t.Run(fmt.Sprint(field), func(t *testing.T) {
			r, objects, service := newExportServiceFixture(t)
			if field {
				r.headers = []string{"h"}
				r.rows = [][]csvexport.Cell{{{Kind: csvexport.Text, Value: strings.Repeat("a", 16384)}}}
			} else {
				r.headers = make([]string, 32)
				row := make([]csvexport.Cell, 32)
				for i := range row {
					row[i] = csvexport.Cell{Kind: csvexport.Integer, Value: "0"}
					r.headers[i] = "h"
				}
				r.rows = make([][]csvexport.Cell, ExportMaxRows)
				for i := range r.rows {
					r.rows[i] = row
				}
			}
			if err := service.Process(r.ctx, r.work.ID); err != nil || objects.puts != 1 || len(r.results) != 1 || r.results[0].Artifact == nil || r.results[0].Artifact.RowCount != len(r.rows) {
				t.Fatal(r.results, err)
			}
		})
	}
}

func TestExportServiceContextValidation(t *testing.T) {
	r, _, service := newExportServiceFixture(t)
	if err := service.Process(nil, r.work.ID); err != ErrValidation {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := service.Process(ctx, r.work.ID); err != context.DeadlineExceeded || len(r.calls) != 0 {
		t.Fatal(r.calls, err)
	}
}
