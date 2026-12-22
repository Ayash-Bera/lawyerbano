package recovery

import (
	"context"
	"slices"
	"sort"
	"strings"
)

const MaxCertificateTables = 256

type SnapshotPayload struct {
	Version     int                     `json:"version"`
	Tables      []TableImage            `json:"tables"`
	Evidence    []DomainEvidence        `json:"evidence"`
	Quarantine  []QuarantinedRecord     `json:"quarantine"`
	BinaryParts []BinaryFieldPart       `json:"binary_parts"`
	Ledgers     []RestoreLedgerSnapshot `json:"ledgers"`
}

func RegisteredSchemaDigest(tables []TableImage) (string, error) {
	schemas := make([]TableSchema, len(tables))
	previous := ""
	for i, t := range tables {
		if t.Schema.Version != 2 || t.Schema.Name <= previous {
			return "", ErrHeld
		}
		previous = t.Schema.Name
		schemas[i] = t.Schema
	}
	b, err := Canonical(schemas, MaxManifestBytes)
	if err != nil {
		return "", err
	}
	return DigestBytes(b), nil
}

func EvidenceInventoryDigest(domain Domain, epoch int64, records []Evidence) (string, error) {
	if !domain.Valid() || epoch < 1 || len(records) > MaxActiveReceipts {
		return "", ErrHeld
	}
	copyRecords := slices.Clone(records)
	sort.Slice(copyRecords, func(i, j int) bool {
		if copyRecords[i].OperationID != copyRecords[j].OperationID {
			return copyRecords[i].OperationID < copyRecords[j].OperationID
		}
		return copyRecords[i].Stage < copyRecords[j].Stage
	})
	previous := ""
	for _, r := range copyRecords {
		key := r.OperationID + "/" + r.Stage
		if !validID(r.OperationID) || !journalName.MatchString(r.Kind) || (r.Stage != "intent" && r.Stage != "applied") || key <= previous || len(r.Body) == 0 || len(r.Body) > MaxRowBytes {
			return "", ErrHeld
		}
		previous = key
	}
	b, err := Canonical(struct {
		Domain  Domain     `json:"domain"`
		Epoch   int64      `json:"epoch"`
		Records []Evidence `json:"records"`
	}{domain, epoch, copyRecords}, MaxSnapshotBytes)
	if err != nil {
		return "", err
	}
	return DigestBytes(b), nil
}

func SnapshotCoverageDigest(p SnapshotPayload, domain Domain) (string, error) {
	var tables []TableImage
	for _, t := range p.Tables {
		if t.Schema.Domain == domain {
			tables = append(tables, t)
		}
	}
	var evidence *DomainEvidence
	var ledger *RestoreLedgerSnapshot
	for i := range p.Evidence {
		if p.Evidence[i].Domain == domain {
			evidence = &p.Evidence[i]
		}
	}
	for i := range p.Ledgers {
		if Domain(p.Ledgers[i].Ledger) == domain {
			ledger = &p.Ledgers[i]
		}
	}
	if evidence == nil || ledger == nil {
		return "", ErrHeld
	}
	b, err := Canonical(struct {
		Tables   []TableImage          `json:"tables"`
		Evidence DomainEvidence        `json:"evidence"`
		Ledger   RestoreLedgerSnapshot `json:"ledger"`
	}{tables, *evidence, *ledger}, MaxSnapshotBytes)
	if err != nil {
		return "", err
	}
	return DigestBytes(b), nil
}

func SnapshotRetentionDigest(p SnapshotPayload) (string, error) {
	tables := []TableImage{}
	for _, t := range p.Tables {
		if t.Schema.Name == "certificate_issues" || t.Schema.Name == "certificate_artifacts" || t.Schema.Name == "certificate_render_digests" || strings.HasPrefix(t.Schema.Name, "media_retention_") || t.Schema.Name == "document_artifacts" {
			tables = append(tables, t)
		}
	}
	b, err := Canonical(tables, MaxSnapshotBytes)
	if err != nil {
		return "", err
	}
	return DigestBytes(b), nil
}

