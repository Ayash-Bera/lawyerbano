package announcements

import (
	"context"
	"errors"
	"time"
)

const DeliveryTimeout = 20 * time.Second
const DeliveryLease = 30 * time.Second
const DeliveryHorizon = 24 * time.Hour

var ErrDelivery = errors.New("announcement delivery deferred")

type Delivery struct {
	EventID, AccountID, ProviderBinding string
	Generation                          int64
}

type SendRequest struct {
	Channel, AccountID, IdempotencyKey string
	Notice                             Notice
}

type Sender interface {
	Binding() string
	Send(context.Context, SendRequest) (string, error)
}

type DeliveryRepository interface {
	ClaimDelivery(context.Context, string) (*Delivery, error)
	DeliverChannel(context.Context, Delivery, string, Sender) error
	RetryDelivery(context.Context, Delivery, time.Duration) error
}

type RetryError struct{ After time.Duration }

func (e *RetryError) Error() string { return ErrDelivery.Error() }
func (e *RetryError) Unwrap() error { return ErrDelivery }

type Worker struct {
	Repository DeliveryRepository
	Sender     Sender
}

func (w *Worker) Cycle(ctx context.Context) error {
	if w == nil || w.Sender == nil {
		return nil
	}
	if w.Repository == nil {
		return ErrDelivery
	}
	ctx, cancel := context.WithTimeout(ctx, DeliveryTimeout)
	defer cancel()
	d, err := w.Repository.ClaimDelivery(ctx, w.Sender.Binding())
	if err != nil || d == nil {
		return err
	}
	for _, channel := range []string{"email", "push"} {
		if err = w.Repository.DeliverChannel(ctx, *d, channel, w.Sender); err != nil {
			delay := time.Minute * time.Duration(d.Generation)
			var retry *RetryError
			if errors.As(err, &retry) && retry.After > delay {
				delay = retry.After
			}
			if delay > DeliveryHorizon {
				delay = DeliveryHorizon
			}
			if retryErr := w.Repository.RetryDelivery(ctx, *d, delay); retryErr != nil {
				return ErrDelivery
			}
			return ErrDelivery
		}
	}
	return nil
}
