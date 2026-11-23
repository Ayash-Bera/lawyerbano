package config

import (
	"fmt"
	"strconv"
	"time"
)

type Operations struct {
	RecorderCapacity    int
	RecorderTimeout     time.Duration
	QueueSampleInterval time.Duration
}

func parseOperations(get func(string) string) (Operations, error) {
	values := []struct {
		key              string
		value, low, high int
	}{
		{"OPERATIONS_RECORDER_CAPACITY", 64, 1, 256},
		{"OPERATIONS_RECORDER_TIMEOUT_MS", 2000, 1, 5000},
		{"OPERATIONS_QUEUE_SAMPLE_INTERVAL_MS", 5000, 1000, 60000},
	}
	for i := range values {
		v := &values[i]
		raw := get(v.key)
		if raw == "" {
			continue
		}
		valid := true
		for _, c := range raw {
			valid = valid && c >= '0' && c <= '9'
		}
		n, err := strconv.Atoi(raw)
		if !valid || err != nil || n < v.low || n > v.high {
			return Operations{}, fmt.Errorf("%s must be an integer between %d and %d", v.key, v.low, v.high)
		}
		v.value = n
	}
	return Operations{RecorderCapacity: values[0].value, RecorderTimeout: time.Duration(values[1].value) * time.Millisecond, QueueSampleInterval: time.Duration(values[2].value) * time.Millisecond}, nil
}
