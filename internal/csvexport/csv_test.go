package csvexport

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

type sourceFunc func(context.Context) ([]Cell, error)

func (f sourceFunc) Next(ctx context.Context) ([]Cell, error) { return f(ctx) }

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
func rows(values ...[]Cell) Source {
	index := 0
	return sourceFunc(func(context.Context) ([]Cell, error) {
		if index == len(values) {
			return nil, io.EOF
		}
		r := values[index]
		index++
		return r, nil
	})
}
func limits() Limits { return Limits{MaxRows: 100, MaxColumns: 8, MaxCellBytes: 1024, MaxBytes: 10000} }

func TestWriteProtectsUntrustedHeadersAndText(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"=1+1", "'=1+1"}, {" +SUM(A1)", "' +SUM(A1)"}, {"-42", "'-42"}, {"@lookup", "'@lookup"}, {"\tplain", "'\tplain"}, {"\rplain", "'\rplain"}, {"\nplain", "'\nplain"}, {" \u2003\u00a0=1", "' \u2003\u00a0=1"}, {" \t ", "' \t "}, {"safe", "safe"}, {"\u2003safe", "\u2003safe"}, {"safe\tinside", "safe\tinside"}, {"", ""}, {"a,b\n\"quoted\"", "a,b\n\"quoted\""},
	} {
		t.Run(tc.input, func(t *testing.T) {
			var out bytes.Buffer
			result, err := Write(context.Background(), &out, []string{tc.input}, rows([]Cell{{Text, tc.input}}), limits())
			if err != nil || result.Rows != 1 || result.Bytes != int64(out.Len()) {
				t.Fatalf("result=%+v err=%v", result, err)
			}
			reader := csv.NewReader(&out)
			reader.FieldsPerRecord = 1
			got, err := reader.ReadAll()
			if err != nil || !reflect.DeepEqual(got, [][]string{{tc.want}, {tc.want}}) {
				t.Fatalf("got=%q err=%v want=%q", got, err, tc.want)
			}
		})
	}
}

func TestWriteProtectsBOMAndFullWidthFormulaPrefixes(t *testing.T) {
	for _, marker := range []string{"=", "+", "-", "@", "＝", "＋", "－", "＠"} {
		for _, prefix := range []string{"", "\ufeff", "\u2003\u00a0", "\ufeff\u2003", "\u2003\ufeff"} {
			value := prefix + marker + "1"
			t.Run(value, func(t *testing.T) {
				var out bytes.Buffer
				result, err := Write(context.Background(), &out, []string{value}, rows([]Cell{{Text, value}}), limits())
				wantRecord := "'" + value + "\n"
				if err != nil || result.Rows != 1 || result.Bytes != int64(out.Len()) || out.String() != wantRecord+wantRecord {
					t.Fatalf("raw output=%q result=%+v err=%v want=%q", out.String(), result, err, wantRecord+wantRecord)
				}
			})
		}
	}
	for _, value := range []string{"\ufeffsafe", "\u2003\ufeffsafe", "text＝1", "safe\ufeff=1", "\ufeff"} {
		var out bytes.Buffer
		_, err := Write(context.Background(), &out, []string{value}, rows([]Cell{{Text, value}}), limits())
		if err != nil {
			t.Fatal(err)
		}
		got, err := csv.NewReader(&out).ReadAll()
		if err != nil || !reflect.DeepEqual(got, [][]string{{value}, {value}}) {
			t.Fatalf("benign=%q output=%q err=%v", value, got, err)
		}
	}
}

func TestWritePreservesCanonicalIntegerExtremes(t *testing.T) {
	for _, value := range []string{"0", "1", "-1", "9223372036854775807", "-9223372036854775808"} {
		var out bytes.Buffer
		result, err := Write(context.Background(), &out, []string{"number"}, rows([]Cell{{Integer, value}}), limits())
		if err != nil || result.Rows != 1 || out.String() != "number\n"+value+"\n" {
			t.Fatalf("value=%q output=%q result=%+v err=%v", value, out.String(), result, err)
		}
	}
	for _, value := range []string{"", "+1", "01", "-01", "-0", "1.0", "1e3", " 1", "1 ", "9223372036854775808", "-9223372036854775809", "=1", "١"} {
		var out bytes.Buffer
		result, err := Write(context.Background(), &out, []string{"number"}, rows([]Cell{{Integer, value}}), limits())
		if !errors.Is(err, ErrInvalid) || result.Rows != 0 || out.String() != "number\n" {
			t.Fatalf("invalid=%q output=%q result=%+v err=%v", value, out.String(), result, err)
		}
	}
}

