package live

import "time"

type LearningAccess struct {
	AccountID, BatchID, CourseID, OrderID, PaymentID, OperationID string
	PurchaseConfirmedAt, ExpiresAt, CheckedAt                     time.Time
	Authority                                                     Authority
}
