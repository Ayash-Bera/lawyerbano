package documentrender

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"time"
)

type processResult struct {
	stdout, stderr                          []byte
	err                                     error
	started, stdoutOverflow, stderrOverflow bool
}

type boundedWriter struct {
	buffer   bytes.Buffer
	limit    int
	overflow bool
	cancel   context.CancelFunc
}

func (w *boundedWriter) Write(p []byte) (int, error) {
	n := len(p)
	remaining := w.limit - w.buffer.Len()
	if n > remaining {
		_, _ = w.buffer.Write(p[:remaining])
		w.overflow = true
		w.cancel()
		return n, nil
	}
	return w.buffer.Write(p)
}

func execute(ctx context.Context, path string, args []string, input []byte, maxOutput int) processResult {
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &boundedWriter{limit: maxOutput, cancel: cancel}
	stderr := &boundedWriter{limit: 4096, cancel: cancel}
	cmd := exec.CommandContext(child, path, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C"}
	cmd.Stdin = bytes.NewReader(input)
	cmd.Stdout = out
	cmd.Stderr = stderr
	cmd.WaitDelay = 200 * time.Millisecond
	configureProcess(cmd)
	err := cmd.Run()
	finishProcess(cmd)
	return processResult{stdout: out.buffer.Bytes(), stderr: stderr.buffer.Bytes(), err: err, started: cmd.Process != nil, stdoutOverflow: out.overflow, stderrOverflow: stderr.overflow}
}

func (p processResult) failure(ctx context.Context) error {
	if p.stdoutOverflow {
		return fault("E_OUTPUT_SIZE", ErrLimit)
	}
	if p.stderrOverflow {
		return fault("E_STDERR_SIZE", ErrLimit)
	}
	if err := contextFailure(ctx); err != nil {
		return err
	}
	if p.err != nil {
		var status *exec.ExitError
		if !errors.As(p.err, &status) || status.ExitCode() == 125 || status.ExitCode() == 126 || status.ExitCode() == 127 {
			return fault("E_UNAVAILABLE", ErrUnavailable)
		}
		for _, code := range []string{"E_ARGUMENTS", "E_JSON", "E_SCHEMA", "E_INPUT_SIZE", "E_ENVIRONMENT", "E_ASSET", "E_GLYPH", "E_TEXT_FIDELITY", "E_PAGE_LIMIT", "E_OUTPUT_SIZE", "E_RESOURCE", "E_RENDER"} {
			if string(p.stderr) == code+"\n" {
				cause := ErrRender
				switch code {
				case "E_INPUT_SIZE", "E_PAGE_LIMIT", "E_OUTPUT_SIZE", "E_RESOURCE":
					cause = ErrLimit
				case "E_ENVIRONMENT":
					cause = ErrUnavailable
				}
				return fault(code, cause)
			}
		}
		return fault("E_RENDER", ErrRender)
	}
	if len(p.stderr) != 0 {
		return fault("E_STDERR", ErrRender)
	}
	return nil
}