func TestWriteValidatesWholeRecordBeforeOutput(t *testing.T) {
	for _, tc := range []struct {
		name string
		row  []Cell
		err  error
	}{
		{"NUL", []Cell{{Text, "good"}, {Text, "bad\x00"}}, ErrInvalid}, {"invalid UTF8", []Cell{{Text, "good"}, {Text, string([]byte{0xff})}}, ErrInvalid}, {"unknown kind", []Cell{{Text, "good"}, {Kind("raw"), "=1"}}, ErrInvalid}, {"width", []Cell{{Text, "good"}}, ErrInvalid}, {"cell bytes", []Cell{{Text, "good"}, {Text, strings.Repeat("界", 342)}}, ErrLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			result, err := Write(context.Background(), &out, []string{"a", "b"}, rows(tc.row), limits())
			if !errors.Is(err, tc.err) || result.Rows != 0 || out.String() != "a,b\n" || result.Bytes != 4 {
				t.Fatalf("output=%q result=%+v err=%v", out.String(), result, err)
			}
		})
	}
	for _, header := range []string{"bad\x00", string([]byte{0xff})} {
		var out bytes.Buffer
		if result, err := Write(context.Background(), &out, []string{header}, rows(), limits()); !errors.Is(err, ErrInvalid) || result != (Result{}) || out.Len() != 0 {
			t.Fatalf("header result=%+v err=%v", result, err)
		}
	}
	var out bytes.Buffer
	result, err := Write(context.Background(), &out, []string{"标题"}, rows([]Cell{{Text, "法律"}}), limits())
	if err != nil || out.String() != "标题\n法律\n" || result.Rows != 1 {
		t.Fatalf("unicode result=%+v err=%v", result, err)
	}
}

func TestWriteEnforcesLimitsIncludingEncodedOutput(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Limits)
	}{
		{"zero rows", func(l *Limits) { l.MaxRows = 0 }}, {"row cap", func(l *Limits) { l.MaxRows = 10001 }}, {"zero columns", func(l *Limits) { l.MaxColumns = 0 }}, {"column cap", func(l *Limits) { l.MaxColumns = 65 }}, {"zero cell", func(l *Limits) { l.MaxCellBytes = 0 }}, {"cell cap", func(l *Limits) { l.MaxCellBytes = 16385 }}, {"zero bytes", func(l *Limits) { l.MaxBytes = 0 }}, {"byte cap", func(l *Limits) { l.MaxBytes = 16*1024*1024 + 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := limits()
			tc.change(&l)
			var out bytes.Buffer
			if _, err := Write(context.Background(), &out, []string{"h"}, rows(), l); !errors.Is(err, ErrInvalid) || out.Len() != 0 {
				t.Fatalf("err=%v bytes=%d", err, out.Len())
			}
		})
	}
	for _, max := range []int64{5, 6} {
		l := limits()
		l.MaxBytes = max
		var out bytes.Buffer
		result, err := Write(context.Background(), &out, []string{"h"}, rows([]Cell{{Text, "abc"}}), l)
		if max == 5 {
			if !errors.Is(err, ErrLimit) || result != (Result{0, 2}) || out.String() != "h\n" {
				t.Fatalf("limit result=%+v err=%v", result, err)
			}
		} else if err != nil || result != (Result{1, 6}) {
			t.Fatalf("boundary result=%+v err=%v", result, err)
		}
	}
	l := limits()
	l.MaxRows = 1
	for _, count := range []int{1, 2} {
		data := [][]Cell{{{Text, "abc"}}}
		if count == 2 {
			data = append(data, []Cell{{Text, "extra"}})
		}
		var out bytes.Buffer
		result, err := Write(context.Background(), &out, []string{"h"}, rows(data...), l)
		if result != (Result{1, 6}) || (count == 1 && err != nil) || (count == 2 && !errors.Is(err, ErrLimit)) {
			t.Fatalf("rows=%d result=%+v err=%v", count, result, err)
		}
	}
	l = limits()
	l.MaxCellBytes = 1
	l.MaxBytes = 5
	var out bytes.Buffer
	if result, err := Write(context.Background(), &out, []string{"h"}, rows([]Cell{{Text, "="}}), l); err != nil || result != (Result{1, 5}) || out.String() != "h\n'=\n" {
		t.Fatalf("guard budget result=%+v err=%v", result, err)
	}
	l = limits()
	l.MaxColumns = 1
	out.Reset()
	if _, err := Write(context.Background(), &out, []string{"one", "two"}, rows(), l); !errors.Is(err, ErrLimit) || out.Len() != 0 {
		t.Fatal("header column limit")
	}
	for _, max := range []int64{6, 7} {
		l = limits()
		l.MaxBytes = max
		out.Reset()
		result, err := Write(context.Background(), &out, []string{"h"}, rows([]Cell{{Text, `"`}}), l)
		if max == 6 {
			if !errors.Is(err, ErrLimit) || result != (Result{0, 2}) || out.String() != "h\n" {
				t.Fatalf("quoted limit result=%+v err=%v", result, err)
			}
		} else if err != nil || result != (Result{1, 7}) || out.String() != "h\n\"\"\"\"\n" {
			t.Fatalf("quoted boundary result=%+v err=%v", result, err)
		}
	}
}

