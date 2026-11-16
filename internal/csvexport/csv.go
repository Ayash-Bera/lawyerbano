package csvexport

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Kind string

const (
	Text    Kind = "text"
	Integer Kind = "integer"
)

type Cell struct {
	Kind  Kind
	Value string
}
type Source interface {
	Next(context.Context) ([]Cell, error)
}
type Limits struct {
	MaxRows, MaxColumns, MaxCellBytes int
	MaxBytes                          int64
}
type Result struct {
	Rows  int
	Bytes int64
}

var (
	ErrInvalid = errors.New("invalid CSV export input")
	ErrLimit   = errors.New("CSV export limit exceeded")
)

// Write does not own authorization or storage. Any failed output must be discarded.
func Write(ctx context.Context, out io.Writer, headers []string, source Source, limits Limits) (Result, error) {
	result := Result{}
	if ctx == nil || out == nil || source == nil || len(headers) == 0 || limits.MaxRows < 1 || limits.MaxRows > 10000 || limits.MaxColumns < 1 || limits.MaxColumns > 64 || limits.MaxCellBytes < 1 || limits.MaxCellBytes > 16384 || limits.MaxBytes < 1 || limits.MaxBytes > 16<<20 {
		return result, ErrInvalid
	}
	if len(headers) > limits.MaxColumns {
		return result, ErrLimit
	}
	if err := ctx.Err(); err != nil {
		return result, fmt.Errorf("CSV export canceled: %w", err)
	}
	header := make([]Cell, len(headers))
	for i, value := range headers {
		header[i] = Cell{Kind: Text, Value: value}
	}
	encoded, err := encodeRecord(header, limits)
	if err != nil {
		return result, err
	}
	emit := func(record []byte, data bool) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("CSV export canceled: %w", err)
		}
		if int64(len(record)) > limits.MaxBytes-result.Bytes {
			return ErrLimit
		}
		n, err := out.Write(record)
		if n < 0 || n > len(record) {
			return fmt.Errorf("CSV writer returned invalid byte count: %w", ErrInvalid)
		}
		result.Bytes += int64(n)
		if n == len(record) && data {
			result.Rows++
		}
		if err != nil {
			return fmt.Errorf("CSV export write: %w", err)
		}
		if n != len(record) {
			return fmt.Errorf("CSV export write: %w", io.ErrShortWrite)
		}
		return nil
	}
	if err := emit(encoded, false); err != nil {
		return result, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return result, fmt.Errorf("CSV export canceled: %w", err)
		}
		cells, err := source.Next(ctx)
		if canceled := ctx.Err(); canceled != nil {
			return result, fmt.Errorf("CSV export canceled: %w", canceled)
		}
		if errors.Is(err, io.EOF) {
			return result, nil
		}
		if err != nil {
			return result, fmt.Errorf("CSV export read: %w", err)
		}
		if result.Rows >= limits.MaxRows {
			return result, ErrLimit
		}
		if len(cells) != len(headers) {
			return result, ErrInvalid
		}
		encoded, err = encodeRecord(cells, limits)
		if err != nil {
			return result, err
		}
		if err := emit(encoded, true); err != nil {
			return result, err
		}
	}
}

func encodeRecord(cells []Cell, limits Limits) ([]byte, error) {
	fields := make([]string, len(cells))
	for i, cell := range cells {
		if len(cell.Value) > limits.MaxCellBytes {
			return nil, ErrLimit
		}
		if !utf8.ValidString(cell.Value) || strings.ContainsRune(cell.Value, 0) {
			return nil, ErrInvalid
		}
		switch cell.Kind {
		case Text:
			fields[i] = protectText(cell.Value)
		case Integer:
			value, err := strconv.ParseInt(cell.Value, 10, 64)
			if err != nil || strconv.FormatInt(value, 10) != cell.Value {
				return nil, ErrInvalid
			}
			fields[i] = cell.Value
		default:
			return nil, ErrInvalid
		}
	}
	var buffer bytes.Buffer
	writer := csv.NewWriter(&buffer)
	if err := writer.Write(fields); err != nil {
		return nil, fmt.Errorf("CSV record encode: %w", err)
	}
	writer.Flush()
	if err := writer.Error(); err != nil {
		return nil, fmt.Errorf("CSV record encode: %w", err)
	}
	// The standard writer's single empty field becomes a blank line that readers skip.
	if len(fields) == 1 && fields[0] == "" {
		return []byte("\"\"\n"), nil
	}
	return buffer.Bytes(), nil
}

func protectText(value string) string {
	for _, r := range value {
		// Spreadsheet import can consume a leading BOM before interpreting the cell.
		if r == '\ufeff' {
			continue
		}
		if unicode.IsSpace(r) {
			if r == '\t' || r == '\r' || r == '\n' {
				return "'" + value
			}
			continue
		}
		if r == '=' || r == '+' || r == '-' || r == '@' || r == '＝' || r == '＋' || r == '－' || r == '＠' {
			return "'" + value
		}
		break
	}
	return value
}
