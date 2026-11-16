//go:build !linux

package documentrender

import "os/exec"

func configureProcess(cmd *exec.Cmd) {}

func finishProcess(cmd *exec.Cmd) {}
