package db

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"time"

	"github.com/Ayash-Bera/lawyerbano/internal/certificates"
	"github.com/Ayash-Bera/lawyerbano/internal/identity"
	"github.com/Ayash-Bera/lawyerbano/internal/recovery"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type CertificateRecoveryAssets struct {
	Objects          certificates.ObjectStore
	AttendanceCipher identity.TokenCipher
}

type CertificateRestoreAdapter struct {
	target           *pgxpool.Pool
	codec            *recovery.SnapshotCodec
	control          *recovery.ControlVerifier
	journals         [4]recovery.EvidenceJournal
	objects          certificates.ObjectStore
	attendanceCipher identity.TokenCipher
}

type CertificateRecoveryReadiness struct {
	source     *pgxpool.Pool
	epoch      int64
	schema     string
	checkpoint string
	verified   bool
	revision   int64
}

func (r CertificateRecoveryReadiness) ValidateFor(source *pgxpool.Pool) error {
	if !r.verified || source == nil || r.source != source || r.epoch < 1 || r.schema == "" || !canonicalID(r.checkpoint) {
		return recovery.ErrHeld
	}
	return nil
}
func (r CertificateRecoveryReadiness) CertificateRevision() int64 { return r.revision }
func (r CertificateRecoveryReadiness) Epoch() int64               { return r.epoch }
func (r CertificateRecoveryReadiness) SchemaDigest() string       { return r.schema }
func (r CertificateRecoveryReadiness) CheckpointID() string       { return r.checkpoint }

func NewCertificateRestoreAdapter(target *pgxpool.Pool, codec *recovery.SnapshotCodec, control *recovery.ControlVerifier, journals [4]recovery.EvidenceJournal, assets ...CertificateRecoveryAssets) (*CertificateRestoreAdapter, error) {
	if target == nil || codec == nil || control == nil {
		return nil, recovery.ErrHeld
	}
	for i, j := range journals {
		if j == nil || !reflect.ValueOf(j).Comparable() {
			return nil, recovery.ErrHeld
		}
		v := reflect.ValueOf(j)
		if (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) && v.IsNil() {
			return nil, recovery.ErrHeld
		}
		if _, ok := j.(recovery.JournalInventory); !ok {
			return nil, recovery.ErrHeld
		}
		for k := 0; k < i; k++ {
			if journals[k] == j {
				return nil, recovery.ErrHeld
			}
		}
	}
	a := &CertificateRestoreAdapter{target: target, codec: codec, control: control, journals: journals}
	if len(assets) > 1 {
		return nil, recovery.ErrHeld
	}
	if len(assets) == 1 {
		if assets[0].Objects != nil && certificateDependencyMissing(assets[0].Objects) || assets[0].AttendanceCipher != nil && certificateDependencyMissing(assets[0].AttendanceCipher) {
			return nil, recovery.ErrHeld
		}
		a.objects = assets[0].Objects
		a.attendanceCipher = assets[0].AttendanceCipher
	}
	return a, nil
}

func (a *CertificateRestoreAdapter) ValidateConfiguration() error {
	if a == nil {
		return recovery.ErrHeld
	}
	_, err := NewCertificateRestoreAdapter(a.target, a.codec, a.control, a.journals, CertificateRecoveryAssets{Objects: a.objects, AttendanceCipher: a.attendanceCipher})
	return err
}

func (a *CertificateRestoreAdapter) checkpoint(ctx context.Context, auth recovery.RestoreAuthorization) (recovery.Manifest, recovery.SnapshotPayload, error) {
	if ctx == nil || a == nil || a.target == nil || a.codec == nil || a.control == nil {
		return recovery.Manifest{}, recovery.SnapshotPayload{}, recovery.ErrHeld
	}
	current, err := a.control.Current(ctx)
	r := auth.Contract
	if err != nil || current.Head != r.Hold || auth.Control.Head != current.Head || current.Event.Version != 2 || current.Event.Mode != recovery.Maintenance || current.Event.Binding != r.Binding || current.Event.OperationID != r.OperationID || current.Event.Target != r.Target || current.Event.CheckpointID != r.Checkpoint.ID || current.Event.CheckpointDigest != r.Checkpoint.Digest || time.Now().Before(current.Event.StartedAt) || !time.Now().Before(current.Event.Deadline) {
		return recovery.Manifest{}, recovery.SnapshotPayload{}, recovery.ErrHeld
	}
	m, p, err := a.codec.ReadSnapshot(ctx, r.Checkpoint)
	if err != nil || m.Binding != r.Binding || m.SourceEpoch != r.SourceEpoch || m.SchemaDigest != r.SchemaDigest || !reflect.DeepEqual(p.Ledgers, r.Ledgers) || !reflect.DeepEqual(p.Quarantine, r.Quarantine) {
		return recovery.Manifest{}, recovery.SnapshotPayload{}, recovery.ErrHeld
	}
	want, err := certificateRestoreQuarantineInventory(p)
	if err != nil || !reflect.DeepEqual(want, p.Quarantine) {
		return recovery.Manifest{}, recovery.SnapshotPayload{}, recovery.ErrHeld
	}
	capture, err := a.control.Retained(ctx, m.Control)
	if err != nil || capture.Version != 2 || capture.Binding != m.Binding || capture.OperationID != m.OperationID || capture.Mode != recovery.Maintenance || current.Head.Generation <= m.Control.Generation {
		return recovery.Manifest{}, recovery.SnapshotPayload{}, recovery.ErrHeld
	}
	return m, p, nil
}

