package media

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

const SourceGatewayPath = "/v1/media/source/"
const sourceAuthorityTimeout = 5 * time.Second

var ErrSourceRange = errors.New("source byte range rejected")

type SourceGrant struct {
	Version                                   int
	ID, OperationID, TokenSHA256, ClaimSHA256 string
	CopyStepID, CopyStepSHA256                string
	Source                                    SourceVerificationReference
	Access                                    SourceAccessRequest
	RecoveryEpoch                             uint64
	IssuedAt, CopyStartedAt, CopyDeadline     time.Time
}

type SourceGrantMaterial struct {
	Grant SourceGrant
	Token string `json:"-"`
}

func (SourceGrantMaterial) String() string         { return "private source grant" }
func (v SourceGrantMaterial) GoString() string     { return v.String() }
func (v SourceGrantMaterial) LogValue() slog.Value { return slog.StringValue(v.String()) }

// Issue reloads confirmed original source/copy proof; caller fields are expectations only.
// Retries return the same confirmed grant and protected token material, never a renewed grant.
type SourceGrantRepository interface {
	IssueSourceGrant(context.Context, SourceAccessRequest) (SourceGrantMaterial, error)
	LoadSourceGrant(context.Context, string) (SourceGrant, error)
	ConfirmSourceGrant(context.Context, SourceGrant) (time.Time, error)
	InspectSourceGrant(context.Context, SourceGrant) (time.Time, error)
	// Resolve the original full write receipt and validate response identity and exact range.
	// Close must interrupt a blocked Read.
	ReadSourceGrantRange(context.Context, SourceGrant, int64, int64) (io.ReadCloser, error)
}

type SourceGatewayConfig struct {
	Available bool
	Origin    string
}

type SourceGateway struct {
	config     SourceGatewayConfig
	repository SourceGrantRepository
	now        func() time.Time
	slots      chan struct{}
}

var _ SourceAccessIssuer = (*SourceGateway)(nil)

func NewSourceGateway(config SourceGatewayConfig, repository SourceGrantRepository, now func() time.Time) (*SourceGateway, error) {
	if !streamOrigin(config.Origin) || repository == nil || streamNil(repository) || now == nil {
		return nil, ErrValidation
	}
	return &SourceGateway{config: config, repository: repository, now: now, slots: make(chan struct{}, 1)}, nil
}

