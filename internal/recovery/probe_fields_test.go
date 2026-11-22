package recovery

import (
	"bytes"
	"encoding/hex"
	"testing"
)

func probeRow(t *testing.T, data []byte) (TableSchema, []Cell) {
	t.Helper()
	s := TableSchema{Version: 1, Name: "media_source_progress", Domain: Live, PrimaryKey: []string{"id"}, ConstraintDigest: DigestBytes([]byte("constraints"))}
	names := []string{"id", "task_id", "candidate_operation_id", "kind", "chunk_kind", "chunk_count", "total_bytes", "part_number", "body", "body_sha256"}
	types := []ColumnType{TextColumn, UUIDColumn, UUIDColumn, TextColumn, TextColumn, IntColumn, IntColumn, IntColumn, BytesColumn, BytesColumn}
	values := []string{DigestBytes([]byte("id")), "3904b686-34fd-473b-8dfa-c7d10f858782", "5710f7f1-96dd-4cab-ad61-c41583c75a16", "probe_evidence", "evidence", "1", "1048576", "0", `\x` + hex.EncodeToString(data), `\x` + DigestBytes(data)}
	row := make([]Cell, len(names))
	for i, n := range names {
		s.Columns = append(s.Columns, Column{n, types[i], false})
		row[i].Text = values[i]
	}
	return s, row
}
func TestRecoveryProbeFieldExactRoundTrip(t *testing.T) {
	data := bytes.Repeat([]byte{39}, 1<<20)
	schema, row := probeRow(t, data)
	logical, parts, err := SplitProbeField(schema, row)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != 2 {
		t.Fatal("expected two bounded parts", len(parts))
	}
	if _, err = Canonical(logical, MaxRowBytes); err != nil {
		t.Fatal("logical row exceeds original bound", err)
	}
	for _, p := range parts {
		if _, err = Canonical(p, MaxChunkBytes); err != nil {
			t.Fatal(err)
		}
	}
	if err = (TableImage{Schema: schema, Rows: [][]Cell{logical}}).Validate(); err != nil {
		t.Fatal(err)
	}
	got, err := JoinProbeField(schema, logical, parts)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := Canonical(row, 4<<20)
	actual, _ := Canonical(got, 4<<20)
	if !bytes.Equal(actual, want) {
		t.Fatal("original field or metadata changed")
	}
}
func TestRecoveryProbeFieldRejectsTamperMissingOrderAndUnknown(t *testing.T) {
	for _, mode := range []string{"missing", "reorder", "tamper", "metadata", "unknown", "oversize", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			data := bytes.Repeat([]byte{39}, 1<<20)
			schema, row := probeRow(t, data)
			if mode == "unknown" {
				row[3].Text = "unregistered"
				if _, _, err := SplitProbeField(schema, row); err == nil {
					t.Fatal("unknown large field accepted")
				}
				return
			}
			if mode == "oversize" {
				row[8].Text += "00"
				if _, _, err := SplitProbeField(schema, row); err == nil {
					t.Fatal("oversize field accepted")
				}
				return
			}
			logical, parts, err := SplitProbeField(schema, row)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "missing":
				parts = parts[:1]
			case "reorder":
				parts[0], parts[1] = parts[1], parts[0]
			case "tamper":
				parts[0].Data[0] ^= 1
			case "metadata":
				logical[4].Text = "proof"
			case "duplicate":
				parts[1] = parts[0]
			}
			if _, err := JoinProbeField(schema, logical, parts); err == nil {
				t.Fatal("accepted", mode)
			}
		})
	}
}
