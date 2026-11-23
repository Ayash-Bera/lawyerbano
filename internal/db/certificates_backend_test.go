package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5/pgxpool"
)

type certificateConstructionJournal struct{}

func (*certificateConstructionJournal) Record(context.Context, recovery.Evidence) error {
	panic("constructor performed journal write")
}
func (*certificateConstructionJournal) Verify(context.Context, int64, []recovery.Evidence) error {
	panic("constructor performed journal read")
}

func TestCertificateBackendRequiresOneDependencyGraph(t *testing.T) {
	pool, other := &pgxpool.Pool{}, &pgxpool.Pool{}
	journal := &certificateConstructionJournal{}
	accounts := NewIdentityStore(pool, journal)
	payments := NewPaymentStore(pool, accounts, journal, PaymentOptions{})
	access := NewLiveStore(pool, accounts, payments, journal, LiveOptions{})
	cipher, e := identity.NewTokenCipher(make([]byte, 32))
	if e != nil {
		t.Fatal(e)
	}
	options := CertificateOptions{FilesOrigin: "https://files.example.test", RateKey: make([]byte, 32), Approval: certificates.Approval{Version: "fixture", Operator: "TEST ONLY Operator", Signatory: "TEST ONLY Signatory", AttendanceBasis: "TEST ONLY", CompletionConvention: "approved_calendar_date", RetentionPolicy: "fixture", ImageID: "sha256:" + strings.Repeat("1", 64), ManifestSHA256: strings.Repeat("2", 64), RecordUntil: time.Now().Add(time.Hour), DocumentUntil: time.Now().Add(time.Hour), PublicUntil: time.Now().Add(time.Hour)}}
	options.Approval.DocumentUntil = options.Approval.RecordUntil
	options.Approval.PublicUntil = options.Approval.RecordUntil
	positive := func() {
		t.Helper()
		s, e := NewCertificateBackend(pool, accounts, payments, access, cipher, journal, options)
		if e != nil {
			t.Fatal(e)
		}
		a, ok := s.attendance.(*AttendanceStore)
		if !ok || a.pool != pool || a.accounts != accounts || a.payments != payments || a.access != access || s.journal != journal {
			t.Fatal("constructor replaced original dependencies")
		}
		options.RateKey[0] = 7
		if s.options.RateKey[0] != 0 {
			t.Fatal("mutable caller key retained")
		}
		options.RateKey[0] = 0
	}
	positive()
	for name, mutate := range map[string]func(){
		"account_pool": func() { accounts.pool = other }, "payment_pool": func() { payments.pool = other }, "payment_accounts": func() { payments.accounts = NewIdentityStore(pool, journal) }, "live_pool": func() { access.pool = other }, "live_accounts": func() { access.accounts = NewIdentityStore(pool, journal) }, "live_payments": func() { access.payments = NewPaymentStore(pool, accounts, journal, PaymentOptions{}) }, "typed_nil_journal": func() { var missing *certificateConstructionJournal; access.journal = missing },
	} {
		t.Run(name, func(t *testing.T) {
			mutate()
			if s, e := NewCertificateBackend(pool, accounts, payments, access, cipher, journal, options); s != nil || !errors.Is(e, certificates.ErrUnavailable) {
				t.Fatal(s, e)
			}
			accounts.pool = pool
			payments.pool = pool
			payments.accounts = accounts
			access.pool = pool
			access.accounts = accounts
			access.payments = payments
			access.journal = journal
		})
	}
	positive()
}
