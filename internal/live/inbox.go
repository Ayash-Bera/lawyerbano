package live

import "time"

type WebhookReceipt struct {
	ID, AccountID, Event             string
	EventAt, SignatureAt, ReceivedAt time.Time
	Digest                           [32]byte
	Raw                              []byte `json:"-"`
}
