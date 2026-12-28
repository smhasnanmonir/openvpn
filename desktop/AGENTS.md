# AGENTS.md — desktop client handoff

> Read this before changing `desktop/`. The Android client has its own handoff
> in [`../android/AGENTS.md`](../android/AGENTS.md); the monorepo overview is in
> [`../AGENTS.md`](../AGENTS.md).

## Status snapshot (2026-12-28)

| Item | Value |
|---|---|
| Product | Production-minded Linux/Windows/macOS OpenVPN client in Go + MyGo native UI |
| Version | 1.0.0 (`mygo.json`) |
| Branch | `feat/desktop-production` (PR #37; android/desktop restructure + desktop app) |
| Unit tests | **All packages pass** (`go test ./... -count=1`); `TestWindowsTokenACLs` skips without elevation; round-2 gates include `-count=10` and `TestFatalFlagsResetOnConnected -count=50` |
| Vet/build | `go vet ./...`, `go build ./...` clean |
| Packaging | `./scripts/build-helpers.sh && go tool mygo build` → Linux binary + `.deb`/`.rpm`/tarball (helper included), Windows NSIS setup (helper included), macOS app/dmg (helper in `Contents/Resources`) |
| Cross-compile | `GOOS=windows/amd64`, `GOOS=darwin/arm64`, `GOOS=linux/arm64` all build clean; helpers for linux/windows/darwin amd64+arm64 are built by `scripts/build-helpers.sh` |
| Live tunnel | **PASS before round-2 helper changes; re-run `sudo ./scripts/test-live-tunnel.sh` pending.** Earlier run: local OpenVPN 2.7 server in a server netns, client in a client netns; TLS 1.3, cert auth, `CONNECTED`, IP `10.8.0.2`, ping through tunnel, counters, redacted logs, clean disconnect |
| Parity additions | System tray (hides on close/minimize when a tray is available), captive-portal probe/pause/sign-in/reconnect, start-at-login (XDG/Run key/LaunchAgent) + auto-connect on launch, Linux per-app split tunneling (cgroup v2 + nftables/policy routing, include/exclude, new-process monitor, DNS resolver pinning), Windows service (named pipe) + macOS launchd helper (Unix socket) with mutual HMAC challenge-response (token never on the wire), one-click helper install, signed `desktop-v*` updates; service protocol v3, profile allowlist + TLS 1.2 floor, static challenge over management, Linux kill-switch lifecycle via `run --cleanup` |
| Headless launch | Xvfb + openbox creates the 1120×800 `"OpenVPN Desktop"` window; MyGo's GL surface makes raw screenshots unreliable, so the viewport test is authoritative |
| Not done | Independent pen test/audit; real Windows/macOS tunnel and DNS, reboot/upgrade tests; SignPath Foundation application/certificate and live production signing (workflow and post-build injection are implemented) |
| Next action | Apply to SignPath Foundation, configure the SignPath project/secrets (`docs/signpath.md`), run `docs/windows-macos.md` on real Windows/macOS, publish `desktop-v1.0.0` draft, then external audit (`docs/release.md`) |

## Non-negotiable security invariants

1. Never disable certificate verification, add an “accept untrusted” setting, or
   accept a profile without a CA/`tls-remote`.
2. Keep `remote-cert-tls server` enforced at import **and** connect.
3. The GUI stays unprivileged. Only the helper runs as root, and it must:
   - sanitize the profile itself (do not trust the GUI),
   - build OpenVPN's argv itself,
   - resolve tools only from root-owned, non-writable absolute paths,
   - never pass the user's environment or `PATH` to OpenVPN.
4. Keep the fail-closed DNS default. A missing resolver with “Require tunnel
   DNS” on must abort the connection. Windows uses `--block-outside-dns`
   (TAP-Windows6); macOS uses `networksetup`.
5. Never log credentials, keys, profiles or static-challenge responses. Keep
   `internal/security` markers in sync with any new sensitive option.
6. The local data store (`internal/vault`) is AES-256-GCM with a random key
   held by the OS credential store or a private `0600` key-file fallback, atomic
   `0600` writes in a `0700` directory, and opens automatically with no master
   password. Do not add plaintext settings/profile files.
7. Keep the Windows token files/directories on explicit SID-based DACLs and
   the macOS system config/helper/OpenVPN copy root-owned. The daemon must never
   execute a user-writable binary.
8. Update manifests/archives are signed with the Ed25519 key whose public half
   is in `mygo.json`; never commit the private key or ship an unsigned tag.
9. The kill switch is opt-in, kept across in-session retries, and removed by
   the GUI's `helper run --cleanup` on the final stop and at Service start;
   `run --cleanup` refuses while a live session holds the lock. Manual recovery
   uses the full path:
   `sudo /usr/local/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup`
   or
   `sudo /usr/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup`.
   Do not claim system-wide protection when it is off.
10. Split tunneling/compression/cipher opt-ins must stay explicit and warned.
11. No analytics, telemetry, crash reporter, account or backend. The only
   optional request is the public-IP check to the configured URL.

## Commands

```bash
cd desktop
export PATH=$PATH:/usr/local/go/bin
go test ./... -count=1
go test -race ./... -count=1
go vet ./...
go build ./...
./scripts/build-helpers.sh
python3 scripts/gen-sbom.py -o build/sbom.cdx.json
go tool mygo build

# helper only
go build -trimpath -o bin/openvpn-desktop-helper ./cmd/openvpn-desktop-helper
./bin/openvpn-desktop-helper doctor

# real tunnel (root, Linux, TUN)
sudo ./scripts/test-live-tunnel.sh

# per-app cgroup/nftables/policy routing (root, netns, cgroup v2)
sudo ./scripts/test-per-app-split.sh

# release build (SBOM + packages + signed updates when the key is set)
./scripts/build-helpers.sh
python3 scripts/gen-sbom.py -o build/sbom.cdx.json
MYGO_UPDATER_PRIVATE_KEY="$(cat .keys/mygo-update.key)" go tool mygo build

# Windows/macOS builds and service installers
GOOS=windows GOARCH=amd64 go build ./...
GOOS=darwin GOARCH=arm64 go build ./...
# Windows (elevated): scripts/install-windows-service.ps1
# Windows service smoke test: scripts/test-windows-service.ps1
# macOS: sudo scripts/install-macos-service.sh
# macOS service smoke test: sudo scripts/test-macos-service.sh

# install/remove the root helper
sudo ./scripts/install-helper.sh [auto|polkit|sudo|setuid]
sudo ./scripts/uninstall-helper.sh
```

## Architecture quick map

| Concern | File |
|---|---|
| Window, menus, data dir, helper discovery | `main.go` |
| Service, snapshot, retry supervisor, public IP | `internal/app/service.go` |
| Import/dedupe/CA-change warnings | `internal/app/importer.go` |
| Local data store | `internal/vault/{vault,auto}.go` |
| Import/trust/cipher/compression/MTU/split policies | `internal/profile/*.go` |
| DNS fail-closed decisions | `internal/dnspolicy/policy.go` |
| Captive-portal probe/URL safety | `internal/captiveportal/portal.go` |
| XDG start-at-login | `internal/autostart/autostart.go` |
| OpenVPN process + management | `internal/ovpn/{session,management,retry,privilege}.go` |
| Root helper, DNS script, kill switch | `internal/helper/{helper,dns,killswitch,exec}.go` |
| Privileged service (Win/Mac) | `internal/helper/service.go`, `internal/serviceproto/`, `internal/winhelper/`, `cmd/openvpn-desktop-helper/main_windows.go` |
| GUI service client | `internal/ovpn/service_session.go`, `internal/ovpn/privilege.go` |
| Per-app cgroup/nft/policy routing | `internal/helper/split_linux.go` |
| Running-process discovery | `internal/perapp/scan_linux.go` |
| UI (Home/Profiles/Logs/Settings) | `internal/appui/{app,view}.go` |
| Tests | `*_test.go`; live test `internal/app/live_test.go` (`integration` tag) |

Data flow: UI → service → local store/profile → runtime config → helper → OpenVPN →
management/process output → snapshot/logs → UI. The UI polls snapshots; never
mutate view state from a background goroutine directly.

## Gotchas

- **MyGo flex layout:** `Fill()` on a nested row/card consumes the remaining
  height and pushes content out of view. Use `WidthPercent(100)` for nested
  width; keep `Fill()` only on the root column. `TestContentIsInsideTheViewport`
  guards this.
- **Management state:** `state on` only reports future transitions. The client
  sends `state` and polls it; the one-shot response is a **bare CSV line**, not
  `>STATE:`. Keep both parsers.
- **Port/firewall in tests:** the live test uses UDP 1194 because many hosts
  only allow that. It runs the server in its own netns so host firewall rules
  cannot drop tunnel ICMP.
- **Helper logout:** the helper execs/forwards signals to OpenVPN; a SIGKILL can
  leave the kill switch table behind.
  `sudo /usr/local/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup`
  or `sudo /usr/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup`
  (or `cleanup` from a root shell) is the recovery path.
- **DNS in namespaces:** `resolvectl`/`resolvconf` may not apply inside a test
  netns, so the live test disables “Require tunnel DNS”. Do not read that as the
  fail-closed path being untested; `internal/dnspolicy` unit tests cover it.
- **Credentials temp files:** they live only for the session; overwrite and
  delete them together with the session directory.
- **Profile allowlist:** `internal/profile/sanitize.go` is an allowlist using
  the OpenVPN-compatible tokenizer; it rejects NUL/254+-byte lines and drops
  `<connection>` blocks, file-path PKI options and anything script/plugin/
  management-related. Add new safe client options deliberately. Polkit/sudo is
  safer than setuid.
- **Per-app split:** the helper creates a private cgroup v2 tree, marks with
  nftables, and adds fwmark 0x1 policy rules/table 51820. Keep the VPN process
  in the `vpn` cgroup (include mode), keep the system resolver on the VPN path,
  restore resolver cgroups on stop, and fail the connection if setup fails.
  New processes are matched by `/proc/PID/exe` with a one-second monitor;
  wrapper scripts match the interpreter. The kill switch allows mark 0x1 only
  when per-app split is active.
- **Windows/macOS service:** the GUI and service complete a mutual HMAC
  handshake over a Windows named pipe (SYSTEM + installing-user DACL) or a
  macOS Unix socket in a root-owned 0755 dir (peer uid check); the token is
  never sent on the wire and the job carries no token. The service runs
  `helper run` as a child in a Job Object (Windows, created suspended then
  resumed) or process group. Keep the root config SYSTEM/Administrators or root
  0600 with the installing identity, keep the Windows temp DACL and macOS
  `0700` dirs, use `--disable-dco` + `--block-outside-dns` + `--pull-filter
  ignore "block-outside-dns"` on Windows / `networksetup` on macOS. Persistent
  DNS state: `/var/lib/openvpn-desktop`, `/Library/Application Support/OpenVPN
  Desktop/state`, `%ProgramData%\OpenVPN Desktop`. Kill switch/per-app are
  Linux-only and must stay hidden/rejected elsewhere. Real-device tests and
  signing are still required.
- **Captive portal:** the probe treats a redirect or 200 as a portal; keep
  `--dns-updown disable` so OpenVPN cannot apply DNS behind the policy. Never
  open a portal URL without `captiveportal.ValidatePortalURL`.
- **Tray:** closing or minimizing the window hides it to the tray whenever the
  tray is available; if `NewTray` fails there is no StatusNotifier host, so do
  not hide the window or the user would be stranded. Left-clicking the tray
  icon shows the window; the right-click menu is status + Show Window +
  Connect/Disconnect + Check Public IP + Quit. A real quit must set
  `forceQuit`/call `Exit`.
- **Autostart:** the XDG entry runs `--autoconnect`; the local store opens
  automatically at startup. Keep the executable path absolute and quote it for
  the `Exec` key.

## Verification before calling a change done

- `go test ./... -count=1` (all packages) and `go vet ./...`.
- `go build ./...` and `go tool mygo build`.
- If the helper/argv/sanitizer changed: `sudo ./scripts/test-live-tunnel.sh`.
- If per-app split changed: `sudo ./scripts/test-per-app-split.sh` (real
  cgroup/nft/ip rules in a netns), plus `nft -c`/unit rule tests.
- If the service changed: `go test ./...` (protocol), the service test inside
  `sudo ./scripts/test-live-tunnel.sh`, and `GOOS=windows`/`GOOS=darwin` builds.
  Device testing must follow `docs/windows-macos.md`.
- If the UI/layout changed: `TestContentIsInsideTheViewport` and a manual
  Xvfb+openbox launch. If tray/portal/autostart changed, run the manual
  checklist in `docs/testing.md` (StatusNotifier host, real portal, logout/login).
- If a security policy changed: update `SECURITY.md`, `docs/architecture.md`,
  `docs/testing.md`, `docs/parity.md` and the relevant unit tests.
- Round-2 test gates: `go test ./internal/ovpn ./internal/app ./internal/helper ./internal/serviceproto -count=10` and
  `go test ./internal/app -run TestFatalFlagsResetOnConnected -count=50`.
