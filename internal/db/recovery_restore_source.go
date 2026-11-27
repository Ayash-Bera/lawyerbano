package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
)

type restoreSourceJournal interface {
	recovery.JournalInventory
	Verify(context.Context, int64, []recovery.Evidence) error
}

type restoreSourceHistories struct {
	security     securityHistory
	financial    financialHistory
	live         liveHistory
	certificates certificateHistory
}

// Revision is absent for security. SHA256 is a source comparison digest, never
// RestoreLedgerSnapshot.InventoryDigest or an authenticated journal position.
type restoreSourceLedger struct {
	Ledger               recovery.RestoreLedger
	Epoch, Revision      int64
	Operations, Receipts int
	SHA256               string
}

type restoreSourceInventory struct{ Ledgers [4]restoreSourceLedger }

func restoreSourceError(ledger recovery.RestoreLedger, reason recovery.RestoreSourceReason, cause error) error {
	return errors.Join(&recovery.RestoreSourceRefusal{Ledger: ledger, Reason: reason}, cause)
}

func restoreSourceCurrent(ctx context.Context, ledger recovery.RestoreLedger) error {
	if err := ctx.Err(); err != nil {
		return restoreSourceError(ledger, recovery.RestoreSourceContext, err)
	}
	return nil
}

func restoreSourceJournals(journals [4]restoreSourceJournal) error {
	ledgers := [4]recovery.RestoreLedger{recovery.RestoreSecurity, recovery.RestoreFinance, recovery.RestoreLive, recovery.RestoreCertificate}
	for i, journal := range journals {
		if journal == nil {
			return restoreSourceError(ledgers[i], recovery.RestoreSourceMissing, nil)
		}
		v := reflect.ValueOf(journal)
		if !v.Comparable() {
			return restoreSourceError(ledgers[i], recovery.RestoreSourceBinding, nil)
		}
		switch v.Kind() {
		case reflect.Pointer, reflect.Chan, reflect.Interface, reflect.Func, reflect.Map, reflect.Slice:
			if v.IsNil() {
				return restoreSourceError(ledgers[i], recovery.RestoreSourceMissing, nil)
			}
		}
		for j := 0; j < i; j++ {
			if journal == journals[j] {
				return restoreSourceError(ledgers[i], recovery.RestoreSourceBinding, nil)
			}
		}
	}
	return nil
}

func (s restoreSourceHistories) originals(ctx context.Context) ([4][]commandInventoryOriginal, error) {
	var empty [4][]commandInventoryOriginal
	epoch := s.security.Epoch
	if epoch < 1 || s.financial.Epoch != epoch || s.live.Epoch != epoch || s.certificates.Epoch != epoch || s.financial.Revision < 1 || s.live.Revision < 1 || s.certificates.Revision < 1 {
		return empty, restoreSourceError("", recovery.RestoreSourceUnsupported, nil)
	}
	for _, count := range []int{len(s.security.Originals), len(s.financial.Operations), len(s.live.Operations), len(s.certificates.Operations)} {
		if count > recovery.MaxActiveOperations {
			return empty, restoreSourceError("", recovery.RestoreSourceBounds, nil)
		}
	}
	used := 0
	bounded := func(id, state string, originalEpoch int64, intent, result []byte) bool {
		used += len(intent) + len(result)
		return canonicalID(id) && state == "confirmed" && originalEpoch == epoch && len(intent) > 0 && len(intent) <= recovery.MaxRowBytes && len(result) > 0 && len(result) <= recovery.MaxRowBytes && used <= recovery.MaxSnapshotBytes
	}
	for _, o := range s.security.Originals {
		if !bounded(o.ID, o.State, o.Epoch, o.Intent, o.Result) || validateCommandSecurityOriginal(o) != nil || !boundedSecurityResult(o) {
			return empty, restoreSourceError(recovery.RestoreSecurity, recovery.RestoreSourceUnsupported, nil)
		}
	}
	for _, o := range s.financial.Operations {
		if !bounded(o.ID, o.State, o.Epoch, o.Intent, o.Result) || validateCertificateReadFinancialOriginal(o) != nil {
			return empty, restoreSourceError(recovery.RestoreFinance, recovery.RestoreSourceUnsupported, nil)
		}
	}
	for _, o := range s.live.Operations {
		if !bounded(o.ID, o.State, o.Epoch, o.Intent, o.Result) || validateCertificateReadLiveOriginal(o) != nil {
			return empty, restoreSourceError(recovery.RestoreLive, recovery.RestoreSourceUnsupported, nil)
		}
	}
	for _, o := range s.certificates.Operations {
		if !bounded(o.ID, o.State, o.Epoch, o.Intent, o.Result) {
			return empty, restoreSourceError(recovery.RestoreCertificate, recovery.RestoreSourceUnsupported, nil)
		}
	}
	if validateCertificateReadHistory(s.certificates) != nil {
		return empty, restoreSourceError(recovery.RestoreCertificate, recovery.RestoreSourceUnsupported, nil)
	}
	if err := restoreSourceCurrent(ctx, ""); err != nil {
		return empty, err
	}
	originals := commandOriginals(commandProof{security: s.security, financial: s.financial, live: s.live, certificates: s.certificates})
	for i := range originals {
		previous := ""
		for j := range originals[i] {
			o := &originals[i][j]
			if o.id <= previous || len(o.receipt) == 0 || len(o.receipt) > recovery.MaxRowBytes {
				return empty, restoreSourceError("", recovery.RestoreSourceUnsupported, nil)
			}
			previous = o.id
			o.intent, o.receipt = bytes.Clone(o.intent), bytes.Clone(o.receipt)
		}
	}
	return originals, nil
}

