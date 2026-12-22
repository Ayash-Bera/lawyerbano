package recovery

import (
	"bytes"
	"context"
	"encoding/hex"
	"testing"
)

func certificateSnapshotFixture(t *testing.T) (*SnapshotCodec, *recoveryObjects, Manifest, SnapshotPayload) {
	t.Helper()
	c, objects, m := snapshotFixture(t)
	m.Version = 2
	schema := TableSchema{Version: 2, Name: "certificate_issues", Domain: Certificate, Columns: []Column{{Name: "id", Type: UUIDColumn}, {Name: "snapshot", Type: BytesColumn}}, PrimaryKey: []string{"id"}, ConstraintDigest: DigestBytes([]byte("registered certificate constraints"))}
	row := []Cell{{Text: "55c6696d-bca0-4197-bac1-5c2558989341"}, {Text: `\x` + hex.EncodeToString(bytes.Repeat([]byte{41}, 256<<10))}}
	logical, parts, err := SplitBinaryFields(schema, row)
	if err != nil {
		t.Fatal(err)
	}
	p := SnapshotPayload{Version: 2, Tables: []TableImage{{Schema: schema, Rows: [][]Cell{logical}}}, Evidence: []DomainEvidence{}, Quarantine: []QuarantinedRecord{}, BinaryParts: parts, Ledgers: []RestoreLedgerSnapshot{}}
	m.SchemaDigest, err = RegisteredSchemaDigest(p.Tables)
	if err != nil {
		t.Fatal(err)
	}
	m.Retention.Digest, err = SnapshotRetentionDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	m.Coverage = []Coverage{}
	for _, domain := range []Domain{Security, Finance, Live, Certificate} {
		records := []Evidence{}
		digest, err := EvidenceInventoryDigest(domain, 1, records)
		if err != nil {
			t.Fatal(err)
		}
		p.Evidence = append(p.Evidence, DomainEvidence{Domain: domain, Records: records})
		p.Ledgers = append(p.Ledgers, RestoreLedgerSnapshot{Ledger: RestoreLedger(domain), Epoch: 1, Revision: 1, InventoryDigest: digest})
	}
	for _, domain := range []Domain{Security, Finance, Live, Certificate} {
		digest, err := SnapshotCoverageDigest(p, domain)
		if err != nil {
			t.Fatal(err)
		}
		m.Coverage = append(m.Coverage, Coverage{Domain: domain, Version: 1, State: Covered, Revision: 1, Digest: digest})
	}
	return c, objects, m, p
}

func TestCertificateSnapshotV2RoundTripAndFieldBound(t *testing.T) {
	c, _, m, p := certificateSnapshotFixture(t)
	if _, err := Canonical(p.Tables[0].Rows[0], MaxRowBytes); err != nil {
		t.Fatal("bounded row envelope", err)
	}
	ref, err := c.PublishSnapshot(context.Background(), m, p)
	if err != nil {
		t.Fatal(err)
	}
	got, cut, err := c.ReadSnapshot(context.Background(), ref)
	if err != nil || got.Version != 2 || len(got.Coverage) != 4 {
		t.Fatal(err)
	}
	row, err := JoinBinaryFields(cut.Tables[0].Schema, cut.Tables[0].Rows[0], cut.BinaryParts)
	if err != nil || len(row[1].Text) != 2+2*(256<<10) {
		t.Fatal("lost full certificate snapshot", err)
	}
	oversize := []Cell{{Text: row[0].Text}, {Text: `\x` + hex.EncodeToString(make([]byte, (256<<10)+1))}}
	if _, _, err = SplitBinaryFields(cut.Tables[0].Schema, oversize); err == nil {
		t.Fatal("raised document ceiling")
	}
	legacy := cut.Tables[0].Schema
	legacy.Version = 1
	if _, _, err = SplitBinaryFields(legacy, row); err == nil {
		t.Fatal("silently extended legacy row protocol")
	}
}

