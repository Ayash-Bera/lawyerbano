package attachments

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"io"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type DownloadGrant struct {
	ReceiptID string    `json:"receipt_id"`
	ExpiresAt time.Time `json:"expires_at"`
	URL       string    `json:"url"`
}
type DownloadSource struct {
	Receipt            Receipt
	Filename           string
	Redemption         DownloadRedemption `json:"-"`
	SubmissionID       string             `json:"-"`
	SubmissionRevision uint64             `json:"-"`
	AuthorityUntil     time.Time          `json:"-"`
}

type DownloadRedemption struct {
	Hash       [32]byte
	ConsumedAt time.Time
}

func downloadToken(key []byte, session, receipt, operation string, revision uint64) (string, [32]byte, error) {
	if len(key) != 32 || !validID(session) || !validID(receipt) || !validID(operation) || revision == 0 || revision >= 1<<63 {
		return "", [32]byte{}, ErrValidation
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(strings.Join([]string{"attachment-download-v1", session, receipt, operation, strconv.FormatUint(revision, 10)}, "\x00")))
	token := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return token, sha256.Sum256([]byte(token)), nil
}
func downloadTokenHash(token string) ([32]byte, error) {
	if len(token) != 43 {
		return [32]byte{}, ErrNotFound
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != 32 {
		return [32]byte{}, ErrNotFound
	}
	return sha256.Sum256([]byte(token)), nil
}

type DownloadRepository interface {
	IssueDownload(context.Context, identity.Session, string, string, uint64, [32]byte, time.Duration) (DownloadGrant, error)
	RedeemDownload(context.Context, [32]byte) (DownloadSource, error)
	RevalidateDownload(context.Context, DownloadSource) error
}
type Download struct {
	Body       io.ReadCloser
	Filename   string
	Size       int64
	Deadline   time.Time
	revalidate func() error
}

func (d Download) Revalidate() error {
	if d.revalidate == nil {
		return ErrUnavailable
	}
	if err := d.revalidate(); err != nil {
		_ = d.Body.Close()
		return err
	}
	return nil
}

func validateDownloadOptions(o Options) error {
	if len(o.GrantKey) == 0 {
		return nil
	}
	u, err := url.Parse(o.FilesOrigin)
	if len(o.GrantKey) != 32 || err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.String() != o.FilesOrigin || o.GrantTTL < time.Second || o.GrantTTL > time.Minute || o.TransferTimeout < time.Millisecond || o.TransferTimeout > 30*time.Second {
		return ErrValidation
	}
	return nil
}
func (s *Service) DownloadAvailable() bool {
	if !s.ready() || (!s.options.DownloadsEnabled && !s.ReleaseReady()) || len(s.options.GrantKey) != 32 || validateDownloadOptions(s.options) != nil {
		return false
	}
	repository, ok := s.repository.(DownloadRepository)
	return ok && !absent(repository)
}

func ValidateDownloadOptions(o Options) error { return validateDownloadOptions(o) }
func (s *Service) IssueDownload(ctx context.Context, session identity.Session, receipt, operation string, revision uint64) (DownloadGrant, error) {
	if !s.DownloadAvailable() {
		return DownloadGrant{}, ErrUnavailable
	}
	token, hash, err := downloadToken(s.options.GrantKey, session.ID, receipt, operation, revision)
	if err != nil {
		return DownloadGrant{}, err
	}
	grant, err := s.repository.(DownloadRepository).IssueDownload(ctx, session, receipt, operation, revision, hash, s.options.GrantTTL)
	if err != nil {
		return DownloadGrant{}, err
	}
	if grant.ReceiptID != receipt || !grant.ExpiresAt.After(time.Now()) {
		return DownloadGrant{}, ErrIntegrity
	}
	grant.URL = s.options.FilesOrigin + "/v1/downloads/" + token
	return grant, nil
}
func (s *Service) RedeemDownload(ctx context.Context, token string) (Download, error) {
	if !s.DownloadAvailable() {
		return Download{}, ErrUnavailable
	}
	hash, err := downloadTokenHash(token)
	if err != nil {
		return Download{}, err
	}
	return s.OpenAuthorizedDownload(ctx, func(ctx context.Context) (DownloadSource, error) {
		return s.repository.(DownloadRepository).RedeemDownload(ctx, hash)
	}, s.repository.(DownloadRepository).RevalidateDownload)
}

// The caller supplies current authority; storage, concurrency and transfer limits stay shared.
func (s *Service) OpenAuthorizedDownload(ctx context.Context, redeem func(context.Context) (DownloadSource, error), revalidate func(context.Context, DownloadSource) error) (Download, error) {
	if !s.DownloadAvailable() || redeem == nil || revalidate == nil {
		return Download{}, ErrUnavailable
	}
	select {
	case s.slots <- struct{}{}:
	default:
		return Download{}, ErrUnavailable
	}
	release := func() { <-s.slots }
	ctx, cancel := context.WithTimeout(ctx, s.options.TransferTimeout)
	source, err := redeem(ctx)
	if err != nil {
		cancel()
		release()
		return Download{}, err
	}
	if source.Receipt.ValidateFor(source.Receipt.Binding) != nil || source.Filename == "" {
		cancel()
		release()
		return Download{}, ErrIntegrity
	}
	if source.Receipt.Binding.Purpose == Submission || !source.AuthorityUntil.IsZero() {
		if (source.Receipt.Binding.Purpose == Submission && (!validID(source.SubmissionID) || source.SubmissionRevision == 0)) || source.AuthorityUntil.IsZero() || !time.Now().Before(source.AuthorityUntil) {
			cancel()
			release()
			return Download{}, ErrIntegrity
		}
		originalCancel := cancel
		var authorityCancel context.CancelFunc
		ctx, authorityCancel = context.WithDeadline(ctx, source.AuthorityUntil)
		cancel = func() { authorityCancel(); originalCancel() }
	}
	object := source.Receipt.Object
	body, err := s.objects.Read(ctx, ObjectRef{Key: object.Key, ETag: object.ETag, Version: object.Version, Bytes: object.Bytes})
	if err != nil {
		cancel()
		release()
		return Download{}, err
	}
	if body == nil {
		cancel()
		release()
		return Download{}, ErrIntegrity
	}
	deadline, _ := ctx.Deadline()
	transfer := Download{Body: newDownloadBody(ctx, cancel, body, object.Bytes, release), Filename: source.Filename, Size: object.Bytes, Deadline: deadline,
		revalidate: func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := revalidate(ctx, source); err != nil {
				return err
			}
			return ctx.Err()
		},
	}
	if err := transfer.Revalidate(); err != nil {
		return Download{}, err
	}
	return transfer, nil
}

