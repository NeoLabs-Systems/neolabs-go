//go:build windows

package runtimecfg

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// HardenProcess is a no-op on Windows where POSIX umasks do not apply.
func HardenProcess() {}

// AcquirePIDFile records the current process PID in path until the returned
// cleanup function runs.
func AcquirePIDFile(path, appName string) (func(), error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("server PID file path is not configured")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("create server state directory: %w", err)
	}
	pid := os.Getpid()
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("write server PID file: %w", err)
	}
	return func() {
		if raw, err := os.ReadFile(path); err == nil && strings.TrimSpace(string(raw)) == strconv.Itoa(pid) {
			_ = os.Remove(path)
		}
	}, nil
}