func TestCertificateSnapshotV2RejectsIncompleteCut(t *testing.T) {
	for _, name := range []string{"missing part", "extra part", "tampered part", "wrong row", "wrong schema", "missing domain", "retention", "unbound field"} {
		t.Run(name, func(t *testing.T) {
			c, _, m, p := certificateSnapshotFixture(t)
			switch name {
			case "missing part":
				p.BinaryParts = p.BinaryParts[1:]
			case "extra part":
				p.BinaryParts = append(p.BinaryParts, p.BinaryParts[0])
			case "tampered part":
				p.BinaryParts[0].Data[0] ^= 1
			case "wrong row":
				p.Tables[0].Rows[0][0].Text = "bf3b0954-9361-47fc-b362-b9f7ea880be6"
			case "wrong schema":
				p.Tables[0].Schema.ConstraintDigest = DigestBytes([]byte("changed trigger"))
			case "missing domain":
				m.Coverage = m.Coverage[:3]
			case "retention":
				m.Retention.Digest = DigestBytes([]byte("other retention"))
			case "unbound field":
				p.BinaryParts[0].Column = "other"
			}
			if _, err := c.PublishSnapshot(context.Background(), m, p); err == nil {
				t.Fatal("accepted", name)
			}
		})
	}
}

func TestCertificateSnapshotRequiresExplicitV2Coverage(t *testing.T) {
	c, _, m, p := certificateSnapshotFixture(t)
	m.Version = 1
	if _, err := c.PublishSnapshot(context.Background(), m, p); err == nil {
		t.Fatal("certificate payload published as legacy")
	}
	o, v, _, event := controlFixture(t)
	event.Version = 2
	event.Scopes = []Domain{Security, Finance, Live, Certificate}
	if _, err := o.Advance(context.Background(), event, event.StartedAt); err != nil {
		t.Fatal(err)
	}
	got, err := v.Current(context.Background())
	if err != nil || got.Event.Version != 2 {
		t.Fatal(err)
	}
	event.Version = 1
	if event.validate() == nil {
		t.Fatal("legacy control covered certificate implicitly")
	}
}

func TestCertificateSnapshotRetainedFieldBounds(t *testing.T) {
	for _, tc := range []struct {
		table, column string
		limit         int
	}{
		{"certificate_issues", "snapshot", 256 << 10}, {"document_allocations", "snapshot", 256 << 10},
		{"attendance_page_candidates", "raw_ciphertext", (1 << 20) + 28}, {"live_webhook_receipts", "raw_ciphertext", (1 << 20) + 28},
		{"media_work_requests", "body", 4 << 20}, {"media_work_requests", "claim_body", 4 << 20}, {"media_work_requests", "result_body", 4 << 20},
		{"media_work_claims", "body", 4 << 20}, {"media_work_results", "body", 4 << 20}, {"media_source_progress", "body", 4 << 20},
		{"media_ingest_steps", "body", 4 << 20}, {"media_ingest_selections", "body", 4 << 20},
		{"attendance_command_candidates", "body", 16 << 20}, {"attendance_manifests", "body", 16 << 20},
		{"other_table", "body", 128 << 10},
	} {
		t.Run(tc.table+"."+tc.column, func(t *testing.T) {
			schema := TableSchema{Version: 2, Name: tc.table, Domain: Live, Columns: []Column{{Name: "id", Type: UUIDColumn}, {Name: tc.column, Type: BytesColumn}}, PrimaryKey: []string{"id"}, ConstraintDigest: DigestBytes([]byte("registered SQL bound"))}
			row := []Cell{{Text: "55c6696d-bca0-4197-bac1-5c2558989341"}, {Text: `\x` + hex.EncodeToString(bytes.Repeat([]byte{41}, tc.limit))}}
			logical, parts, err := SplitBinaryFields(schema, row)
			if err != nil {
				t.Fatal("at SQL bound", err)
			}
			if _, err = Canonical(logical, MaxRowBytes); err != nil {
				t.Fatal("row envelope", err)
			}
			joined, err := JoinBinaryFields(schema, logical, parts)
			if err != nil || joined[1].Text != row[1].Text {
				t.Fatal("retained field changed", err)
			}
			row[1].Text += "00"
			if _, _, err = SplitBinaryFields(schema, row); err == nil {
				t.Fatal("exceeded existing field ceiling")
			}
		})
	}
}