func TestWriteRejectsMissingInputsWithoutOutput(t *testing.T) {
	var out bytes.Buffer
	for _, run := range []func() (Result, error){
		func() (Result, error) { return Write(nil, &out, []string{"h"}, rows(), limits()) },
		func() (Result, error) { return Write(context.Background(), nil, []string{"h"}, rows(), limits()) },
		func() (Result, error) { return Write(context.Background(), &out, []string{"h"}, nil, limits()) },
		func() (Result, error) { return Write(context.Background(), &out, nil, rows(), limits()) },
	} {
		if result, err := run(); !errors.Is(err, ErrInvalid) || result != (Result{}) || out.Len() != 0 {
			t.Fatalf("result=%+v err=%v", result, err)
		}
	}
}

func TestWriteReportsActualPartialOutputAndSourceFailure(t *testing.T) {
	failure := errors.New("fixture failure")
	for _, tc := range []struct {
		name    string
		n       int
		err     error
		wantErr error
		rows    int
	}{
		{"partial error", 2, failure, failure, 0}, {"short nil", 2, nil, io.ErrShortWrite, 0}, {"full error", 4, failure, failure, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			var out bytes.Buffer
			writer := writerFunc(func(p []byte) (int, error) {
				calls++
				if calls == 1 {
					return out.Write(p)
				}
				out.Write(p[:tc.n])
				return tc.n, tc.err
			})
			result, err := Write(context.Background(), writer, []string{"h"}, rows([]Cell{{Text, "abc"}}), limits())
			if !errors.Is(err, tc.wantErr) || result.Rows != tc.rows || result.Bytes != int64(2+tc.n) || out.Len() != int(result.Bytes) || calls != 2 {
				t.Fatalf("result=%+v err=%v calls=%d", result, err, calls)
			}
		})
	}
	calls := 0
	var out bytes.Buffer
	source := sourceFunc(func(context.Context) ([]Cell, error) {
		calls++
		if calls == 1 {
			return []Cell{{Text, "abc"}}, nil
		}
		return nil, failure
	})
	result, err := Write(context.Background(), &out, []string{"h"}, source, limits())
	if !errors.Is(err, failure) || result != (Result{1, 6}) {
		t.Fatalf("source result=%+v err=%v", result, err)
	}
}

func TestWriteChecksCancellationBeforeReadsAndRecordWrites(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	calls := 0
	source := sourceFunc(func(context.Context) ([]Cell, error) { calls++; return nil, io.EOF })
	if result, err := Write(ctx, &out, []string{"h"}, source, limits()); !errors.Is(err, context.Canceled) || result != (Result{}) || calls != 0 || out.Len() != 0 {
		t.Fatalf("initial result=%+v err=%v", result, err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	out.Reset()
	calls = 0
	source = sourceFunc(func(context.Context) ([]Cell, error) { calls++; cancel(); return []Cell{{Text, "abc"}}, nil })
	if result, err := Write(ctx, &out, []string{"h"}, source, limits()); !errors.Is(err, context.Canceled) || result != (Result{0, 2}) || calls != 1 || out.String() != "h\n" {
		t.Fatalf("after read result=%+v err=%v", result, err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	defer cancel()
	out.Reset()
	calls = 0
	writer := writerFunc(func(p []byte) (int, error) { n, err := out.Write(p); cancel(); return n, err })
	source = sourceFunc(func(context.Context) ([]Cell, error) { calls++; return nil, io.EOF })
	if result, err := Write(ctx, writer, []string{"h"}, source, limits()); !errors.Is(err, context.Canceled) || result != (Result{0, 2}) || calls != 0 {
		t.Fatalf("before read result=%+v err=%v", result, err)
	}
}