func (a *CertificateRestoreAdapter) VerifyRestoreCheckpoint(ctx context.Context, auth recovery.RestoreAuthorization) error {
	_, _, err := a.checkpoint(ctx, auth)
	return err
}

// QuarantineCertificateRestore preserves original delivery identities while making restored work unusable.
func (a *CertificateRestoreAdapter) QuarantineCertificateRestore(ctx context.Context, request recovery.RestoreContract) error {
	if ctx == nil || a == nil || a.control == nil {
		return recovery.ErrHeld
	}
	ctx, cancel := context.WithTimeout(ctx, recovery.RestoreBudget)
	defer cancel()
	control, err := a.control.Current(ctx)
	if err != nil {
		return err
	}
	ctx, stopHold := context.WithDeadline(ctx, control.Event.Deadline)
	defer stopHold()
	auth := recovery.RestoreAuthorization{Control: control, Contract: request}
	m, p, err := a.checkpoint(ctx, auth)
	if err != nil {
		return err
	}
	err = withTxErr(ctx, a.target, func(ctx context.Context, tx pgx.Tx) error {
		epoch, name, err := lockCertificateRecoveryAt(ctx, tx, true)
		if err != nil {
			return err
		}
		if name != request.Target || epoch != m.SourceEpoch {
			return recovery.ErrHeld
		}
		tables, parts, err := certificateRecoveryTablesAt(ctx, tx, true)
		if err != nil {
			return err
		}
		if err = certificateRestoreTablesMatchMode(p, tables, parts, false); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "UPDATE app.certificate_tasks SET state='exhausted' WHERE state IN ('pending','running')"); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "UPDATE app.certificate_grants SET consumed_at=created_at WHERE consumed_at IS NULL"); err != nil {
			return err
		}
		current, err := a.control.Current(ctx)
		if err != nil || current.Head != control.Head || !time.Now().Before(current.Event.Deadline) {
			return recovery.ErrHeld
		}
		return nil
	})
	if err != nil {
		return err
	}
	return recovery.CheckRestoreContract(ctx, a.control, a, a, request)
}

func (a *CertificateRestoreAdapter) CheckRestoreRegistration(ctx context.Context, auth recovery.RestoreAuthorization) error {
	m, p, err := a.checkpoint(ctx, auth)
	if err != nil {
		return err
	}
	var artifacts []certificates.Artifact
	err = withTxErr(ctx, a.target, func(ctx context.Context, tx pgx.Tx) error {
		epoch, name, err := lockCertificateRecoveryAt(ctx, tx, true)
		if err != nil {
			return err
		}
		if name != auth.Contract.Target || epoch != m.SourceEpoch {
			return recovery.ErrHeld
		}
		tables, parts, err := certificateRecoveryTablesAt(ctx, tx, true)
		if err != nil {
			return err
		}
		digest, err := recovery.RegisteredSchemaDigest(tables)
		if err != nil || digest != m.SchemaDigest {
			return recovery.ErrHeld
		}
		if err = certificateRestoreTablesMatch(p, tables, parts); err != nil {
			return err
		}
		h, err := certificateRestoreHistoriesAt(ctx, tx, epoch)
		if err != nil {
			return err
		}
		originals, err := h.originals(ctx)
		if err != nil {
			return err
		}
		for i, records := range p.Evidence {
			if _, err := commandInventoryMembership(originals[i], records.Records, ""); err != nil {
				return err
			}
		}
		artifacts, err = certificateRestoreProjectionProofAt(ctx, tx, h.certificates, a.attendanceCipher)
		return err
	})
	if err != nil {
		return err
	}
	for _, artifact := range artifacts {
		if a.objects == nil {
			return recovery.ErrHeld
		}
		body, err := a.objects.Get(ctx, artifact)
		if err != nil || int64(len(body)) != artifact.Size || certificateHash(body) != artifact.SHA256 {
			return recovery.ErrHeld
		}
	}
	return ctx.Err()
}