func (s *SourceGateway) Issue(ctx context.Context, request SourceAccessRequest) (PrivateSourceURL, error) {
	if s == nil || !s.config.Available {
		return PrivateSourceURL{}, ErrUnavailable
	}
	started := s.now()
	if ctx == nil || ValidateSourceAccess(request, started) != nil {
		return PrivateSourceURL{}, ErrValidation
	}
	if err := ctx.Err(); err != nil {
		return PrivateSourceURL{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, sourceAuthorityTimeout)
	defer cancel()
	material, err := s.repository.IssueSourceGrant(ctx, request)
	if err != nil {
		return PrivateSourceURL{}, sourceAccessError(ctx, err)
	}
	hash, valid := sourceTokenHash(material.Token)
	completed := s.now()
	if ctx.Err() != nil || completed.Before(started) || !valid || material.Grant.TokenSHA256 != hash || material.Grant.Access != request || !validSourceGrant(material.Grant, completed) {
		return PrivateSourceURL{}, sourceAccessError(ctx, ErrConflict)
	}
	if err := s.confirm(ctx, material.Grant, false); err != nil {
		return PrivateSourceURL{}, err
	}
	return PrivateSourceURL{URL: s.config.Origin + SourceGatewayPath + material.Token, Object: request.Object,
		AccountID: request.AccountID, CopyOperationID: request.CopyOperationID, Binding: request.Binding, ExpiresAt: request.ExpiresAt}, nil
}

func (s *SourceGateway) confirm(ctx context.Context, grant SourceGrant, inspect bool) error {
	started := s.now()
	if !validSourceGrant(grant, started) {
		return ErrConflict
	}
	bounded, cancel := context.WithTimeout(ctx, sourceAuthorityTimeout)
	defer cancel()
	check := s.repository.ConfirmSourceGrant
	if inspect {
		check = s.repository.InspectSourceGrant
	}
	checked, err := check(bounded, grant)
	completed := s.now()
	if err != nil {
		return sourceAccessError(bounded, err)
	}
	if bounded.Err() != nil || completed.Before(started) || !timestamp(checked) || checked.Before(started) || checked.After(completed) || !validSourceGrant(grant, completed) {
		return sourceAccessError(bounded, ErrConflict)
	}
	return nil
}

func validSourceGrant(g SourceGrant, now time.Time) bool {
	v := g.Source
	return g.Version == 1 && canonicalID(g.ID) && canonicalID(g.OperationID) && canonicalID(g.CopyStepID) &&
		hexString(g.TokenSHA256, 64) && hexString(g.ClaimSHA256, 64) && hexString(g.CopyStepSHA256, 64) && revision(g.RecoveryEpoch) &&
		canonicalID(v.TaskID) && canonicalID(v.ResultOperationID) && hexString(v.ResultSHA256, 64) &&
		canonicalID(v.WriteOperationID) && hexString(v.WriteReceiptSHA256, 64) && ValidateSourceAccess(g.Access, now) == nil &&
		timestamp(g.IssuedAt) && !g.IssuedAt.After(now) && timestamp(g.CopyStartedAt) && !g.IssuedAt.Before(g.CopyStartedAt) &&
		timestamp(g.CopyDeadline) && g.CopyDeadline.After(g.CopyStartedAt) && !g.CopyDeadline.After(g.CopyStartedAt.Add(EncodeStepLifetime)) &&
		g.Access.ExpiresAt.After(g.IssuedAt) && !g.Access.ExpiresAt.After(g.IssuedAt.Add(SourceURLLifetime)) && !g.Access.ExpiresAt.After(g.CopyDeadline)
}

func sourceTokenHash(token string) (string, bool) {
	if len(token) != 43 {
		return "", false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != 32 || base64.RawURLEncoding.EncodeToString(raw) != token {
		return "", false
	}
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:]), true
}

func sourceAccessError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for _, known := range []error{ErrValidation, ErrNotFound, ErrConflict, ErrRecovery, ErrPending, ErrCapacity, ErrUnavailable, ErrSourceRange} {
		if errors.Is(err, known) {
			return known
		}
	}
	return ErrUnavailable
}

type SourceByteRange struct {
	Offset, Length int64
	Partial        bool
}

func ParseSourceRange(value string, size int64) (SourceByteRange, error) {
	if size < 1 || size > MaximumSourceBytes {
		return SourceByteRange{}, ErrSourceRange
	}
	if value == "" {
		return SourceByteRange{Length: size}, nil
	}
	if len(value) > 64 || !strings.HasPrefix(value, "bytes=") || strings.ContainsAny(value, ", \t\r\n") {
		return SourceByteRange{}, ErrSourceRange
	}
	a, b, ok := strings.Cut(strings.TrimPrefix(value, "bytes="), "-")
	if !ok || a == "" && b == "" {
		return SourceByteRange{}, ErrSourceRange
	}
	parse := func(raw string) (int64, bool) {
		n, err := strconv.ParseInt(raw, 10, 64)
		return n, err == nil && n >= 0 && strconv.FormatInt(n, 10) == raw
	}
	if a == "" {
		n, ok := parse(b)
		if !ok || n == 0 {
			return SourceByteRange{}, ErrSourceRange
		}
		n = min(n, size)
		return SourceByteRange{Offset: size - n, Length: n, Partial: true}, nil
	}
	start, ok := parse(a)
	if !ok || start >= size {
		return SourceByteRange{}, ErrSourceRange
	}
	end := size - 1
	if b != "" {
		var ok bool
		end, ok = parse(b)
		if !ok || end < start {
			return SourceByteRange{}, ErrSourceRange
		}
		end = min(end, size-1)
	}
	return SourceByteRange{Offset: start, Length: end - start + 1, Partial: true}, nil
}
