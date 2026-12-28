//go:build windows

package ovpn

import (
	"runtime"
	"testing"
	"unsafe"
)

func TestShellExecuteInfoSize(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("SHELLEXECUTEINFOW size pinned for windows/amd64")
	}
	if got := unsafe.Sizeof(shellExecuteInfo{}); got != 112 {
		t.Fatalf("sizeof(shellExecuteInfo) = %d, want 112", got)
	}
}
