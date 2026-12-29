package certificatebootstrap

import (
	"context"
	"errors"
	"testing"

	"github.com/Ayash-Bera/lawyerbano/internal/certificateruntime"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
)

func TestBootstrapDisabledAndIncomplete(t *testing.T) {
	r, close, err := New(context.Background(), config.Config{}, certificateruntime.Dependencies{ReleaseApproved: true})
	if err != nil || r != nil {
		t.Fatal("disabled configuration exposed runtime", err)
	}
	close()
	close()
	for _, c := range []config.Config{
		{Certificates: config.Certificates{ReleaseApproved: true}},
		{Certificates: config.Certificates{Configured: true, ReleaseApproved: true}},
		{Certificates: config.Certificates{Configured: true, ReleaseApproved: true, Recovery: &config.CertificateRecovery{}}},
	} {
		r, close, err := New(context.Background(), c, certificateruntime.Dependencies{})
		if r != nil || !errors.Is(err, ErrHeld) {
			t.Fatal("partial configuration exposed runtime", err)
		}
		close()
	}
}
