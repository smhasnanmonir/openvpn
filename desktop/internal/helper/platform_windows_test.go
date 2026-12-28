//go:build windows

package helper

import (
	"os/exec"
	"strings"
	"testing"
)

func TestPlatformRunArgsWindows(t *testing.T) {
	args := platformRunArgs(`C:\helper.exe`, `C:\policy.json`)
	joined := strings.Join(args, " ")
	for _, want := range []string{"--disable-dco", "--block-outside-dns", "--register-dns", "--pull-filter ignore block-outside-dns"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("windows argv missing %q: %v", want, args)
		}
	}
	for _, bad := range []string{"--windows-driver", " tap"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("windows argv still contains %q: %v", bad, args)
		}
	}
}

func TestOpenVPNNotFoundViaEnv(t *testing.T) {
	dir := t.TempDir()
	fake := dir + `\openvpn.exe`
	if err := writeFile(fake, []byte("not really openvpn"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENVPN_DESKTOP_OPENVPN", fake)
	if p, err := findOpenVPN(); err == nil && strings.EqualFold(p, fake) {
		t.Fatalf("OPENVPN_DESKTOP_OPENVPN was honored: %s", p)
	}
}

func TestAfterServiceChildStartJobObject(t *testing.T) {
	cmd := exec.Command("cmd.exe", "/C", "ping", "-n", "10", "127.0.0.1")
	configureServiceChild(cmd)
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start a helper process: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()
	if err := afterServiceChildStart(cmd); err != nil {
		t.Fatalf("assign child to job: %v", err)
	}
}

func TestPrepareRunStopEvent(t *testing.T) {
	stop, args, err := prepareRunStop()
	if err != nil {
		t.Fatal(err)
	}
	defer stop.Close()
	if stop.event == 0 {
		t.Fatal("stop event handle is zero")
	}
	if len(args) != 3 || args[0] != "--service" || args[2] != "0" || !strings.HasPrefix(args[1], "OpenVPNDesktopStop-") {
		t.Fatalf("args = %v", args)
	}
}