func (p SnapshotPayload) Validate(m Manifest) error {
	if m.Version != 2 || p.Version != 2 || len(p.Tables) == 0 || len(p.Tables) > MaxCertificateTables || len(p.Evidence) != 4 || len(p.Ledgers) != 4 || p.Quarantine == nil {
		return ErrHeld
	}
	digest, err := RegisteredSchemaDigest(p.Tables)
	if err != nil || digest != m.SchemaDigest {
		return ErrHeld
	}
	retention, err := SnapshotRetentionDigest(p)
	if err != nil || m.Retention.Revision < 1 || m.Retention.Digest != retention {
		return ErrHeld
	}
	parts := map[string][]BinaryFieldPart{}
	for _, part := range p.BinaryParts {
		if part.Version != 2 || !validDigest(part.MetadataDigest) || !journalName.MatchString(part.Column) || len(part.Data) == 0 || len(part.Data) > MaxBinaryPartBytes {
			return ErrHeld
		}
		key := part.MetadataDigest + "/" + part.Column
		parts[key] = append(parts[key], part)
	}
	rows := 0
	for _, table := range p.Tables {
		if table.Validate() != nil {
			return ErrHeld
		}
		rows += len(table.Rows)
		if rows > MaxRows {
			return ErrHeld
		}
		seen := map[string]bool{}
		for _, row := range table.Rows {
			key, err := TableRowKey(table.Schema, row)
			if err != nil || seen[key] {
				return ErrHeld
			}
			seen[key] = true
			var selected []BinaryFieldPart
			for _, cell := range row {
				if cell.Binary != nil {
					k := cell.Binary.MetadataDigest + "/" + cell.Binary.Column
					selected = append(selected, parts[k]...)
					delete(parts, k)
				}
			}
			if _, err = JoinBinaryFields(table.Schema, row, selected); err != nil {
				return err
			}
		}
	}
	if len(parts) != 0 {
		return ErrHeld
	}
	memberCount := map[Domain]int{}
	members := map[string]Membership{}
	for _, member := range m.Members {
		members[string(member.Domain)+"/"+member.OperationID] = member
		memberCount[member.Domain]++
	}
	for i, domain := range []Domain{Security, Finance, Live, Certificate} {
		e, l := p.Evidence[i], p.Ledgers[i]
		if e.Domain != domain || Domain(l.Ledger) != domain || l.Epoch != m.SourceEpoch || l.Revision < 1 || l.Operations != memberCount[domain] || l.Receipts != len(e.Records) || l.Receipts != 2*l.Operations || l.ReservedOperations < 0 || l.ReservedReceipts != 2*l.ReservedOperations || (SegmentCapacity{ActiveOperations: l.Operations, ActiveReceipts: l.Receipts, ReservedOperations: l.ReservedOperations, ReservedReceipts: l.ReservedReceipts}).Check() != nil {
			return ErrHeld
		}
		got, err := EvidenceInventoryDigest(domain, m.SourceEpoch, e.Records)
		if err != nil || got != l.InventoryDigest {
			return ErrHeld
		}
		for _, record := range e.Records {
			member, ok := members[string(domain)+"/"+record.OperationID]
			want := member.IntentDigest
			if record.Stage == "applied" {
				want = member.AppliedDigest
			}
			if !ok || member.Kind != record.Kind || DigestBytes(record.Body) != want {
				return ErrHeld
			}
		}
		coverage, err := SnapshotCoverageDigest(p, domain)
		if err != nil || len(m.Coverage) != 4 || m.Coverage[i].Domain != domain || m.Coverage[i].Digest != coverage || m.Coverage[i].State != Covered {
			return ErrHeld
		}
	}
	return nil
}

func TableRowKey(schema TableSchema, row []Cell) (string, error) {
	if len(row) != len(schema.Columns) {
		return "", ErrHeld
	}
	key := []Cell{}
	for _, name := range schema.PrimaryKey {
		found := false
		for i, c := range schema.Columns {
			if c.Name == name {
				if row[i].Null || row[i].Probe != nil {
					return "", ErrHeld
				}
				key = append(key, row[i])
				found = true
			}
		}
		if !found {
			return "", ErrHeld
		}
	}
	b, err := Canonical(key, MaxRowBytes)
	return string(b), err
}

func (c *SnapshotCodec) PublishSnapshot(ctx context.Context, m Manifest, p SnapshotPayload) (CheckpointRef, error) {
	if len(m.Chunks) != 0 || p.Validate(m) != nil {
		return CheckpointRef{}, ErrHeld
	}
	b, err := Canonical(p, MaxSnapshotBytes)
	if err != nil {
		return CheckpointRef{}, err
	}
	for offset := 0; offset < len(b); offset += MaxChunkBytes {
		d, err := c.WriteChunk(ctx, m, len(m.Chunks), b[offset:min(offset+MaxChunkBytes, len(b))])
		if err != nil {
			return CheckpointRef{}, err
		}
		m.Chunks = append(m.Chunks, d)
	}
	return c.Publish(ctx, m)
}

func (c *SnapshotCodec) ReadSnapshot(ctx context.Context, ref CheckpointRef) (Manifest, SnapshotPayload, error) {
	var p SnapshotPayload
	m, err := c.ReadManifest(ctx, ref)
	if err != nil || m.Version != 2 {
		return Manifest{}, p, ErrHeld
	}
	var body []byte
	for _, d := range m.Chunks {
		b, err := c.ReadChunk(ctx, m, d)
		if err != nil {
			return Manifest{}, p, err
		}
		if len(body)+len(b) > MaxSnapshotBytes {
			return Manifest{}, p, ErrHeld
		}
		body = append(body, b...)
	}
	if DecodeCanonical(body, &p, MaxSnapshotBytes) != nil || p.Validate(m) != nil {
		return Manifest{}, SnapshotPayload{}, ErrHeld
	}
	return m, p, nil
}
