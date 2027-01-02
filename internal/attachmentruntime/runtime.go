package attachmentruntime

import (
	"context"
	"fmt"
	"io"
	"net/http"

	"github.com/Ayash-Bera/lawyerbano/internal/attachments"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/jobs"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func New(repository attachments.Repository, c config.Attachments) (*attachments.Service, error) {
	if !c.Enabled && !c.Options.DownloadsEnabled {
		return nil, nil
	}
	if !c.Configured {
		return nil, attachments.ErrUnavailable
	}
	client := func(id, secret string) *s3.Client {
		return s3.NewFromConfig(aws.Config{Region: "auto", Credentials: credentials.NewStaticCredentialsProvider(id, secret, ""), HTTPClient: &http.Client{Timeout: c.Options.WorkTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, func(o *s3.Options) {
			o.BaseEndpoint = aws.String("https://" + c.AccountID + ".r2.cloudflarestorage.com")
			o.RetryMaxAttempts = 1
		})
	}
	objects, err := attachments.NewS3Store(client(c.AccessKeyID, c.SecretAccessKey), s3.NewPresignClient(client(c.UploadAccessKeyID, c.UploadSecretAccessKey)), c.Storage)
	if err != nil {
		return nil, fmt.Errorf("initialize attachment storage: %w", err)
	}
	var scanner attachments.Scanner
	if c.Scanner.Network == "managed" {
		if c.Enabled {
			scanner, err = attachments.NewManagedScanner(context.Background(), c.Scanner)
		} else {
			scanner = heldScanner{}
		}
	} else {
		scanner, err = attachments.NewClamdScanner(c.Scanner)
	}
	if err != nil {
		return nil, fmt.Errorf("initialize attachment scanner: %w", err)
	}
	c.Options.ProcessingDisabled = !c.Enabled
	service, err := attachments.NewService(repository, objects, scanner, c.Options)
	if err != nil {
		if closer, ok := scanner.(io.Closer); ok {
			_ = closer.Close()
		}
		return nil, fmt.Errorf("initialize attachment processing: %w", err)
	}
	return service, nil
}

type heldScanner struct{}

func (heldScanner) Scan(context.Context, attachments.FrozenObject, io.ReadCloser) (attachments.ScanEvidence, error) {
	return attachments.ScanEvidence{}, attachments.ErrUnavailable
}

func Route(service *attachments.Service, other func(context.Context, jobs.Message) error) func(context.Context, jobs.Message) error {
	return func(ctx context.Context, message jobs.Message) error {
		switch message.Kind {
		case "attachment_finalize", "attachment_scan":
			return service.HandleWork(ctx, message)
		case "attachment_cleanup":
			return jobs.ErrInvalidContract
		default:
			if other == nil {
				return jobs.ErrInvalidContract
			}
			return other(ctx, message)
		}
	}
}
