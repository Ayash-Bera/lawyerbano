package recovery

import (
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
)

type ColumnType string

const (
	TextColumn      ColumnType = "text"
	UUIDColumn      ColumnType = "uuid"
	BoolColumn      ColumnType = "boolean"
	IntColumn       ColumnType = "integer"
	BigIntColumn    ColumnType = "bigint"
	SmallIntColumn  ColumnType = "smallint"
	BytesColumn     ColumnType = "bytea"
	JSONColumn      ColumnType = "jsonb"
	TimeColumn      ColumnType = "timestamp with time zone"
	DateColumn      ColumnType = "date"
	TextArrayColumn ColumnType = "text[]"
)

func (t ColumnType) Valid() bool {
	switch t {
	case TextColumn, UUIDColumn, BoolColumn, IntColumn, BigIntColumn, SmallIntColumn, BytesColumn, JSONColumn, TimeColumn, DateColumn, TextArrayColumn:
		return true
	}
	return false
}

type Column struct {
	Name     string     `json:"name"`
	Type     ColumnType `json:"type"`
	Nullable bool       `json:"nullable"`
}
type Cell struct {
	Null   bool            `json:"null"`
	Text   string          `json:"text"`
	Probe  *ProbeFieldRef  `json:"probe,omitempty"`
	Binary *BinaryFieldRef `json:"binary,omitempty"`
}
type TableSchema struct {
	Version          int      `json:"version"`
	Name             string   `json:"name"`
	Domain           Domain   `json:"domain"`
	Columns          []Column `json:"columns"`
	PrimaryKey       []string `json:"primary_key"`
	ConstraintDigest string   `json:"constraint_digest"`
}
type TableImage struct {
	Schema TableSchema `json:"schema"`
	Rows   [][]Cell    `json:"rows"`
}
type QuarantinedRecord struct {
	Source         string `json:"source"`
	Key            string `json:"key"`
	Digest         string `json:"digest"`
	Classification string `json:"classification"`
}
type CriticalCut struct {
	Manifest    Manifest            `json:"manifest"`
	Tables      []TableImage        `json:"tables"`
	Evidence    []DomainEvidence    `json:"evidence"`
	Quarantine  []QuarantinedRecord `json:"quarantine"`
	ProbeParts  []ProbeFieldPart    `json:"probe_parts"`
	BinaryParts []BinaryFieldPart   `json:"binary_parts,omitempty"`
}
type DomainEvidence struct {
	Domain  Domain     `json:"domain"`
	Records []Evidence `json:"records"`
}

func (c Cell) Validate(column Column) error {
	if c.Probe != nil || c.Binary != nil {
		return ErrHeld
	}
	if !column.Type.Valid() || len(c.Text) > MaxRowBytes {
		return ErrHeld
	}
	if c.Null {
		if !column.Nullable || c.Text != "" {
			return ErrHeld
		}
		return nil
	}
	switch column.Type {
	case UUIDColumn:
		if !validID(c.Text) {
			return ErrHeld
		}
	case BoolColumn:
		if c.Text != "true" && c.Text != "false" {
			return ErrHeld
		}
	case IntColumn, BigIntColumn, SmallIntColumn:
		bits := 64
		if column.Type == IntColumn {
			bits = 32
		}
		if column.Type == SmallIntColumn {
			bits = 16
		}
		n, err := strconv.ParseInt(c.Text, 10, bits)
		if err != nil || strconv.FormatInt(n, 10) != c.Text {
			return ErrHeld
		}
	case BytesColumn:
		if !strings.HasPrefix(c.Text, `\x`) {
			return ErrHeld
		}
		b, err := hex.DecodeString(c.Text[2:])
		if err != nil || `\x`+hex.EncodeToString(b) != c.Text {
			return ErrHeld
		}
	case JSONColumn:
		if !json.Valid([]byte(c.Text)) {
			return ErrHeld
		}
	case TextArrayColumn:
		if len(c.Text) < 2 || c.Text[0] != '{' || c.Text[len(c.Text)-1] != '}' {
			return ErrHeld
		}
	case TimeColumn, DateColumn:
		if len(c.Text) < 10 || len(c.Text) > 64 {
			return ErrHeld
		}
	}
	return nil
}
func (t TableImage) Validate() error {
	s := t.Schema
	if (s.Version != 1 && s.Version != 2) || !journalName.MatchString(s.Name) || !s.Domain.Valid() || (s.Version == 1 && s.Domain == Certificate) || len(s.Columns) == 0 || len(s.Columns) > 128 || len(s.PrimaryKey) == 0 || len(s.PrimaryKey) > 8 || !validDigest(s.ConstraintDigest) || len(t.Rows) > MaxTableRows {
		return ErrHeld
	}
	seen := map[string]bool{}
	for _, c := range s.Columns {
		if !journalName.MatchString(c.Name) || !c.Type.Valid() || seen[c.Name] {
			return ErrHeld
		}
		seen[c.Name] = true
	}
	for _, key := range s.PrimaryKey {
		if !seen[key] {
			return ErrHeld
		}
	}
	for _, row := range t.Rows {
		if len(row) != len(s.Columns) {
			return ErrHeld
		}
		for i, c := range row {
			if c.Binary != nil {
				if validateBinaryReference(s, row, i) != nil {
					return ErrHeld
				}
				continue
			}
			if c.Probe != nil {
				if validateProbeReference(s, row, i) != nil {
					return ErrHeld
				}
				continue
			}
			if c.Validate(s.Columns[i]) != nil {
				return ErrHeld
			}
		}
		if _, err := Canonical(row, MaxRowBytes); err != nil {
			return err
		}
	}
	return nil
}
