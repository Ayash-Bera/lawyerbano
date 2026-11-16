package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const pdf = "%PDF-1.7\n1 0 obj\n<< /Type /Catalog >>\nendobj\nxref\n0 2\n0000000000 65535 f \n0000000009 00000 n \ntrailer\n<< /Size 2 /Root 1 0 R >>\nstartxref\n45\n%%EOF\n"

func main() {
	if len(os.Args) == 3 && os.Args[1] == "-c" {
		data, err := os.ReadFile("/opt/renderer/src/lawyerbano_renderer/manifest.json")
		if err != nil {
			os.Exit(2)
		}
		_, _ = os.Stdout.Write(data)
		return
	}
	if len(os.Args) != 3 || os.Args[1] != "-m" || os.Args[2] != "lawyerbano_renderer" {
		os.Exit(3)
	}
	var input struct {
		Mode string `json:"mode"`
	}
	if json.NewDecoder(os.Stdin).Decode(&input) != nil {
		os.Exit(4)
	}
	switch input.Mode {
	case "hang":
		for {
			time.Sleep(time.Second)
		}
	case "stdout-overflow":
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("x"), 10*1024*1024+1))
	case "stderr-overflow":
		_, _ = os.Stderr.Write(bytes.Repeat([]byte("x"), 4097))
	case "nonzero":
		_, _ = io.WriteString(os.Stdout, pdf)
		fmt.Fprintln(os.Stderr, "E_GLYPH")
		os.Exit(1)
	case "nonzero-empty":
		_, _ = io.WriteString(os.Stdout, pdf)
		os.Exit(1)
	case "stderr":
		_, _ = io.WriteString(os.Stdout, pdf)
		fmt.Fprintln(os.Stderr, "warning-private-text")
	case "malformed":
		_, _ = io.WriteString(os.Stdout, "%PDF-1.7\n%%EOF\n")
	case "profile":
		if os.Getuid() != 65532 || os.Getgid() != 65532 {
			os.Exit(5)
		}
		for path, want := range map[string]string{"/sys/fs/cgroup/memory.max": "536870912", "/sys/fs/cgroup/pids.max": "32", "/sys/fs/cgroup/cpu.max": "100000 100000"} {
			data, err := os.ReadFile(path)
			if err != nil || strings.TrimSpace(string(data)) != want {
				os.Exit(6)
			}
		}
		status, _ := os.ReadFile("/proc/self/status")
		if !bytes.Contains(status, []byte("NoNewPrivs:\t1")) || !bytes.Contains(status, []byte("CapEff:\t0000000000000000")) {
			os.Exit(7)
		}
		if err := os.WriteFile("/unexpected", nil, 0600); err == nil {
			os.Exit(8)
		}
		if err := os.WriteFile("/tmp/allowed", nil, 0600); err != nil {
			os.Exit(9)
		}
		mounts, _ := os.ReadFile("/proc/mounts")
		found := false
		for _, line := range strings.Split(string(mounts), "\n") {
			fields := strings.Fields(line)
			if len(fields) > 3 && fields[1] == "/tmp" {
				found = strings.Contains(fields[3], "noexec") && strings.Contains(fields[3], "nosuid") && strings.Contains(fields[3], "nodev") && strings.Contains(fields[3], "size=65536k")
			}
		}
		if !found {
			os.Exit(10)
		}
		interfaces, _ := os.ReadDir("/sys/class/net")
		for _, entry := range interfaces {
			if entry.Name() != "lo" {
				os.Exit(11)
			}
		}
		_, _ = io.WriteString(os.Stdout, pdf)
	default:
		_, _ = io.WriteString(os.Stdout, pdf)
	}
}
