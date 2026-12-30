package payments

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var cashfreeOrderID = regexp.MustCompile(`^[A-Za-z0-9_-]{3,45}$`)
var cashfreeNumericID = regexp.MustCompile(`^[1-9][0-9]{0,39}$`)
var cashfreeDecimal = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]{1,2})?$`)

func cashfreePaise(value any) (int64, error) {
	number, ok := value.(json.Number)
	if !ok || len(number) > 64 || !cashfreeDecimal.MatchString(string(number)) {
		return 0, ErrInvalidProviderResponse
	}
	rat, ok := new(big.Rat).SetString(string(number))
	if !ok {
		return 0, ErrInvalidProviderResponse
	}
	rat.Mul(rat, big.NewRat(100, 1))
	if !rat.IsInt() || !rat.Num().IsInt64() || rat.Sign() < 0 || rat.Num().Int64() > 9000000000000000 {
		return 0, ErrInvalidProviderResponse
	}
	return rat.Num().Int64(), nil
}

func cashfreeRupees(paise int64) json.Number {
	return json.Number(fmt.Sprintf("%d.%02d", paise/100, paise%100))
}

func cashfreeMoney(obj map[string]any, amount, currency string) (Money, error) {
	n, err := cashfreePaise(obj[amount])
	m := Money{AmountPaise: n, Currency: str(obj, currency)}
	if err != nil || !validMoney(m) {
		return Money{}, ErrInvalidProviderResponse
	}
	return m, nil
}

func cashfreeTime(obj map[string]any, key string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, str(obj, key))
	if err != nil || t.Year() < 2000 || t.Year() > 9999 {
		return time.Time{}, ErrInvalidProviderResponse
	}
	return t.UTC(), nil
}

func cashfreeID(value any) string {
	var s string
	switch v := value.(type) {
	case string:
		s = v
	case json.Number:
		s = string(v)
	}
	if !cashfreeNumericID.MatchString(s) {
		return ""
	}
	return s
}

// Reject duplicate keys so verification and downstream decoding share one interpretation.
func cashfreeJSON(raw []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	v, err := cashfreeValue(d, 0)
	if err != nil {
		return nil, ErrInvalidProviderResponse
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, ErrInvalidProviderResponse
	}
	return v, nil
}

func cashfreeValue(d *json.Decoder, depth int) (any, error) {
	if depth > 32 {
		return nil, ErrInvalidProviderResponse
	}
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch t {
	case json.Delim('{'):
		m := map[string]any{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return nil, err
			}
			k, ok := key.(string)
			if _, exists := m[k]; !ok || exists {
				return nil, ErrInvalidProviderResponse
			}
			v, err := cashfreeValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			m[k] = v
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return nil, ErrInvalidProviderResponse
		}
		return m, nil
	case json.Delim('['):
		a := []any{}
		for d.More() {
			if len(a) >= 10000 {
				return nil, ErrInvalidProviderResponse
			}
			v, err := cashfreeValue(d, depth+1)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return nil, ErrInvalidProviderResponse
		}
		return a, nil
	default:
		if _, ok := t.(json.Delim); ok {
			return nil, ErrInvalidProviderResponse
		}
		return t, nil
	}
}

func cashfreeObject(raw []byte) (map[string]any, error) {
	v, err := cashfreeJSON(raw)
	m, ok := v.(map[string]any)
	if err != nil || !ok {
		return nil, ErrInvalidProviderResponse
	}
	return m, nil
}

func cashfreeArray(raw []byte) ([]map[string]any, error) {
	v, err := cashfreeJSON(raw)
	a, ok := v.([]any)
	if err != nil || !ok {
		return nil, ErrInvalidProviderResponse
	}
	items := make([]map[string]any, 0, len(a))
	for _, v := range a {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, ErrInvalidProviderResponse
		}
		items = append(items, m)
	}
	return items, nil
}

func cashfreeHeader(value string) bool {
	if len(value) == 0 || len(value) > 4096 || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if r < 33 || r > 126 {
			return false
		}
	}
	return true
}

func cashfreeTimestamp(value string) bool {
	if len(value) != 13 || value[0] == '0' {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	n, err := strconv.ParseInt(value, 10, 64)
	return err == nil && n > 0
}
