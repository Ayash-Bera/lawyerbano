package certificatebootstrap

import (
	"context"
	"errors"
	"sync"

	"github.com/Ayash-Bera/lawyerbano/internal/certificateruntime"
	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/config"
	"github.com/Ayash-Bera/lawyerbano/internal/db"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

var ErrHeld = errors.New("certificate recovery activation unavailable")

func New(ctx context.Context, c config.Config, d certificateruntime.Dependencies) (*certificateruntime.Runtime, func(), error) {
	d.ReleaseApproved, d.Recovery, d.Restore = false, nil, recovery.RestoreContract{}
	if !c.Certificates.ReleaseApproved {
		r, err := certificateruntime.New(c.Certificates, d)
		return r, func() { r.Deactivate() }, err
	}
	fail := func() (*certificateruntime.Runtime, func(), error) { return nil, func() {}, ErrHeld }
	rc := c.Certificates.Recovery
	if ctx == nil || ctx.Err() != nil || !c.Certificates.Configured || rc == nil || rc.Validate(c.Environment, c.DatabaseURL) != nil {
		return fail()
	}
	reader, err := recovery.NewRecoveryObjectReader(rc.Storage.Config())
	if err != nil {
		return fail()
	}
	codec, err := recovery.NewSnapshotCodec(reader, nil, rc.Binding, rc.EncryptionKeyID, rc.EncryptionKey, rc.SigningKeyID, rc.SigningPublicKey, nil)
	if err != nil {
		return fail()
	}
	control, err := recovery.NewControlVerifier(reader, rc.Binding, rc.ControlPublicKeys, rc.Restore.Hold)
	if err != nil {
		return fail()
	}
	var journals [4]recovery.EvidenceJournal
	constructors := []func(recovery.R2Config) (*recovery.ObjectJournal, error){recovery.NewR2Journal, recovery.NewFinancialR2Journal, recovery.NewLiveR2Journal, recovery.NewCertificateR2Journal}
	for i, constructor := range constructors {
		settings := c.Identity.Journal
		if i == 3 {
			settings = c.Certificates.Journal
		}
		journals[i], err = constructor(settings)
		if err != nil {
			return fail()
		}
	}
	objects, err := certificates.NewObjects(c.Certificates.Storage, nil)
	if err != nil {
		return fail()
	}
	cipher, err := identity.NewTokenCipher(d.InboxKey)
	if err != nil {
		return fail()
	}
	target, err := db.Open(ctx, rc.TargetDatabaseURL)
	if err != nil {
		return fail()
	}
	var r *certificateruntime.Runtime
	var once sync.Once
	cleanup := func() { once.Do(func() { r.Deactivate(); target.Close() }) }
	d.Recovery, err = db.NewCertificateRestoreAdapter(target, codec, control, journals, db.CertificateRecoveryAssets{Objects: objects, AttendanceCipher: cipher})
	if err == nil {
		d.ReleaseApproved, d.Restore = true, rc.Restore
		r, err = certificateruntime.New(c.Certificates, d)
	}
	if err == nil && r != nil {
		err = r.Activate(ctx)
	}
	if err != nil || r == nil {
		cleanup()
		return fail()
	}
	return r, cleanup, nil
}
