package db

import (
	"reflect"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5/pgxpool"
)

func NewCertificateBackend(pool *pgxpool.Pool, accounts *IdentityStore, payments *PaymentStore, access *LiveStore, cipher identity.TokenCipher, journal recovery.EvidenceJournal, options CertificateOptions) (*CertificateStore, error) {
	if pool == nil || accounts == nil || payments == nil || access == nil || accounts.pool != pool || payments.pool != pool || payments.accounts != accounts || access.pool != pool || access.accounts != accounts || access.payments != payments || certificateDependencyMissing(accounts.journal) || certificateDependencyMissing(payments.journal) || certificateDependencyMissing(access.journal) || certificateDependencyMissing(cipher) || certificateDependencyMissing(journal) || len(options.RateKey) != 32 || options.Approval.Validate(time.Now()) != nil {
		return nil, certificates.ErrUnavailable
	}
	if _, err := certificateFilesOrigin(options.FilesOrigin); err != nil {
		return nil, err
	}
	options.RateKey = append([]byte(nil), options.RateKey...)
	attendance := NewAttendanceStore(pool, accounts, payments, access, cipher)
	store := NewCertificateStore(pool, accounts, payments, attendance, journal, options)
	store.counted = true
	return store, nil
}

func certificateDependencyMissing(v any) bool {
	if v == nil {
		return true
	}
	value := reflect.ValueOf(v)
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
		return value.IsNil()
	}
	return false
}