func (a *CertificateRestoreAdapter) VerifyRestoreLedger(ctx context.Context, auth recovery.RestoreAuthorization, snapshot recovery.RestoreLedgerSnapshot) error {
	_, p, err := a.checkpoint(ctx, auth)
	if err != nil {
		return err
	}
	index := -1
	for i, want := range p.Ledgers {
		if want == snapshot {
			index = i
		}
	}
	if index < 0 {
		return recovery.ErrHeld
	}
	for pass := 0; pass < 2; pass++ {
		records, err := a.journals[index].(recovery.JournalInventory).ReadInventory(ctx, snapshot.Epoch)
		if err != nil {
			return errors.Join(recovery.ErrHeld, err)
		}
		digest, err := recovery.EvidenceInventoryDigest(recovery.Domain(snapshot.Ledger), snapshot.Epoch, records)
		if err != nil || digest != snapshot.InventoryDigest || !certificateRestoreEvidenceEqual(records, p.Evidence[index].Records) {
			return recovery.ErrHeld
		}
		if err = a.journals[index].Verify(ctx, snapshot.Epoch, cloneCommandEvidence(records)); err != nil {
			return err
		}
	}
	current, err := a.control.Current(ctx)
	if err != nil || current.Head != auth.Contract.Hold {
		return recovery.ErrHeld
	}
	return ctx.Err()
}

func certificateRestoreEvidenceEqual(a, b []recovery.Evidence) bool {
	if len(a) != len(b) {
		return false
	}
	index := map[string]recovery.Evidence{}
	for _, e := range a {
		key := e.OperationID + "/" + e.Stage
		if _, ok := index[key]; ok {
			return false
		}
		index[key] = e
	}
	for _, e := range b {
		if !certificateReadSameEvidence(e, index[e.OperationID+"/"+e.Stage]) {
			return false
		}
	}
	return true
}

func CheckCertificateRecoveryReady(ctx context.Context, source *pgxpool.Pool, a *CertificateRestoreAdapter, r recovery.RestoreContract) (CertificateRecoveryReadiness, error) {
	var zero CertificateRecoveryReadiness
	if ctx == nil || source == nil || a == nil || source == a.target {
		return zero, recovery.ErrHeld
	}
	ctx, cancel := context.WithTimeout(ctx, recovery.RestoreBudget)
	defer cancel()
	if err := recovery.CheckRestoreContract(ctx, a.control, a, a, r); err != nil {
		return zero, err
	}
	control, err := a.control.Current(ctx)
	if err != nil {
		return zero, err
	}
	ctx, stopHold := context.WithDeadline(ctx, control.Event.Deadline)
	defer stopHold()
	_, snapshot, err := a.checkpoint(ctx, recovery.RestoreAuthorization{Control: control, Contract: r})
	if err != nil {
		return zero, err
	}
	var sourceName, targetName string
	if err := source.QueryRow(ctx, "SELECT current_database()").Scan(&sourceName); err != nil {
		return zero, err
	}
	if err := a.target.QueryRow(ctx, "SELECT current_database()").Scan(&targetName); err != nil {
		return zero, err
	}
	if sourceName == targetName {
		return zero, recovery.ErrHeld
	}
	var epoch int64
	var schema string
	checkSource := func() error {
		return withTxErr(ctx, source, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			epoch, _, err = lockCertificateRecoveryAt(ctx, tx, false)
			if err != nil {
				return err
			}
			if epoch != r.SourceEpoch {
				return recovery.ErrHeld
			}
			tables, parts, err := certificateRecoveryTablesAt(ctx, tx, true)
			if err != nil {
				return err
			}
			schema, err = recovery.RegisteredSchemaDigest(tables)
			if err != nil || schema != r.SchemaDigest {
				return recovery.ErrHeld
			}
			if err = certificateRestoreCompareTables(snapshot, tables, parts, false, true); err != nil {
				return err
			}
			h, err := certificateRestoreHistoriesAt(ctx, tx, epoch)
			if err != nil {
				return err
			}
			originals, err := h.originals(ctx)
			if err != nil {
				return err
			}
			for i, records := range snapshot.Evidence {
				if _, err = commandInventoryMembership(originals[i], records.Records, ""); err != nil {
					return err
				}
			}
			if _, err = certificateRestoreProjectionProofAt(ctx, tx, h.certificates, a.attendanceCipher); err != nil {
				return err
			}
			return nil
		})
	}
	if err = checkSource(); err != nil {
		return zero, err
	}
	if err = recovery.CheckRestoreContract(ctx, a.control, a, a, r); err != nil {
		return zero, err
	}
	if err = checkSource(); err != nil {
		return zero, err
	}
	current, err := a.control.Current(ctx)
	if err != nil || current.Head != r.Hold || !time.Now().Before(current.Event.Deadline) || ctx.Err() != nil {
		return zero, recovery.ErrHeld
	}
	return CertificateRecoveryReadiness{source: source, epoch: epoch, schema: schema, checkpoint: r.Checkpoint.ID, verified: true, revision: r.Ledgers[3].Revision}, nil
}

