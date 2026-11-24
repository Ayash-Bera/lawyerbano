package media

import (
	"context"
	"time"
)

// Implementations reload the confirmed original result and complete readback chain
// in the caller's current transaction. A caller-supplied SourceObject is never proof.
type SourceVerifiedReader interface {
	ReadVerifiedSource(context.Context, SourceVerificationReference) (VerifiedSourceProof, error)
}

type VerifiedSourceProof struct {
	Reference                            SourceVerificationReference
	Write                                SourceWriteReceipt
	Object                               SourceObject
	ReadbackBytes                        int64
	ReadbackSHA256, ReadbackResultSHA256 string
	RecoveryEpoch, HoldRevision          uint64
	Confirmed, Held                      bool
	CheckedAt                            time.Time
}

func validSourceReference(v SourceVerificationReference) bool {
	return canonicalID(v.TaskID) && canonicalID(v.ResultOperationID) && hexString(v.ResultSHA256, 64) &&
		canonicalID(v.WriteOperationID) && hexString(v.WriteReceiptSHA256, 64)
}

func validateVerifiedSource(p VerifiedSourceProof, ref SourceVerificationReference, object SourceObject, epoch, hold uint64, earliest, now time.Time) error {
	if !p.Confirmed || p.Held || !validSourceReference(ref) || p.Reference != ref || p.Object != object ||
		!revision(epoch) || !revision(hold) || p.RecoveryEpoch != epoch || p.HoldRevision != hold ||
		!validSourceWrite(p.Write, now) || !verifiedSource(object, now) || p.Write.Receipt != object.Receipt ||
		p.Write.Intent.DispatchID != ref.WriteOperationID || p.ReadbackBytes != object.Receipt.Size ||
		p.ReadbackSHA256 != object.SHA256 || p.ReadbackResultSHA256 != ref.ResultSHA256 ||
		!timestamp(p.CheckedAt) || p.CheckedAt.Before(earliest) || p.CheckedAt.After(now) {
		return ErrRecovery
	}
	hash, err := digest(p.Write)
	if err != nil || hash != ref.WriteReceiptSHA256 {
		return ErrRecovery
	}
	return nil
}
