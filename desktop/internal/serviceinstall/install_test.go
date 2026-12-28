package serviceinstall

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

func TestNormalizeAndCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "helper")
	if err := os.WriteFile(src, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	user := filepath.Join(dir, "user", "service.json")
	opts, err := normalize(Options{HelperPath: src, UserConfig: user})
	if err != nil {
		t.Fatal(err)
	}
	if opts.HelperPath != src || opts.UserConfig != user || opts.ListenAddr != serviceproto.ListenAddr {
		t.Fatalf("opts = %+v", opts)
	}
	dst := filepath.Join(dir, "installed", "helper")
	if err := copyFile(src, dst, 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o700 {
		t.Fatalf("mode = %o", st.Mode().Perm())
	}
	data, _ := os.ReadFile(dst)
	if string(data) != "binary" {
		t.Fatalf("data = %q", data)
	}
}

func TestEnsureConfigReusesSystemToken(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "system", "service.json")
	user := filepath.Join(dir, "user", "service.json")
	t.Setenv("OPENVPN_DESKTOP_SYSTEM_CONFIG", system)
	opts := Options{UserConfig: user, ListenAddr: serviceproto.ListenAddr}
	first, err := ensureConfig(opts)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ensureConfig(opts)
	if err != nil {
		t.Fatal(err)
	}
	if first.Token != second.Token || first.Addr != second.Addr {
		t.Fatalf("token changed: %+v -> %+v", first, second)
	}
	got, err := serviceproto.Load(user)
	if err != nil {
		t.Fatal(err)
	}
	if got != first {
		t.Fatalf("user config = %+v, want %+v", got, first)
	}
}

func TestEnsureConfigRepairsInvalidSystemFile(t *testing.T) {
	dir := t.TempDir()
	system := filepath.Join(dir, "system", "service.json")
	user := filepath.Join(dir, "user", "service.json")
	t.Setenv("OPENVPN_DESKTOP_SYSTEM_CONFIG", system)
	if err := os.MkdirAll(filepath.Dir(system), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(system, []byte("{bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := ensureConfig(Options{UserConfig: user, ListenAddr: serviceproto.ListenAddr})
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(system); err != nil {
		t.Fatal(err)
	}
}

func TestVersionFile(t *testing.T) {
	dir := t.TempDir()
	if err := writeVersion(dir, "1.2.3"); err != nil {
		t.Fatal(err)
	}
	if got := readVersion(filepath.Join(dir, "helper.version")); got != "1.2.3" {
		t.Fatalf("version = %q", got)
	}
}

func TestParseOtoolDependenciesAndSystemDeps(t *testing.T) {
	sample := `/opt/homebrew/bin/openvpn:
	/opt/homebrew/opt/openssl@3/lib/libssl.3.dylib (compatibility version 3.0.0, current version 3.0.0)
	/usr/lib/libSystem.B.dylib (compatibility version 1.0.0, current version 1319.100.3)
	/System/Library/Frameworks/Security.framework/Versions/A/Security (compatibility version 1.0.0, current version 1.0.0)
	/opt/homebrew/opt/openssl@3/lib/libcrypto.3.dylib (compatibility version 3.0.0, current version 3.0.0)
`
	deps := parseOtoolDependencies(sample)
	want := []string{
		"/opt/homebrew/opt/openssl@3/lib/libssl.3.dylib",
		"/usr/lib/libSystem.B.dylib",
		"/System/Library/Frameworks/Security.framework/Versions/A/Security",
		"/opt/homebrew/opt/openssl@3/lib/libcrypto.3.dylib",
	}
	if len(deps) != len(want) {
		t.Fatalf("deps = %v, want %v", deps, want)
	}
	for i := range want {
		if deps[i] != want[i] {
			t.Fatalf("dep %d = %q, want %q", i, deps[i], want[i])
		}
	}
	if !trustedSystemDep("/usr/lib/libSystem.B.dylib") || !trustedSystemDep("/System/Library/Frameworks/Security.framework/Versions/A/Security") {
		t.Fatal("Apple system dependency was not trusted")
	}
	if trustedSystemDep("/opt/homebrew/lib/libssl.3.dylib") || trustedSystemDep("/usr/local/lib/libcrypto.3.dylib") {
		t.Fatal("user-owned dependency was treated as an Apple system path")
	}
}

func TestParseCodesignDV(t *testing.T) {
	dev := parseCodesignDV(`Executable=/Applications/OpenVPN Desktop.app/Contents/Resources/openvpn-desktop-helper
Identifier=com.smhasnanmonir.openvpndesktop.helper
Signature=valid
Authority=Developer ID Application: Example Corp (TEAM123456)
TeamIdentifier=TEAM123456
`)
	if !dev.isRealDeveloperID() || dev.TeamID != "TEAM123456" || dev.Adhoc {
		t.Fatalf("developer id parse = %+v", dev)
	}
	adhoc := parseCodesignDV(`Executable=/tmp/helper
Signature=adhoc
TeamIdentifier=not set
`)
	if adhoc.isRealDeveloperID() || adhoc.TeamID != "" || !adhoc.Adhoc {
		t.Fatalf("adhoc parse = %+v", adhoc)
	}
	flags := parseCodesignDV("flags=0x20002(adhoc,runtime)\nTeamIdentifier=not set\n")
	if !flags.Adhoc {
		t.Fatalf("flags adhoc not detected: %+v", flags)
	}
}