func certificateRestoreHistoriesAt(ctx context.Context, tx pgx.Tx, epoch int64) (restoreSourceHistories, error) {
	h := restoreSourceHistories{security: securityHistory{Epoch: epoch}, financial: financialHistory{Epoch: epoch}, live: liveHistory{Epoch: epoch}, certificates: certificateHistory{Epoch: epoch}}
	if err := tx.QueryRow(ctx, "SELECT (SELECT revision FROM app.financial_guard WHERE singleton),(SELECT revision FROM app.live_guard WHERE singleton),(SELECT revision FROM app.certificate_guard WHERE singleton)").Scan(&h.financial.Revision, &h.live.Revision, &h.certificates.Revision); err != nil {
		return h, err
	}
	queries := []string{"SELECT " + boundedSecurityColumns + " FROM app.security_operations ORDER BY id LIMIT 501", "SELECT " + boundedFinancialColumns + " FROM app.financial_operations ORDER BY id LIMIT 501", "SELECT " + liveColumns + " FROM app.live_operations ORDER BY id LIMIT 501", "SELECT " + commandCertificateColumns + " FROM app.certificate_operations ORDER BY id LIMIT 501"}
	for i, query := range queries {
		rows, err := tx.Query(ctx, query)
		if err != nil {
			return h, err
		}
		for rows.Next() {
			switch i {
			case 0:
				o, e := scanSecurityOriginal(rows)
				err = e
				h.security.Originals = append(h.security.Originals, o)
			case 1:
				o, e := scanFinancial(rows)
				err = e
				h.financial.Operations = append(h.financial.Operations, o)
			case 2:
				o, e := scanLive(rows)
				err = e
				h.live.Operations = append(h.live.Operations, o)
			case 3:
				o, e := commandCertificateOriginal(rows)
				err = e
				h.certificates.Operations = append(h.certificates.Operations, o)
			}
			if err != nil {
				rows.Close()
				return h, err
			}
		}
		if err = rows.Err(); err != nil {
			rows.Close()
			return h, err
		}
		rows.Close()
	}
	for _, o := range h.live.Operations {
		if o.Kind == "media_visibility" || o.Kind == "media_remove" {
			if err := mediaPublicationOriginalAt(ctx, tx, o); err != nil {
				return h, err
			}
		}
	}
	counted, err := certificateCountedHistoryAt(ctx, tx)
	if err != nil {
		return h, err
	}
	h.certificates.Counted = &counted
	if err = validateCertificateCountedHistory(h.certificates); err != nil {
		return h, err
	}
	_, err = h.originals(ctx)
	return h, err
}

func certificateRestoreJoined(table recovery.TableImage, parts []recovery.BinaryFieldPart) ([][]recovery.Cell, error) {
	rows := make([][]recovery.Cell, len(table.Rows))
	index := map[string][]recovery.BinaryFieldPart{}
	for _, part := range parts {
		key := part.MetadataDigest + "/" + part.Column
		index[key] = append(index[key], part)
	}
	for i, row := range table.Rows {
		var selected []recovery.BinaryFieldPart
		for _, cell := range row {
			if cell.Binary != nil {
				selected = append(selected, index[cell.Binary.MetadataDigest+"/"+cell.Binary.Column]...)
			}
		}
		var err error
		rows[i], err = recovery.JoinBinaryFields(table.Schema, row, selected)
		if err != nil {
			return nil, err
		}
	}
	return rows, nil
}

func certificateRestoreQuarantinePair(t recovery.TableImage, want, got []recovery.Cell, required bool) ([]recovery.Cell, []recovery.Cell, error) {
	left, right := slices.Clone(want), slices.Clone(got)
	columns := map[string]int{}
	for i, c := range t.Schema.Columns {
		columns[c.Name] = i
	}
	switch t.Schema.Name {
	case "certificate_tasks":
		i := columns["state"]
		state := left[i].Text
		if state == "pending" || state == "running" {
			if required && right[i].Text != "exhausted" || !required && right[i].Text != state && right[i].Text != "exhausted" {
				return nil, nil, recovery.ErrHeld
			}
			left[i] = right[i]
		}
	case "certificate_grants":
		i, created := columns["consumed_at"], columns["created_at"]
		if left[i].Null {
			if required && right[i] != left[created] || !required && !right[i].Null && right[i] != left[created] {
				return nil, nil, recovery.ErrHeld
			}
			left[i] = right[i]
		}
	}
	return left, right, nil
}

