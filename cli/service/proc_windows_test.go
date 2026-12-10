//go:build windows

package service

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestDetachedAttrsGiveTheServiceAHiddenConsole(t *testing.T) {
	attrs := detachedAttrs()
	if attrs == nil {
		t.Fatal("detachedAttrs returned nil")
	}
	if attrs.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("creation flags %#x do not include CREATE_NO_WINDOW", attrs.CreationFlags)
	}
	if attrs.CreationFlags&windows.DETACHED_PROCESS != 0 {
		t.Fatalf("creation flags %#x include DETACHED_PROCESS, which suppresses the console CREATE_NO_WINDOW needs", attrs.CreationFlags)
	}
	if attrs.CreationFlags&windows.CREATE_NEW_PROCESS_GROUP == 0 {
		t.Fatalf("creation flags %#x lost CREATE_NEW_PROCESS_GROUP", attrs.CreationFlags)
	}
}
