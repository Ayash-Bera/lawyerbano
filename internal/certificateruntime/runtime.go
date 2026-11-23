package certificateruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/api"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/documentrender"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrCoverageUnavailable = errors.New("certificate counted ledger and recovery coverage are not registered")

type Dependencies struct {
	Pool              *pgxpool.Pool
	Accounts          *db.IdentityStore
	Payments          *db.PaymentStore
	Live              *db.LiveStore
	InboxKey, RateKey []byte
	AppOrigins        []string
}

type Runtime struct {
	store         *db.CertificateStore
	executor      certificates.Worker
	download      certificates.DownloadService
	options       *api.CertificateOptions
	filesHostname string
}

func New(c config.Certificates, d Dependencies) (*Runtime, error) {
	if !c.Configured {
		return nil, nil
	}
	if d.Pool == nil || d.Accounts == nil || d.Payments == nil || d.Live == nil || len(d.RateKey) != 32 {
		return nil, certificates.ErrUnavailable
	}
	if err := c.Validate(time.Now(), d.AppOrigins); err != nil {
		return nil, err
	}
	cipher, err := identity.NewTokenCipher(d.InboxKey)
	if err != nil {
		return nil, fmt.Errorf("initialize certificate attendance protection: %w", err)
	}
	journal, err := recovery.NewCertificateR2Journal(c.Journal)
	if err != nil {
		return nil, fmt.Errorf("initialize certificate receipt journal: %w", err)
	}
	store, err := db.NewCertificateBackend(d.Pool, d.Accounts, d.Payments, d.Live, cipher, journal, db.CertificateOptions{Approval: c.Approval, FilesOrigin: c.FilesOrigin, RateKey: d.RateKey})
	if err != nil {
		return nil, fmt.Errorf("initialize certificate repository: %w", err)
	}
	renderer, err := documentrender.New(c.Renderer)
	if err != nil {
		return nil, fmt.Errorf("initialize certificate renderer: %w", err)
	}
	objects, err := certificates.NewObjects(c.Storage, nil)
	if err != nil {
		return nil, fmt.Errorf("initialize certificate objects: %w", err)
	}
	u, _ := url.Parse(c.FilesOrigin)
	r := &Runtime{store: store, executor: certificates.Worker{Repository: store, Renderer: renderer, Objects: objects}, download: certificates.DownloadService{Repository: store, Objects: objects}, filesHostname: u.Hostname()}
	r.options = &api.CertificateOptions{Repository: store, Downloader: r.download, RateLimiter: store, FilesOrigin: c.FilesOrigin}
	return r, nil
}

func (r *Runtime) ActivationError() error {
	if r == nil || r.store == nil {
		return certificates.ErrUnavailable
	}
	// A configured client cannot replace the still-missing typed ledger/proof join.
	return ErrCoverageUnavailable
}

func (r *Runtime) API() *api.CertificateOptions {
	if r.ActivationError() != nil {
		return nil
	}
	return r.options
}

func (r *Runtime) Worker(log *slog.Logger) (jobs.Worker, error) {
	if err := r.ActivationError(); err != nil {
		return jobs.Worker{}, err
	}
	return bindWorker(r.store, r.executor.HandleWork, log), nil
}

func bindWorker(queue jobs.Queue, handle func(context.Context, jobs.Message) error, log *slog.Logger) jobs.Worker {
	return jobs.Worker{Queue: queue, Handle: handle, PollInterval: time.Second, Logger: log}
}

func (r *Runtime) Reconcile(ctx context.Context) error {
	if err := r.ActivationError(); err != nil {
		return err
	}
	return r.store.ReconcileCertificates(ctx)
}

func (r *Runtime) FilesHost(next http.Handler) http.Handler {
	if r == nil {
		return next
	}
	files := api.CertificateFilesHandler(r.API())
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		host := (&url.URL{Host: request.Host}).Hostname()
		if strings.EqualFold(strings.TrimSuffix(host, "."), r.filesHostname) {
			files.ServeHTTP(w, request)
			return
		}
		next.ServeHTTP(w, request)
	})
}