func certificateRestoreTablesMatch(p recovery.SnapshotPayload, tables []recovery.TableImage, parts []recovery.BinaryFieldPart) error {
	return certificateRestoreTablesMatchMode(p, tables, parts, true)
}

func certificateRestoreTablesMatchMode(p recovery.SnapshotPayload, tables []recovery.TableImage, parts []recovery.BinaryFieldPart, quarantined bool) error {
	return certificateRestoreCompareTables(p, tables, parts, quarantined, false)
}
func certificateRestoreCompareTables(p recovery.SnapshotPayload, tables []recovery.TableImage, parts []recovery.BinaryFieldPart, quarantined, exact bool) error {
	if len(p.Tables) != len(tables) {
		return recovery.ErrHeld
	}
	for i, want := range p.Tables {
		actual := tables[i]
		if !reflect.DeepEqual(want.Schema, actual.Schema) || len(want.Rows) != len(actual.Rows) {
			return fmt.Errorf("recovery table %s changed: %w", want.Schema.Name, recovery.ErrHeld)
		}
		left, err := certificateRestoreJoined(want, p.BinaryParts)
		if err != nil {
			return err
		}
		right, err := certificateRestoreJoined(actual, parts)
		if err != nil {
			return err
		}
		index := map[string][]recovery.Cell{}
		for _, row := range left {
			key, err := recovery.TableRowKey(want.Schema, row)
			if err != nil {
				return err
			}
			index[key] = row
		}
		for _, row := range right {
			key, err := recovery.TableRowKey(actual.Schema, row)
			if err != nil {
				return err
			}
			original, ok := index[key]
			if !ok {
				return recovery.ErrHeld
			}
			delete(index, key)

			if !exact {
				original, row, err = certificateRestoreQuarantinePair(want, original, row, quarantined)
				if err != nil {
					return err
				}
			}
			if !reflect.DeepEqual(original, row) {
				return fmt.Errorf("recovery rows %s changed: %w", want.Schema.Name, recovery.ErrHeld)
			}
		}
	}
	return nil
}

func certificateRestoreQuarantineInventory(p recovery.SnapshotPayload) ([]recovery.QuarantinedRecord, error) {
	result := []recovery.QuarantinedRecord{}
	for _, table := range p.Tables {
		if table.Schema.Name != "certificate_tasks" && table.Schema.Name != "certificate_grants" {
			continue
		}
		rows, err := certificateRestoreJoined(table, p.BinaryParts)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			key, err := recovery.TableRowKey(table.Schema, row)
			if err != nil {
				return nil, err
			}
			body, err := recovery.Canonical(row, recovery.MaxSnapshotBytes)
			if err != nil {
				return nil, err
			}
			classification := "restored_job"
			for i, column := range table.Schema.Columns {
				if table.Schema.Name == "certificate_tasks" && column.Name == "state" && row[i].Text == "running" {
					classification = "restored_lease"
				}
			}
			if table.Schema.Name == "certificate_grants" {
				classification = "restored_grant"
			}
			result = append(result, recovery.QuarantinedRecord{Source: table.Schema.Name, Key: recovery.DigestBytes([]byte(key)), Digest: recovery.DigestBytes(body), Classification: classification})
		}
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].Source+"\x00"+result[i].Key < result[j].Source+"\x00"+result[j].Key
	})
	return result, nil
}

