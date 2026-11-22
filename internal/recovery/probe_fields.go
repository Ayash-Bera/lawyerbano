package recovery

import (
	"bytes"
	"encoding/hex"
	"strconv"
)

const MaxProbeFieldBytes = 1 << 20
const MaxProbePartBytes = 512 << 10

type ProbePartRef struct {
	Index  int    `json:"index"`
	Bytes  int    `json:"bytes"`
	Digest string `json:"digest"`
}
type ProbeFieldRef struct {
	Version        int            `json:"version"`
	MetadataDigest string         `json:"metadata_digest"`
	Bytes          int            `json:"bytes"`
	Digest         string         `json:"digest"`
	Parts          []ProbePartRef `json:"parts"`
}
type ProbeFieldPart struct {
	Version        int    `json:"version"`
	MetadataDigest string `json:"metadata_digest"`
	Index          int    `json:"index"`
	Data           []byte `json:"data"`
}

func probeColumns(schema TableSchema, row []Cell) (map[string]int, error) {
	if schema.Name != "media_source_progress" || schema.Version != 1 || schema.Domain != Live || len(row) != len(schema.Columns) {
		return nil, ErrHeld
	}
	columns := map[string]int{}
	for i, c := range schema.Columns {
		if _, ok := columns[c.Name]; ok {
			return nil, ErrHeld
		}
		columns[c.Name] = i
	}
	for _, name := range []string{"id", "task_id", "candidate_operation_id", "kind", "chunk_kind", "chunk_count", "total_bytes", "part_number", "body", "body_sha256"} {
		i, ok := columns[name]
		if !ok || row[i].Null {
			return nil, ErrHeld
		}
	}
	body := columns["body"]
	if schema.Columns[body].Type != BytesColumn {
		return nil, ErrHeld
	}
	kind, chunk := row[columns["kind"]].Text, row[columns["chunk_kind"]].Text
	count, e1 := strconv.Atoi(row[columns["chunk_count"]].Text)
	part, e2 := strconv.Atoi(row[columns["part_number"]].Text)
	total, e3 := strconv.Atoi(row[columns["total_bytes"]].Text)
	if e1 != nil || e2 != nil || e3 != nil || count < 1 || count > 8 || part < 0 || part >= count || total < 1 || total > 8*MaxProbeFieldBytes {
		return nil, ErrHeld
	}
	if kind == "probe_descriptor" {
		if chunk != "selected_delivery" && chunk != "local_presentation" {
			return nil, ErrHeld
		}
	} else if kind == "probe_evidence" {
		if count != 1 || part != 0 || (chunk != "evidence" && chunk != "proof" && chunk != "runtime" && chunk != "commitment") {
			return nil, ErrHeld
		}
	} else {
		return nil, ErrHeld
	}
	if !validDigest(row[columns["id"]].Text) || !validID(row[columns["task_id"]].Text) || !validID(row[columns["candidate_operation_id"]].Text) {
		return nil, ErrHeld
	}
	return columns, nil
}
func probeMetadata(schema TableSchema, row []Cell, body int) (string, error) {
	metadata := append([]Cell(nil), row...)
	metadata[body] = Cell{}
	b, err := Canonical(struct {
		Schema TableSchema `json:"schema"`
		Row    []Cell      `json:"row"`
	}{schema, metadata}, MaxRowBytes)
	if err != nil {
		return "", err
	}
	return DigestBytes(b), nil
}
func validateProbeReference(schema TableSchema, row []Cell, body int) error {
	columns, err := probeColumns(schema, row)
	if err != nil || columns["body"] != body {
		return ErrHeld
	}
	c := row[body]
	r := c.Probe
	if r == nil || c.Null || c.Text != "" || r.Version != 1 || r.Bytes < 1 || r.Bytes > MaxProbeFieldBytes || !validDigest(r.Digest) || len(r.Parts) < 1 || len(r.Parts) > 2 || row[columns["body_sha256"]].Text != `\x`+r.Digest {
		return ErrHeld
	}
	meta, err := probeMetadata(schema, row, body)
	if err != nil || meta != r.MetadataDigest {
		return ErrHeld
	}
	total := 0
	for i, p := range r.Parts {
		if p.Index != i || p.Bytes < 1 || p.Bytes > MaxProbePartBytes || !validDigest(p.Digest) || (i < len(r.Parts)-1 && p.Bytes != MaxProbePartBytes) {
			return ErrHeld
		}
		total += p.Bytes
	}
	if total != r.Bytes {
		return ErrHeld
	}
	if row[columns["kind"]].Text == "probe_evidence" && row[columns["total_bytes"]].Text != strconv.Itoa(r.Bytes) {
		return ErrHeld
	}
	return nil
}
func SplitProbeField(schema TableSchema, row []Cell) ([]Cell, []ProbeFieldPart, error) {
	columns, err := probeColumns(schema, row)
	if err != nil {
		return nil, nil, err
	}
	body := columns["body"]
	if row[body].Probe != nil || len(row[body].Text) < 3 || len(row[body].Text) > 2+2*MaxProbeFieldBytes || row[body].Text[:2] != `\x` {
		return nil, nil, ErrHeld
	}
	data, err := hex.DecodeString(row[body].Text[2:])
	if err != nil || len(data) == 0 || len(data) > MaxProbeFieldBytes {
		return nil, nil, ErrHeld
	}
	digest := DigestBytes(data)
	if row[columns["body_sha256"]].Text != `\x`+digest {
		return nil, nil, ErrHeld
	}
	meta, err := probeMetadata(schema, row, body)
	if err != nil {
		return nil, nil, err
	}
	ref := &ProbeFieldRef{Version: 1, MetadataDigest: meta, Bytes: len(data), Digest: digest}
	var parts []ProbeFieldPart
	for offset := 0; offset < len(data); offset += MaxProbePartBytes {
		end := min(offset+MaxProbePartBytes, len(data))
		part := bytes.Clone(data[offset:end])
		i := len(parts)
		parts = append(parts, ProbeFieldPart{1, meta, i, part})
		ref.Parts = append(ref.Parts, ProbePartRef{i, len(part), DigestBytes(part)})
	}
	logical := append([]Cell(nil), row...)
	logical[body] = Cell{Probe: ref}
	if validateProbeReference(schema, logical, body) != nil {
		return nil, nil, ErrHeld
	}
	return logical, parts, nil
}
func JoinProbeField(schema TableSchema, row []Cell, parts []ProbeFieldPart) ([]Cell, error) {
	columns, err := probeColumns(schema, row)
	if err != nil {
		return nil, err
	}
	body := columns["body"]
	if validateProbeReference(schema, row, body) != nil {
		return nil, ErrHeld
	}
	r := row[body].Probe
	if len(parts) != len(r.Parts) {
		return nil, ErrHeld
	}
	data := make([]byte, 0, r.Bytes)
	for i, p := range parts {
		ref := r.Parts[i]
		if p.Version != 1 || p.MetadataDigest != r.MetadataDigest || p.Index != i || len(p.Data) != ref.Bytes || DigestBytes(p.Data) != ref.Digest {
			return nil, ErrHeld
		}
		data = append(data, p.Data...)
	}
	if len(data) != r.Bytes || DigestBytes(data) != r.Digest {
		return nil, ErrHeld
	}
	out := append([]Cell(nil), row...)
	out[body] = Cell{Text: `\x` + hex.EncodeToString(data)}
	return out, nil
}

func ValidateProbeGroups(tables []TableImage, parts ...ProbeFieldPart) error {
	return validateProbePreparationGroups(tables, parts)
}
