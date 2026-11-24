package media

import (
	"math/big"
	"strings"
	"time"
)

const EncodingCapacityPolicy = "stream-duration-milliseconds-v1"

// Facts require an authenticated observation and a same-transaction reservation scan.
type EncodingCapacity struct {
	Version                                           int
	Policy, AccountID, Environment, ObservationSHA256 string
	StorageLimitMillis, StorageUsedMillis             int64
	EncodingLimitSlots, EncodingUsedSlots             int64
	ObservedAt                                        time.Time
}

type EncodingReservation struct {
	StorageMillis, EncodingSlots int64
}

func NormalizeEncodingMinutes(limit, used string) (limitMillis, usedMillis int64, err error) {
	maximum, e := encodingDecimal(limit)
	consumed, e2 := encodingDecimal(used)
	if e != nil || e2 != nil || maximum.Sign() <= 0 {
		return 0, 0, ErrValidation
	}
	maximum.Mul(maximum, big.NewRat(60000, 1))
	consumed.Mul(consumed, big.NewRat(60000, 1))
	limitInteger := new(big.Int).Quo(maximum.Num(), maximum.Denom())
	usedInteger, remainder := new(big.Int), new(big.Int)
	usedInteger.QuoRem(consumed.Num(), consumed.Denom(), remainder)
	if remainder.Sign() != 0 {
		usedInteger.Add(usedInteger, big.NewInt(1))
	}
	if !limitInteger.IsInt64() || !usedInteger.IsInt64() || limitInteger.Sign() <= 0 {
		return 0, 0, ErrValidation
	}
	return limitInteger.Int64(), usedInteger.Int64(), nil
}

func CheckEncodingCapacity(c EncodingCapacity, account, environment string, reserved, required EncodingReservation, now time.Time) error {
	if c.Version != 1 || c.Policy != EncodingCapacityPolicy || !identifier(account, 256) || !identifier(environment, 64) || c.AccountID != account || c.Environment != environment ||
		!hexString(c.ObservationSHA256, 64) || !timestamp(now) || !observedBy(c.ObservedAt, now) || now.Sub(c.ObservedAt) > 30*time.Second ||
		c.StorageLimitMillis <= 0 || c.StorageUsedMillis < 0 || c.EncodingLimitSlots <= 0 || c.EncodingUsedSlots < 0 || reserved.StorageMillis < 0 || reserved.EncodingSlots < 0 ||
		required.StorageMillis <= 0 || required.StorageMillis > MaximumRecordingDuration.Milliseconds() || required.EncodingSlots != 1 {
		return ErrValidation
	}
	if !encodingFits(c.StorageLimitMillis, c.StorageUsedMillis, reserved.StorageMillis, required.StorageMillis) || !encodingFits(c.EncodingLimitSlots, c.EncodingUsedSlots, reserved.EncodingSlots, required.EncodingSlots) {
		return ErrCapacity
	}
	return nil
}

func encodingFits(limit, used, reserved, required int64) bool {
	return used <= limit && reserved <= limit-used && required <= limit-used-reserved
}

func encodingDecimal(s string) (*big.Rat, error) {
	if len(s) == 0 || len(s) > 32 || strings.Count(s, ".") > 1 || s[0] == '.' || s[len(s)-1] == '.' {
		return nil, ErrValidation
	}
	for _, r := range s {
		if r != '.' && (r < '0' || r > '9') {
			return nil, ErrValidation
		}
	}
	n, ok := new(big.Rat).SetString(s)
	if !ok || n.Sign() < 0 {
		return nil, ErrValidation
	}
	return n, nil
}