// CaptureCertificateRecovery retains a bounded, stable cut and independently checks all receipt inventories.
func CaptureCertificateRecovery(ctx context.Context, pool *pgxpool.Pool, journals [4]recovery.EvidenceJournal, m recovery.Manifest, ciphers ...identity.TokenCipher) (recovery.Manifest, recovery.SnapshotPayload, error) {
	var p recovery.SnapshotPayload
	if ctx == nil || pool == nil || m.Version != 2 || len(ciphers) > 1 || len(ciphers) == 1 && certificateDependencyMissing(ciphers[0]) {
		return m, p, recovery.ErrHeld
	}
	var cipher identity.TokenCipher
	if len(ciphers) == 1 {
		cipher = ciphers[0]
	}
	ctx, cancel := context.WithTimeout(ctx, recovery.CaptureBudget)
	defer cancel()
	err := withTxErr(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		epoch, _, err := lockCertificateRecoveryAt(ctx, tx, true)
		if err != nil {
			return err
		}
		if epoch != m.SourceEpoch {
			return recovery.ErrHeld
		}
		p = recovery.SnapshotPayload{Version: 2, Tables: []recovery.TableImage{}, Evidence: []recovery.DomainEvidence{}, Quarantine: []recovery.QuarantinedRecord{}, BinaryParts: []recovery.BinaryFieldPart{}, Ledgers: []recovery.RestoreLedgerSnapshot{}}
		p.Tables, p.BinaryParts, err = certificateRecoveryTablesAt(ctx, tx, true)
		if err != nil {
			return err
		}
		m.SchemaDigest, err = recovery.RegisteredSchemaDigest(p.Tables)
		if err != nil {
			return err
		}
		h, err := certificateRestoreHistoriesAt(ctx, tx, epoch)
		if err != nil {
			return err
		}
		if _, err = certificateRestoreProjectionProofAt(ctx, tx, h.certificates, cipher); err != nil {
			return err
		}
		var source [4]restoreSourceJournal
		for i, j := range journals {
			var ok bool
			source[i], ok = j.(restoreSourceJournal)
			if !ok {
				return recovery.ErrHeld
			}
		}
		if _, err = readRestoreSourceInventory(ctx, h, source); err != nil {
			return err
		}
		originals, err := h.originals(ctx)
		if err != nil {
			return err
		}
		revisions := []int64{1, h.financial.Revision, h.live.Revision, h.certificates.Revision}
		m.Members = []recovery.Membership{}
		m.Coverage = []recovery.Coverage{}
		for i, domain := range []recovery.Domain{recovery.Security, recovery.Finance, recovery.Live, recovery.Certificate} {
			records, err := source[i].ReadInventory(ctx, epoch)
			if err != nil {
				return err
			}
			if _, err = commandInventoryMembership(originals[i], records, ""); err != nil {
				return err
			}
			digest, err := recovery.EvidenceInventoryDigest(domain, epoch, records)
			if err != nil {
				return err
			}
			reserved := 0
			if domain == recovery.Certificate {
				if err = tx.QueryRow(ctx, "SELECT coalesce(sum(reserved_operations),0) FROM app.certificate_capacity_reservations").Scan(&reserved); err != nil {
					return err
				}
			}
			if domain == recovery.Live {
				if err = tx.QueryRow(ctx, "SELECT coalesce(sum(r.operations-(SELECT count(*) FROM app.live_capacity_charges c WHERE c.reservation_id=r.id)),0) FROM app.live_capacity_reservations r").Scan(&reserved); err != nil {
					return err
				}
			}
			p.Evidence = append(p.Evidence, recovery.DomainEvidence{Domain: domain, Records: records})
			p.Ledgers = append(p.Ledgers, recovery.RestoreLedgerSnapshot{Ledger: recovery.RestoreLedger(domain), Epoch: epoch, Revision: revisions[i], Operations: len(originals[i]), Receipts: len(records), ReservedOperations: reserved, ReservedReceipts: 2 * reserved, InventoryDigest: digest})
			for n, o := range originals[i] {
				m.Members = append(m.Members, recovery.Membership{Domain: domain, OperationID: o.id, Kind: o.kind, SourceEpoch: epoch, Sequence: int64(n + 1), IntentDigest: recovery.DigestBytes(o.intent), AppliedDigest: recovery.DigestBytes(o.receipt)})
			}
		}
		p.Quarantine, err = certificateRestoreQuarantineInventory(p)
		if err != nil {
			return err
		}
		for i, domain := range []recovery.Domain{recovery.Security, recovery.Finance, recovery.Live, recovery.Certificate} {
			digest, err := recovery.SnapshotCoverageDigest(p, domain)
			if err != nil {
				return err
			}
			m.Coverage = append(m.Coverage, recovery.Coverage{Domain: domain, Version: 1, State: recovery.Covered, Revision: revisions[i], Digest: digest})
		}
		m.Retention.Digest, err = recovery.SnapshotRetentionDigest(p)
		if err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, "SELECT pg_current_snapshot()::text").Scan(&m.SQLCut); err != nil {
			return err
		}
		return p.Validate(m)
	})
	if err != nil {
		return recovery.Manifest{}, recovery.SnapshotPayload{}, err
	}
	return m, p, nil
}

var _ recovery.RestoreContractProofs = (*CertificateRestoreAdapter)(nil)
var _ recovery.RestoreRegistrationAuthority = (*CertificateRestoreAdapter)(nil)

