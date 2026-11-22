package jobs

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAttachmentDeliveryContracts(t *testing.T) {
	const key = "e82a51ca-0aa6-48ad-80ba-d80b2a058635"
	for _, kind := range []string{"attachment_finalize", "attachment_scan"} {
		t.Run(kind, func(t *testing.T) {
			message, err := Decode(91, []byte(`{"kind":"`+kind+`","operation_key":"`+key+`"}`))
			if err != nil || message.ID != 91 || message.Kind != kind || message.OperationKey != key {
				t.Fatal("supported attachment delivery lost its binding", message, err)
			}
		})
	}
	for _, raw := range []string{
		`{"kind":"attachment_cleanup","operation_key":"` + key + `"}`,
		`{"kind":"attachment_finalize","operation_key":"` + key + `","generation":1}`,
		`{"kind":"attachment_scan","operation_key":"` + key + `","read_count":1}`,
		`{"kind":"attachment_scan","operation_key":"` + key + `"} {}`,
		`{"kind":"attachment_scan","operation_key":"` + key + `"} null`,
		`{"kind":"attachment_finalize","kind":"attachment_scan","operation_key":"` + key + `"}`,
		`{"Kind":"attachment_scan","operation_key":"` + key + `"}`,
		`{"kind":"attachment_scan","operation_key":"` + key + `","operation_key":"` + key + `"}`,
		`{"kind":"attachment_scan","operation_key":"00000000-0000-0000-0000-000000000000"}`,
	} {
		message, err := Decode(91, []byte(raw))
		if !errors.Is(err, ErrInvalidContract) || message.ID != 91 {
			t.Fatal("unsupported attachment contract admitted", raw, message, err)
		}
	}
}

func TestDedicatedProductQueueContracts(t *testing.T) {
	const key = "e82a51ca-0aa6-48ad-80ba-d80b2a058635"
	for _, kind := range []string{"notification_project", "live_media_ingest"} {
		t.Run(kind, func(t *testing.T) {
			msg, err := Decode(81, []byte(`{"kind":"`+kind+`","operation_key":"`+key+`"}`))
			if err != nil || msg.ID != 81 || msg.Kind != kind || msg.OperationKey != key {
				t.Fatal("dedicated queue contract refused", msg, err)
			}
			for _, operation := range []string{"", "local", "00000000-0000-0000-0000-000000000000", "E82A51CA-0AA6-48AD-80BA-D80B2A058635"} {
				if _, err := Decode(81, []byte(`{"kind":"`+kind+`","operation_key":"`+operation+`"}`)); !errors.Is(err, ErrInvalidContract) {
					t.Fatal("noncanonical operation admitted", operation, err)
				}
			}
			if _, err := Decode(81, []byte(`{"kind":"`+kind+`","operation_key":"`+key+`","generation":1}`)); !errors.Is(err, ErrInvalidContract) {
				t.Fatal("payload supplied trusted generation", err)
			}
		})
	}
}

type exhaustedProductQueue struct {
	message  Message
	cancel   context.CancelFunc
	archived bool
	failure  string
}

func (q *exhaustedProductQueue) Next(context.Context) (*Message, error) { return &q.message, nil }
func (q *exhaustedProductQueue) Archive(_ context.Context, msg Message) error {
	q.archived = msg == q.message
	q.cancel()
	return nil
}
func (q *exhaustedProductQueue) Fail(_ context.Context, msg Message, code string, terminal bool) error {
	if msg == q.message && terminal {
		q.failure = code
	}
	q.cancel()
	return nil
}

func TestWorkerRoutesExhaustedScanToDurableResolution(t *testing.T) {
	for _, kind := range []string{"attachment_scan", "attachment_finalize", "live_media_prepare"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			q := &exhaustedProductQueue{message: Message{ID: 71, ReadCount: MaxDeliveries + 1, Kind: kind, OperationKey: "e82a51ca-0aa6-48ad-80ba-d80b2a058635"}, cancel: cancel}
			called := false
			err := (Worker{Queue: q, PollInterval: time.Millisecond, Handle: func(_ context.Context, msg Message) error {
				called = msg == q.message
				return nil
			}}).Run(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if kind == "attachment_scan" {
				if !called || !q.archived || q.failure != "" {
					t.Fatal("scan terminal resolution bypassed", called, q.archived, q.failure)
				}
			} else if called || q.archived || q.failure != "retry_exhausted" {
				t.Fatal("legacy or unknown-effect attempt limit changed", called, q.archived, q.failure)
			}
		})
	}
}

func TestJobEnvelopeRejectsTrailingAndAmbiguousFields(t *testing.T) {
	for _, raw := range []string{
		`{"kind":"prune_rate_windows","operation_key":"local"} {}`,
		`{"kind":"prune_rate_windows","operation_key":"local"} null`,
		`{"kind":"prune_rate_windows","operation_key":"local","kind":"prune_rate_windows"}`,
		`{"Kind":"prune_rate_windows","operation_key":"local"}`,
	} {
		message, err := Decode(17, []byte(raw))
		if !errors.Is(err, ErrInvalidContract) || message.ID != 17 {
			t.Fatal("ambiguous job envelope admitted", raw, message, err)
		}
	}
}
