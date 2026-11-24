package media

import (
	"context"
	"io"
	"sync"
	"time"
)

const SourceGatewayBufferBytes = 1 << 20

type SourceFetch struct {
	Range     SourceByteRange
	Total     int64
	ETag      string
	ExpiresAt time.Time
	Body      io.ReadCloser `json:"-"`
}

func (s *SourceGateway) Fetch(ctx context.Context, token, rangeHeader string, head bool) (SourceFetch, error) {
	if s == nil || !s.config.Available {
		return SourceFetch{}, ErrUnavailable
	}
	hash, valid := sourceTokenHash(token)
	if ctx == nil || !valid {
		return SourceFetch{}, ErrNotFound
	}
	if err := ctx.Err(); err != nil {
		return SourceFetch{}, err
	}
	select {
	case s.slots <- struct{}{}:
	default:
		return SourceFetch{}, ErrCapacity
	}
	owned := true
	defer func() {
		if owned {
			<-s.slots
		}
	}()
	started := s.now()
	bounded, stop := context.WithTimeout(ctx, sourceAuthorityTimeout)
	grant, err := s.repository.LoadSourceGrant(bounded, hash)
	if err != nil || bounded.Err() != nil {
		err = sourceAccessError(bounded, err)
		stop()
		return SourceFetch{}, err
	}
	stop()
	completed := s.now()
	if completed.Before(started) || grant.TokenSHA256 != hash || !validSourceGrant(grant, completed) {
		return SourceFetch{}, ErrConflict
	}
	selected, err := ParseSourceRange(rangeHeader, grant.Access.Object.Receipt.Size)
	if err != nil {
		return SourceFetch{}, err
	}
	ctx, cancel := context.WithDeadline(ctx, grant.Access.ExpiresAt)
	if err = s.confirm(ctx, grant, true); err != nil {
		cancel()
		return SourceFetch{}, err
	}
	response := SourceFetch{Range: selected, Total: grant.Access.Object.Receipt.Size, ETag: `"sha256-` + grant.Access.Object.SHA256 + `"`, ExpiresAt: grant.Access.ExpiresAt}
	if head {
		defer cancel()
		if err = s.confirm(ctx, grant, false); err != nil {
			return SourceFetch{}, err
		}
		return response, nil
	}
	reader := &sourceTransfer{gateway: s, grant: grant, ctx: ctx, cancel: cancel, offset: selected.Offset, remaining: selected.Length}
	if err = reader.open(); err != nil {
		cancel()
		return SourceFetch{}, err
	}
	if err = s.confirm(ctx, grant, false); err != nil {
		cancel()
		_ = reader.body.Close()
		return SourceFetch{}, err
	}
	owned = false
	context.AfterFunc(ctx, func() { _ = reader.Close() })
	response.Body = reader
	return response, nil
}

type sourceTransfer struct {
	gateway   *SourceGateway
	grant     SourceGrant
	ctx       context.Context
	cancel    context.CancelFunc
	offset    int64
	remaining int64
	part      int64
	mu        sync.Mutex
	body      *sourceAccessReader
	closed    bool
	closeOnce sync.Once
	closeErr  error
}

func (r *sourceTransfer) open() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	length := min(r.remaining, ReadbackReceiptBytes)
	ctx, cancel := context.WithCancel(r.ctx)
	timer := time.AfterFunc(sourceAuthorityTimeout, cancel)
	body, err := r.gateway.repository.ReadSourceGrantRange(ctx, r.grant, r.offset, length)
	if !timer.Stop() {
		cancel()
	}
	if err != nil || ctx.Err() != nil || body == nil || streamNil(body) {
		if body != nil && !streamNil(body) {
			_ = body.Close()
		}
		err = sourceAccessError(ctx, err)
		cancel()
		return err
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		cancel()
		_ = body.Close()
		return context.Canceled
	}
	r.body, r.part = &sourceAccessReader{ReadCloser: body, cancel: cancel}, length
	r.mu.Unlock()
	return nil
}

func (r *sourceTransfer) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.remaining == 0 {
		return 0, io.EOF
	}
	if err := r.gateway.confirm(r.ctx, r.grant, false); err != nil {
		_ = r.Close()
		return 0, err
	}
	r.mu.Lock()
	body := r.body
	r.mu.Unlock()
	if body == nil {
		if err := r.open(); err != nil {
			_ = r.Close()
			return 0, err
		}
		if err := r.gateway.confirm(r.ctx, r.grant, false); err != nil {
			_ = r.Close()
			return 0, err
		}
		r.mu.Lock()
		body = r.body
		r.mu.Unlock()
	}
	if body == nil || r.ctx.Err() != nil {
		return 0, context.Canceled
	}
	limit := min(int64(len(p)), int64(SourceGatewayBufferBytes), r.part, r.remaining)
	n, err := sourceReadChunk(r.ctx, body, p[:limit])
	if r.ctx.Err() != nil {
		return 0, r.ctx.Err()
	}
	if err != nil || int64(n) != limit {
		_ = r.Close()
		return 0, ErrConflict
	}
	if int64(n) == r.part {
		var extra [1]byte
		extraN, extraErr := body.Read(extra[:])
		if extraN != 0 || extraErr != io.EOF {
			_ = r.Close()
			return 0, ErrConflict
		}
		r.mu.Lock()
		if r.body == body {
			r.body = nil
		}
		r.mu.Unlock()
		closeErr := body.Close()
		if closeErr != nil {
			_ = r.Close()
			return 0, ErrUnavailable
		}
	}
	if err = r.gateway.confirm(r.ctx, r.grant, false); err != nil {
		_ = r.Close()
		return 0, err
	}
	r.offset += int64(n)
	r.remaining -= int64(n)
	r.part -= int64(n)
	if r.remaining == 0 {
		return n, io.EOF
	}
	return n, nil
}

func sourceReadChunk(ctx context.Context, body io.Reader, p []byte) (int, error) {
	filled := 0
	for filled < len(p) {
		if err := ctx.Err(); err != nil {
			return filled, err
		}
		n, err := body.Read(p[filled:])
		if n < 0 || n > len(p)-filled || n == 0 && err == nil {
			return filled, ErrConflict
		}
		filled += n
		if err != nil {
			if err == io.EOF && filled == len(p) {
				return filled, nil
			}
			return filled, err
		}
	}
	return filled, nil
}

func (r *sourceTransfer) Close() error {
	r.closeOnce.Do(func() {
		r.cancel()
		r.mu.Lock()
		r.closed = true
		body := r.body
		r.body = nil
		r.mu.Unlock()
		if body != nil {
			r.closeErr = body.Close()
		}
		<-r.gateway.slots
	})
	return r.closeErr
}

type sourceAccessReader struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
	err    error
}

func (r *sourceAccessReader) Close() error {
	r.once.Do(func() {
		r.cancel()
		if r.ReadCloser.Close() != nil {
			r.err = ErrUnavailable
		}
	})
	return r.err
}