type downloadBody struct {
	ctx       context.Context
	cancel    context.CancelFunc
	source    *scanSource
	remaining int64
	stopped   chan struct{}
	stop      func() bool
	once      sync.Once
	closeErr  error
	release   func()
}

func newDownloadBody(ctx context.Context, cancel context.CancelFunc, source io.ReadCloser, size int64, release func()) *downloadBody {
	b := &downloadBody{ctx: ctx, cancel: cancel, source: &scanSource{ReadCloser: source}, remaining: size, stopped: make(chan struct{}), release: release}
	b.stop = context.AfterFunc(ctx, func() { _ = b.source.Close(); close(b.stopped) })
	return b
}
func (b *downloadBody) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if b.remaining == 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.source.Read(p)
	b.remaining -= int64(n)
	if err == io.EOF && b.remaining > 0 {
		err = io.ErrUnexpectedEOF
	}
	if contextErr := b.ctx.Err(); contextErr != nil {
		return n, errors.Join(err, contextErr)
	}
	return n, err
}
func (b *downloadBody) Close() error {
	b.once.Do(func() {
		b.cancel()
		if !b.stop() {
			<-b.stopped
		}
		b.closeErr = b.source.Close()
		b.release()
	})
	return b.closeErr
}

func (s *Service) FilesOrigin() string {
	if s == nil {
		return ""
	}
	return s.options.FilesOrigin
}
