package runtimecfg

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcquirePIDFileAndLogger(t *testing.T) {
	dir := t.TempDir()
	pidPath := filepath.Join(dir, "app.pid")

	cleanup, err := AcquirePIDFile(pidPath, "TestApp")
	if err != nil {
		t.Fatalf("AcquirePIDFile: %v", err)
	}
	if _, err := AcquirePIDFile(pidPath, "TestApp"); err == nil || !strings.Contains(err.Error(), "TestApp") {
		t.Fatalf("expected second acquire to fail with app name, got %v", err)
	}
	cleanup()

	cleanup2, err := AcquirePIDFile(pidPath, "TestApp")
	if err != nil {
		t.Fatalf("re-acquire after cleanup: %v", err)
	}
	cleanup2()

	var buf bytes.Buffer
	log := NewLogger("json", "debug", &buf)
	log.Debug("hello", "k", "v")
	if slog.Default() != log {
		t.Fatal("expected NewLogger to set slog.Default()")
	}
	if !strings.Contains(buf.String(), `"msg":"hello"`) {
		t.Fatalf("expected JSON log line, got %q", buf.String())
	}
}