func certificateRestoreProjectionProofAt(ctx context.Context, tx pgx.Tx, h certificateHistory, cipher identity.TokenCipher) ([]certificates.Artifact, error) {
	source := &AttendanceStore{cipher: cipher}
	finalizations := 0
	acceptances := 0
	expectedTasks := map[string]string{}
	task := func(id, source string) error {
		if _, ok := expectedTasks[id]; ok {
			return recovery.ErrHeld
		}
		expectedTasks[id] = source
		return nil
	}
	for _, o := range h.Operations {
		if o.State != "confirmed" {
			return nil, recovery.ErrHeld
		}

		intent, err := decodeCommandCertificateIntent(o)
		if err != nil {
			return nil, err
		}
		if intent.CapacityGraph != nil {
			if err = (&CertificateStore{}).checkCertificateTaskInventoryAt(ctx, tx, h, o, false); err != nil {
				return nil, fmt.Errorf("retained task inventory: %w", err)
			}
		}
		var result certificateResult
		if certificateDecode(o.Result, &result) != nil {
			return nil, recovery.ErrHeld
		}
		if result.Error != "" {
			continue
		}
		in, err := certificateConfirmedCandidate(o)
		if err != nil {
			return nil, err
		}
		switch o.Kind {
		case "finalize":
			f, err := loadCertificateFinalization(ctx, tx, o.ID)
			if err != nil {
				return nil, err
			}
			if hash, err := certificates.CurriculumHash(f.BatchID, f.Classes); err != nil || hash != f.CurriculumSHA256 {
				return nil, recovery.ErrHeld
			}
			for _, class := range f.Classes {
				publication, ref, err := source.publicationAt(ctx, tx, class.Journal.OperationID)
				if err != nil || ref != class.Journal || publication.ClassID != class.ClassID || publication.LogicalClassID != class.LogicalClassID || publication.BatchID != class.BatchID || publication.Disposition != string(class.Kind) || publication.ManifestSHA256 != class.SourceManifestSHA256 {
					return nil, recovery.ErrHeld
				}
				manifest, hash, err := source.manifestAt(ctx, tx, publication.ManifestID)
				if err != nil || hash != class.SourceManifestSHA256 || manifest.Class.ClassRevision != class.ClassRevision {
					return nil, recovery.ErrHeld
				}
			}
			if err = task(o.ID, o.ID); err != nil {
				return nil, err
			}
			finalizations++
		case "evaluate":
			var candidate certificateEvaluation
			if certificateDecode(in.Candidate, &candidate) != nil {
				return nil, recovery.ErrHeld
			}
			for _, child := range candidate.Tasks {
				if err = task(child.ID, o.ID); err != nil {
					return nil, err
				}
			}
			if candidate.Acceptance == nil {
				continue
			}
			a := candidate.Acceptance
			f, err := loadCertificateFinalization(ctx, tx, a.FinalizationID)
			if err != nil {
				return nil, err
			}
			purchase, err := certificatePurchaseAt(ctx, tx, a.Enrollment.OrderID, a.Enrollment.BatchID)
			if err != nil || purchase != a.Enrollment {
				return nil, recovery.ErrHeld
			}
			for _, want := range a.Refs {
				got, body, err := source.evaluationAt(ctx, tx, want.EvaluationID)
				if err != nil || got != want || !body.Evaluation.Final {
					return nil, fmt.Errorf("retained attendance evaluation: %w", errors.Join(err, recovery.ErrHeld))
				}
			}
			computed, err := certificates.Accept(a.ID, purchase, f, a.Refs, a.Fence)
			if err != nil || !bytes.Equal(certificateJSON(computed), certificateJSON(a)) {
				return nil, recovery.ErrHeld
			}
			var raw, hash []byte
			var family, student, batch, order, finalization, status string
			if err = tx.QueryRow(ctx, "SELECT family_id,student_id,batch_id,order_id,finalization_id,outcome,body,body_hash FROM app.certificate_acceptances WHERE id=$1", o.ID).Scan(&family, &student, &batch, &order, &finalization, &status, &raw, &hash); err != nil {
				return nil, err
			}
			if family != candidate.FamilyID || student != purchase.StudentID || batch != purchase.BatchID || order != purchase.OrderID || finalization != f.ID || status != string(a.Outcome.Status) || !bytes.Equal(raw, certificateJSON(a)) || !bytes.Equal(hash, hashBytes(raw)) {
				return nil, recovery.ErrHeld
			}
			if candidate.IssueID != "" {
				if _, err = loadCertificate(ctx, tx, candidate.IssueID); err != nil {
					return nil, err
				}
				var policy string
				if err = tx.QueryRow(ctx, "SELECT retention_policy FROM app.certificate_issues WHERE id=$1", candidate.IssueID).Scan(&policy); err != nil || policy != candidate.Approval.RetentionPolicy {
					return nil, recovery.ErrHeld
				}
			}
			acceptances++
		case "reissue", "correct_name":
			var candidate certificateCorrection
			if certificateDecode(in.Candidate, &candidate) != nil {
				return nil, recovery.ErrHeld
			}
			if err = task(certificateTaskID(o.ID, "replacement", candidate.FamilyID), o.ID); err != nil {
				return nil, err
			}
		case "render_reserve", "render":
			table, column := "certificate_render_digests", "artifact"
			if o.Kind == "render" {
				table, column = "certificate_artifacts", "body"
			}
			var raw []byte
			if err = tx.QueryRow(ctx, "SELECT "+column+" FROM app."+table+" WHERE operation_id=$1", o.ID).Scan(&raw); err != nil || !bytes.Equal(raw, in.Candidate) {
				return nil, recovery.ErrHeld
			}
		}
	}
	tasks, err := tx.Query(ctx, "SELECT id FROM app.certificate_tasks ORDER BY id LIMIT 501")
	if err != nil {
		return nil, err
	}
	var taskIDs []string
	for tasks.Next() {
		var id string
		if err = tasks.Scan(&id); err != nil {
			tasks.Close()
			return nil, err
		}
		taskIDs = append(taskIDs, id)
	}
	err = tasks.Err()
	tasks.Close()
	if err != nil || len(taskIDs) != len(expectedTasks) {
		return nil, recovery.ErrHeld
	}
	for _, id := range taskIDs {
		t, err := loadCertificateTask(ctx, tx, id)
		if err != nil || t.Source != expectedTasks[id] {
			return nil, recovery.ErrHeld
		}
	}
	var actualFinalizations, actualAcceptances int
	if err := tx.QueryRow(ctx, "SELECT (SELECT count(*) FROM app.certificate_finalizations),(SELECT count(*) FROM app.certificate_acceptances)").Scan(&actualFinalizations, &actualAcceptances); err != nil {
		return nil, err
	}
	if finalizations != actualFinalizations || acceptances != actualAcceptances {
		return nil, recovery.ErrHeld
	}
	rows, err := tx.Query(ctx, "SELECT id FROM app.certificate_issues ORDER BY id LIMIT 501")
	if err != nil {
		return nil, err
	}
	var issues []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		issues = append(issues, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(issues) > recovery.MaxActiveOperations {
		return nil, recovery.ErrHeld
	}
	for _, id := range issues {
		if _, err = loadCertificate(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	rows, err = tx.Query(ctx, "SELECT issue_id,operation_id,body,body_hash FROM app.certificate_artifacts ORDER BY issue_id LIMIT 501")
	if err != nil {
		return nil, err
	}
	type row struct {
		issue, operation string
		raw, hash        []byte
	}
	var artifacts []row
	for rows.Next() {
		var a row
		if err = rows.Scan(&a.issue, &a.operation, &a.raw, &a.hash); err != nil {
			rows.Close()
			return nil, err
		}
		artifacts = append(artifacts, a)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(artifacts) > recovery.MaxActiveOperations {
		return nil, recovery.ErrHeld
	}
	result := []certificates.Artifact{}
	for _, a := range artifacts {
		var artifact certificates.Artifact
		if certificateDecode(a.raw, &artifact) != nil || artifact.Validate() != nil || artifact.IssueID != a.issue || !bytes.Equal(hashBytes(a.raw), a.hash) {
			return nil, recovery.ErrHeld
		}
		operation, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", a.operation))
		if err != nil || operation.Kind != "render" {
			return nil, recovery.ErrHeld
		}
		candidate, err := certificateConfirmedCandidate(operation)
		if err != nil || !bytes.Equal(candidate.Candidate, a.raw) {
			return nil, recovery.ErrHeld
		}
		issue, err := loadCertificate(ctx, tx, a.issue)
		if err != nil || artifact.OperationID != issue.OperationID || artifact.SnapshotSHA256 != certificateHash(certificateJSON(issue.Snapshot)) {
			return nil, recovery.ErrHeld
		}

		var reserved []byte
		var reserveID string
		if err = tx.QueryRow(ctx, "SELECT artifact,operation_id FROM app.certificate_render_digests WHERE issue_id=$1", a.issue).Scan(&reserved, &reserveID); err != nil || !bytes.Equal(reserved, a.raw) {
			return nil, recovery.ErrHeld
		}
		reserve, err := scanCertificateOperation(tx.QueryRow(ctx, "SELECT "+certificateOperationColumns+" FROM app.certificate_operations WHERE id=$1", reserveID))
		if err != nil || reserve.Kind != "render_reserve" {
			return nil, recovery.ErrHeld
		}
		reserveCandidate, err := certificateConfirmedCandidate(reserve)
		if err != nil || !bytes.Equal(reserveCandidate.Candidate, reserved) {
			return nil, recovery.ErrHeld
		}

		result = append(result, artifact)
	}
	return result, nil
}
