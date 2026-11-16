package finance

import (
	"github.com/Ayash-Bera/lawyerbano/internal/payments"
	"time"
)

type RefundDispatch struct {
	RefundID, OrderID, ApprovalOperationID, MerchantContext, ClaimToken string
	ApprovalRevision                                                    uint64
	ExpiresAt                                                           time.Time
	Request                                                             payments.RefundRequest
	Payload                                                             []byte
}