func restoreSourceDigest(summary restoreSourceLedger, records []recovery.Evidence) string {
	ordered := slices.Clone(records)
	slices.SortFunc(ordered, func(a, b recovery.Evidence) int {
		if n := strings.Compare(a.OperationID, b.OperationID); n != 0 {
			return n
		}
		return strings.Compare(a.Stage, b.Stage)
	})
	h := sha256.New()
	field := func(b []byte) {
		var size [8]byte
		binary.BigEndian.PutUint64(size[:], uint64(len(b)))
		h.Write(size[:])
		h.Write(b)
	}
	field([]byte("restore-source-comparison-v1"))
	field([]byte(summary.Ledger))
	for _, n := range []int64{summary.Epoch, summary.Revision, int64(summary.Operations), int64(summary.Receipts)} {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		field(b[:])
	}
	for _, e := range ordered {
		field([]byte(e.OperationID))
		field([]byte(e.Kind))
		field([]byte(e.Stage))
		field(e.Body)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Sequential rereads detect observed inventory changes. They establish neither an
// atomic snapshot nor held restore authority, even when every source check passes.
func readRestoreSourceInventory(parent context.Context, source restoreSourceHistories, journals [4]restoreSourceJournal) (restoreSourceInventory, error) {
	var empty restoreSourceInventory
	if parent == nil {
		return empty, restoreSourceError("", recovery.RestoreSourceContext, nil)
	}
	if err := restoreSourceJournals(journals); err != nil {
		return empty, err
	}
	ctx, cancel := context.WithTimeout(parent, recovery.ObjectBudget)
	defer cancel()
	if err := restoreSourceCurrent(ctx, ""); err != nil {
		return empty, err
	}
	originals, err := source.originals(ctx)
	if err != nil {
		return empty, err
	}
	result := restoreSourceInventory{Ledgers: [4]restoreSourceLedger{
		{Ledger: recovery.RestoreSecurity, Epoch: source.security.Epoch},
		{Ledger: recovery.RestoreFinance, Epoch: source.financial.Epoch, Revision: source.financial.Revision},
		{Ledger: recovery.RestoreLive, Epoch: source.live.Epoch, Revision: source.live.Revision},
		{Ledger: recovery.RestoreCertificate, Epoch: source.certificates.Epoch, Revision: source.certificates.Revision},
	}}
	for pass := 0; pass < 2; pass++ {
		used := 0
		for i, journal := range journals {
			summary := &result.Ledgers[i]
			if err := restoreSourceCurrent(ctx, summary.Ledger); err != nil {
				return empty, err
			}
			records, err := journal.ReadInventory(ctx, summary.Epoch)
			if err != nil {
				return empty, restoreSourceError(summary.Ledger, recovery.RestoreSourceJournal, err)
			}
			if err := restoreSourceCurrent(ctx, summary.Ledger); err != nil {
				return empty, err
			}
			if len(records) > recovery.MaxActiveReceipts {
				return empty, restoreSourceError(summary.Ledger, recovery.RestoreSourceBounds, nil)
			}
			for _, e := range records {
				used += len(e.Body)
				if len(e.Body) > recovery.MaxRowBytes || used > recovery.MaxSnapshotBytes {
					return empty, restoreSourceError(summary.Ledger, recovery.RestoreSourceBounds, nil)
				}
			}
			if _, err := commandInventoryMembership(originals[i], records, ""); err != nil {
				reason := recovery.RestoreSourceMembership
				if pass == 1 {
					reason = recovery.RestoreSourceChanged
				}
				return empty, restoreSourceError(summary.Ledger, reason, err)
			}
			summary.Operations, summary.Receipts = len(originals[i]), len(records)
			digest := restoreSourceDigest(*summary, records)
			if pass == 1 && digest != summary.SHA256 {
				return empty, restoreSourceError(summary.Ledger, recovery.RestoreSourceChanged, nil)
			}
			summary.SHA256 = digest
			if err := journal.Verify(ctx, summary.Epoch, cloneCommandEvidence(records)); err != nil {
				return empty, restoreSourceError(summary.Ledger, recovery.RestoreSourceJournal, err)
			}
			if err := restoreSourceCurrent(ctx, summary.Ledger); err != nil {
				return empty, err
			}
		}
	}
	return result, nil
}
