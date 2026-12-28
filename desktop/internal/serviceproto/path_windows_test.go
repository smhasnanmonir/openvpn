//go:build windows

package serviceproto

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestSaveRejectsJunctionParent(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "junction")
	if out, err := exec.Command("cmd", "/C", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Skipf("cannot create a junction in this environment: %v: %s", err, out)
	}
	token, _ := NewToken()
	path := filepath.Join(link, "sub", "service.json")
	if err := Save(path, Config{Addr: ListenAddr, Token: token}); err == nil {
		t.Fatal("Save followed a junction in the config path")
	}
	if _, err := os.Stat(filepath.Join(target, "sub")); err == nil {
		t.Fatal("Save created a directory through the junction")
	}
}
