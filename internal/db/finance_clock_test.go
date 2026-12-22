package db

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// PaymentObservationTestClock controls observation decisions only, not authority or expiry clocks.
type PaymentObservationTestClock struct {
	mu      sync.Mutex
	store   *PaymentStore
	current *paymentObservationClock
	closed  bool
}

func NewPaymentObservationClockForTest(t testing.TB, store *PaymentStore) *PaymentObservationTestClock {
	t.Helper()
	if store == nil || store.observationClock == nil {
		t.Fatal("payment clock requires a constructed store")
	}
	c := &PaymentObservationTestClock{store: store, current: &paymentObservationClock{at: time.Now().UTC().Truncate(time.Microsecond)}}
	if !store.observationClock.CompareAndSwap(nil, c.current) {
		t.Fatal("payment observation clock already installed")
	}
	t.Cleanup(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		store.observationClock.CompareAndSwap(c.current, nil)
		c.closed = true
	})
	return c
}

func (c *PaymentObservationTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current.at
}

func (c *PaymentObservationTestClock) AdvanceTo(at time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errors.New("payment observation clock is closed")
	}
	if at.Before(c.current.at) {
		return errors.New("payment observation clock cannot move backward")
	}
	c.current = &paymentObservationClock{at: at.UTC().Truncate(time.Microsecond)}
	c.store.observationClock.Store(c.current)
	return nil
}

type paymentClockRow struct {
	at  time.Time
	err error
}

func (r paymentClockRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*time.Time) = r.at
	return nil
}

type paymentClockTx struct {
	pgx.Tx
	row   paymentClockRow
	calls int
}

func (tx *paymentClockTx) QueryRow(_ context.Context, query string, args ...any) pgx.Row {
	tx.calls++
	if query != "SELECT clock_timestamp()" || len(args) != 0 {
		return paymentClockRow{err: errors.New("unexpected clock query")}
	}
	return tx.row
}

func TestPaymentObservationClockDefaults(t *testing.T) {
	s := NewPaymentStore(nil, nil, nil, PaymentOptions{})
	c := s.observationClock.Load()
	if c != nil {
		t.Fatal("default store has controlled time")
	}
	before := time.Now()
	now := c.now()
	if now.Before(before) || now.After(time.Now()) {
		t.Fatal("default offer time is not current wall time")
	}
	tx := &paymentClockTx{row: paymentClockRow{at: before.Add(time.Hour)}}
	for i := 0; i < 2; i++ {
		tx.row.at = tx.row.at.Add(time.Second)
		got, err := c.decisionTime(context.Background(), tx)
		if err != nil || !got.Equal(tx.row.at) || got.Location() != time.UTC {
			t.Fatal("default decision did not use fresh database time", got, err)
		}
	}
	if tx.calls != 2 {
		t.Fatal("database time was cached", tx.calls)
	}
	tx.row.err = context.Canceled
	if _, err := c.decisionTime(context.Background(), tx); !errors.Is(err, context.Canceled) {
		t.Fatal("database failure hidden", err)
	}
}

func TestPaymentObservationClockSnapshotAndCleanup(t *testing.T) {
	s := NewPaymentStore(nil, nil, nil, PaymentOptions{})
	other := NewPaymentStore(nil, nil, nil, PaymentOptions{})
	var handle *PaymentObservationTestClock
	var snapshot *paymentObservationClock
	t.Run("controlled", func(t *testing.T) {
		handle = NewPaymentObservationClockForTest(t, s)
		snapshot = s.observationClock.Load()
		initial := handle.Now()
		if !snapshot.now().Equal(initial) || other.observationClock.Load() != nil {
			t.Fatal("clock is not scoped to its store")
		}
		if err := handle.AdvanceTo(initial.Add(-time.Microsecond)); err == nil || !handle.Now().Equal(initial) {
			t.Fatal("clock moved backward", err)
		}
		advanced := initial.Add(25 * time.Hour)
		if err := handle.AdvanceTo(advanced); err != nil {
			t.Fatal(err)
		}
		if !s.observationClock.Load().now().Equal(advanced) || !snapshot.now().Equal(initial) {
			t.Fatal("advance changed an existing observation snapshot")
		}
		tx := &paymentClockTx{row: paymentClockRow{at: time.Now()}}
		for _, c := range []*paymentObservationClock{snapshot, s.observationClock.Load()} {
			got, err := c.decisionTime(context.Background(), tx)
			if err != nil || !got.Equal(c.now()) {
				t.Fatal("offer and decision clocks disagree", got, err)
			}
		}
		if tx.calls != 2 {
			t.Fatal("controlled clock skipped database reads", tx.calls)
		}
		tx.row.err = context.Canceled
		if _, err := snapshot.decisionTime(context.Background(), tx); !errors.Is(err, context.Canceled) {
			t.Fatal("controlled clock hid database failure", err)
		}
	})
	if s.observationClock.Load() != nil {
		t.Fatal("cleanup did not restore default time")
	}
	if err := handle.AdvanceTo(handle.Now().Add(time.Hour)); err == nil || s.observationClock.Load() != nil {
		t.Fatal("closed clock reinstalled itself", err)
	}
	if !snapshot.now().Equal(handle.Now().Add(-25 * time.Hour)) {
		t.Fatal("cleanup changed an in-flight snapshot")
	}
	t.Run("replacement", func(t *testing.T) {
		NewPaymentObservationClockForTest(t, s)
		if err := handle.AdvanceTo(handle.Now().Add(time.Hour)); err == nil {
			t.Fatal("old handle changed replacement clock")
		}
	})
}

func TestPaymentObservationClockConcurrentAdvance(t *testing.T) {
	s := NewPaymentStore(nil, nil, nil, PaymentOptions{})
	c := NewPaymentObservationClockForTest(t, s)
	initial := c.Now()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 1000; j++ {
				snapshot := s.observationClock.Load()
				tx := &paymentClockTx{row: paymentClockRow{at: time.Now()}}
				got, err := snapshot.decisionTime(context.Background(), tx)
				if err != nil || !got.Equal(snapshot.now()) || got.Before(initial) || got.After(initial.Add(time.Second)) {
					t.Error("inconsistent observation clock snapshot", got, err)
					return
				}
				c.Now()
			}
		}()
	}
	for i := 1; i <= 1000; i++ {
		if err := c.AdvanceTo(initial.Add(time.Duration(i) * time.Millisecond)); err != nil {
			t.Error(err)
			break
		}
	}
	wg.Wait()
}
