package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/checkout"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/finance"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
)

const workerRequest = "00000000-0000-4000-8000-000000000001"
const workerDocument = "00000000-0000-4000-8000-000000000002"

type workerContextKey struct{}
type taskStore struct {
	task        db.FinanceTask
	calls       []string
	completeErr error
}

func (s *taskStore) BeginPaymentDelivery(ctx context.Context, msg jobs.Message) (context.Context, error) {
	s.calls = append(s.calls, "claim")
	return context.WithValue(ctx, workerContextKey{}, msg.ID), nil
}
func (s *taskStore) FinanceTask(ctx context.Context, msg jobs.Message) (db.FinanceTask, error) {
	s.calls = append(s.calls, "task")
	return s.task, nil
}
func (s *taskStore) CompletePaymentDelivery(ctx context.Context) error {
	s.calls = append(s.calls, "complete")
	return s.completeErr
}

func TestFinanceWorkerBoundDelivery(t *testing.T) {
	for _, kind := range []string{"finance_report", "document_render", "export_csv"} {
		for _, done := range []bool{false, true} {
			t.Run(kind+"/"+map[bool]string{false: "pending", true: "done"}[done], func(t *testing.T) {
				id := workerRequest
				if kind == "document_render" {
					id = workerDocument
				}
				s := &taskStore{task: db.FinanceTask{ID: id, RequestID: workerRequest, Done: done}}
				processed := 0
				process := func(ctx context.Context, target string) error {
					processed++
					deadline, ok := ctx.Deadline()
					if !ok || time.Until(deadline) > 60*time.Second || ctx.Value(workerContextKey{}) != int64(7) || target != id {
						t.Fatal("lost execution boundary")
					}
					s.calls = append(s.calls, "process")
					return nil
				}
				h := financeJobHandler{store: s, reports: true, assets: true, report: process, export: process, document: func(ctx context.Context, id, request string) error {
					if request != workerRequest {
						t.Fatal(request)
					}
					return process(ctx, id)
				}}
				if err := h.Handle(context.Background(), jobs.Message{ID: 7, ReadCount: 1, Kind: kind, OperationKey: workerRequest}); err != nil {
					t.Fatal(err)
				}
				want := 1
				if done {
					want = 0
				}
				if processed != want || s.calls[0] != "claim" || s.calls[len(s.calls)-1] != "complete" {
					t.Fatal(processed, s.calls)
				}
			})
		}
	}
}

func TestFinanceWorkerFailureDoesNotComplete(t *testing.T) {
	for _, mode := range []string{"disabled", "process", "stale", "binding", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			s := &taskStore{task: db.FinanceTask{ID: workerRequest, RequestID: workerRequest}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			h := financeJobHandler{store: s, reports: mode != "disabled", report: func(context.Context, string) error {
				calls++
				if mode == "canceled" {
					cancel()
					return nil
				}
				return checkout.ErrRecovery
			}}
			if mode == "stale" {
				s.task.Done = true
				s.completeErr = db.ErrStaleAttempt
			}
			if mode == "binding" {
				s.task.RequestID = workerDocument
			}
			err := h.Handle(ctx, jobs.Message{ID: 7, ReadCount: 1, Kind: "finance_report", OperationKey: workerRequest})
			if err == nil {
				t.Fatal("failed task accepted")
			}
			if mode == "disabled" && (!errors.Is(err, payments.ErrProviderDisabled) || len(s.calls) != 0) {
				t.Fatal(err, s.calls)
			}
			if mode == "binding" && calls != 0 {
				t.Fatal("foreign generation executed")
			}
			if mode == "stale" && !errors.Is(err, db.ErrStaleAttempt) {
				t.Fatal(err)
			}
			if mode == "process" || mode == "canceled" {
				for _, call := range s.calls {
					if call == "complete" {
						t.Fatal("failed task completed")
					}
				}
			}
		})
	}
}

type documentTaskRepo struct {
	finance.DocumentRepository
	work   finance.DocumentWork
	writes int
}

func (s *documentTaskRepo) LoadDocumentWork(context.Context, string) (finance.DocumentWork, error) {
	return s.work, nil
}
func (s *documentTaskRepo) RecordDocumentResult(context.Context, string, string, finance.DocumentResult) error {
	s.writes++
	return nil
}
func TestDocumentDeliveryRejectsReplacementRequest(t *testing.T) {
	s := &documentTaskRepo{work: finance.DocumentWork{ID: workerDocument, OperationID: workerDocument}}
	r := documentTaskRepository{DocumentRepository: s, id: workerDocument, request: workerRequest}
	if _, err := r.LoadDocumentWork(context.Background(), workerDocument); !errors.Is(err, checkout.ErrConflict) {
		t.Fatal(err)
	}
	if err := r.RecordDocumentResult(context.Background(), workerDocument, workerDocument, finance.DocumentResult{}); !errors.Is(err, checkout.ErrConflict) || s.writes != 0 {
		t.Fatal(err, s.writes)
	}
	s.work.OperationID = workerRequest
	if _, err := r.LoadDocumentWork(context.Background(), workerDocument); err != nil {
		t.Fatal(err)
	}
}
