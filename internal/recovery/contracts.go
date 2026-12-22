package recovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"
)

const (
	MaxActiveOperations    = 500
	MaxActiveReceipts      = 1000
	MaxControlBytes        = 64 << 10
	MaxControlEvents       = 128
	MaxManifestBytes       = 1 << 20
	MaxChunkBytes          = 1 << 20
	MaxChunks              = 256
	MaxSnapshotBytes       = 256 << 20
	MaxStoredSnapshotBytes = 384 << 20
	MaxInventoryItems      = 4096
	MaxTables              = 128
	MaxRows                = 100000
	MaxTableRows           = 10000
	MaxRowBytes            = 128 << 10
	MaxCoverage            = 32
	MaxUnresolved          = 128
	MaxRetentionObjects    = 1024
	OperationBudget        = 30 * time.Minute
	CaptureBudget          = 2 * time.Minute
	RestoreBudget          = 5 * time.Minute
	ObjectBudget           = 10 * time.Second
)

var ErrObjectMissing = errors.New("recovery object missing")

type Domain string

const (
	Security    Domain = "security"
	Finance     Domain = "finance"
	Live        Domain = "live"
	Certificate Domain = "certificate"
)

func (d Domain) Valid() bool { return d == Security || d == Finance || d == Live || d == Certificate }

type Binding struct {
	Environment string `json:"environment"`
	Lineage     string `json:"lineage"`
}

func (b Binding) Validate() error {
	if !journalName.MatchString(b.Environment) || !validID(b.Lineage) {
		return ErrHeld
	}
	return nil
}
func validID(s string) bool {
	v, e := uuid.Parse(s)
	return e == nil && v != uuid.Nil && v.String() == s
}
func validDigest(s string) bool {
	b, e := hex.DecodeString(s)
	return e == nil && len(b) == 32 && hex.EncodeToString(b) == s
}
func DigestBytes(b []byte) string { v := sha256.Sum256(b); return hex.EncodeToString(v[:]) }

func Canonical(v any, max int) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil || len(b) > max || max <= 0 {
		return nil, ErrHeld
	}
	return b, nil
}

// Exact re-encoding rejects duplicate fields, alternate number encodings and trailing data.
func DecodeCanonical(b []byte, v any, max int) error {
	if len(b) == 0 || len(b) > max {
		return ErrHeld
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		return ErrHeld
	}
	if d.Decode(new(any)) != io.EOF {
		return ErrHeld
	}
	want, e := Canonical(v, max)
	if e != nil || !bytes.Equal(b, want) {
		return ErrHeld
	}
	return nil
}

type ObjectInfo struct {
	Key   string
	Bytes int64
}
type ObjectReader interface {
	Get(context.Context, string, int) ([]byte, string, error)
	List(context.Context, string, int) ([]ObjectInfo, error)
}
type ImmutableWriter interface {
	Create(context.Context, string, []byte) error
}
type ControlWriter interface {
	ImmutableWriter
	CompareAndSwap(context.Context, string, string, []byte) error
}

type SegmentCapacity struct {
	Domain                                                                             Domain
	Checkpoint                                                                         string
	Generation                                                                         int64
	ActiveOperations, ActiveReceipts, ReservedOperations, ReservedReceipts, Unresolved int
}

func (c SegmentCapacity) Check() error {
	if c.ActiveOperations < 0 || c.ReservedOperations < 0 || c.ActiveReceipts < 0 || c.ReservedReceipts < 0 || c.Unresolved < 0 || c.ActiveOperations > MaxActiveOperations || c.ReservedOperations > MaxActiveOperations-c.ActiveOperations || c.ActiveReceipts > MaxActiveReceipts || c.ReservedReceipts > MaxActiveReceipts-c.ActiveReceipts {
		return ErrHeld
	}
	return nil
}
func (c SegmentCapacity) CanActivate() error {
	if c.Check() != nil || c.Unresolved != 0 || c.ReservedOperations != 0 || c.ReservedReceipts != 0 {
		return ErrHeld
	}
	return nil
}

func fullReadback(ctx context.Context, r ObjectReader, key string, want []byte, max int) error {
	b, _, err := r.Get(ctx, key, max)
	if err != nil {
		return errors.Join(ErrUnavailable, err)
	}
	if !bytes.Equal(b, want) {
		return ErrConflict
	}
	return nil
}
func createVerified(parent context.Context, r ObjectReader, w ImmutableWriter, key string, b []byte, max int) error {
	if r == nil || w == nil || len(b) > max {
		return ErrHeld
	}
	ctx, cancel := context.WithTimeout(parent, ObjectBudget)
	writeErr := w.Create(ctx, key, b)
	cancel()
	readCtx, stop := context.WithTimeout(parent, ObjectBudget)
	defer stop()
	if err := fullReadback(readCtx, r, key, b, max); err != nil {
		return errors.Join(err, writeErr)
	}
	return nil
}
