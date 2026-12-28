# OpenVPN Desktop

A production-minded OpenVPN client for Linux, Windows and macOS, built in Go
with [MyGo](https://mygo.run/) native UI. It is the desktop sibling of the Android
client in [`../android`](../android): the same import, trust, DNS, MTU,
compression/cipher, split-tunnel and logging policies, adapted to a desktop
where OpenVPN runs as a privileged system process.

> **Status: 1.0.0 release candidate.** The GUI, local encrypted store, privileged
> helper, management integration, DNS fail-closed policy, kill switch,
> one-click helper install, Ed25519-signed update archives and packaging are
> implemented. A real tunnel passed end-to-end on Linux against a local OpenVPN
> 2.7 server before the round-2 helper changes; re-running
> `sudo ./scripts/test-live-tunnel.sh` is pending. (TLS 1.3, certificate
> authentication, ping through the tunnel, counters, clean disconnect were
> verified in that earlier run.) Windows and macOS cross-compile and
> their installers build; real-device tunnel tests, code signing/notarization
> and an independent audit remain release gates. The update manifest metadata
> itself is not signed (see [`docs/release.md`](docs/release.md)). See
> [`docs/testing.md`](docs/testing.md) and [`docs/release.md`](docs/release.md).

---

## Features

| Area | Desktop client |
|---|---|
| Profiles | Import `.ovpn` with inline or companion `ca`/`cert`/`key`/`tls-auth`/`tls-crypt` files; the companion files are inlined and the profile is stored in the encrypted local store. |
| Trust | A CA certificate is **required**. `remote-cert-tls server` is always enforced, and legacy `tls-remote` is refused. A `peer-fingerprint`-only profile is refused. Same-name CA changes are flagged. |
| Credentials | Username/password, private-key password, and static-challenge response. The static-challenge response is used for one connection and never saved. |
| Storage | Local data store opened automatically with a random key held by the OS credential store (DPAPI on Windows, libsecret on Linux) or a private `0600` key-file fallback. Profiles, credentials and settings live in one Argon2id + AES-256-GCM file with atomic writes, `0600` file permissions and a `0700` directory. No master password prompt or lock screen. |
| Connection | System OpenVPN 2.7+ (`openvpn`), controlled over its management interface with state, byte counters, logs and bounded automatic reconnects. |
| DNS | Fail-closed: if the server pushes no usable resolver and **Require tunnel DNS** is on, the connection is stopped. The DNS policy travels in a root-owned `policy.json` passed to the helper hook with `--policy`; a refusal writes `dns-refused` and SIGTERMs the OpenVPN parent because OpenVPN ignores the route-up exit code. Optional validated IPv4/IPv6 fallback resolvers. Linux applies them through `resolvectl`, `resolvconf` or `/etc/resolv.conf`; macOS uses `networksetup`; Windows uses `--disable-dco` (TAP-Windows6) and `--block-outside-dns`, which does not cover DoH/DoT, LLMNR or mDNS. |
| MTU | Automatic or 1500 / 1400 / 1280, with `pull-filter ignore tun-mtu` so the server cannot override it. |
| Compression | Compatibility (`allow-compression asym`) or Strict (`allow-compression no` + server-push rejection). |
| Ciphers | Profile default or AEAD-only (AES-GCM / ChaCha20-Poly1305), with a server-push rejection filter. |
| Split tunneling | **Per-app** include/exclude on Linux (cgroup v2 + nftables marks + policy routing), plus route-based include/exclude networks and optional LAN bypass. New processes are moved into the rule by a one-second monitor; explicit leak/DNS warnings are shown. |
| Kill switch | **Linux only:** opt-in nftables output policy that allows only loopback, the tunnel, DHCP, IPv6 neighbour discovery and the VPN server. A recovery command removes a stale table. |
| Captive portal | Explicit connectivity probe (204 = internet, redirect/200 = portal); **Pause VPN and sign in**, opens a validated http(s) sign-in page, then **I signed in — reconnect** checks the network and reconnects. The tunnel is never shown as protected while paused. |
| Tray and startup | System tray with dynamic status and Show/Connect/Disconnect/Check Public IP/Quit; closing or minimizing hides the window to the tray and left-clicking the icon restores it; start-at-login on Linux (XDG), Windows (Run key) and macOS (LaunchAgent), starts minimized to the tray when available, and optional connect automatically when the app starts. |
| Windows/macOS | Privileged helper **service**: Windows `OpenVPNDesktopHelper` (LocalSystem) and a macOS launchd daemon. The service uses a Windows named pipe (SYSTEM + installing-user DACL) or a macOS Unix socket in a root-owned directory, with a mutual HMAC-SHA256 challenge-response (the token is never sent on the wire), shared sanitization, OpenVPN management and log streaming. The helper is bundled with each installer and installed from the GUI with one administrator prompt. Windows selects TAP-Windows6 with `--disable-dco` and uses `--block-outside-dns` (no DoH/DoT/LLMNR/mDNS coverage); macOS DNS uses `networksetup`. |
| Privacy | No analytics, crash reporter, account or backend. The only network request besides the VPN is the optional public-IP check (`https://api.ipify.org` by default). |
| Logs | In-memory 500-line ring buffer, credential/key lines redacted, copy/clear from the UI. Nothing is written to disk. |
| UI | Native MyGo UI: Home, Profiles, Logs, Settings; desktop notifications; tray icon; menu shortcuts; light/dark/system theme; auto-updates from `desktop-v*` releases (archives are Ed25519-signed; manifest metadata is not signed). |

### Deliberate desktop differences

- **Privileges.** OpenVPN creates a TUN device and changes routes/DNS, which
  requires root. The GUI stays unprivileged. Linux launches a root-owned helper
  via polkit (`pkexec`), passwordless sudo or (discouraged) setuid; Windows uses
  a LocalSystem service and macOS a launchd daemon. The GUI offers a one-click
  **Install privileged helper** action that performs the single elevation
  prompt.
- **Per-app split tunneling** is implemented on Linux with cgroup v2,
  nftables marks and policy routing. New processes are moved into the rule by a
  one-second monitor. System-resolver DNS is kept on the VPN path; apps using
  their own DoH/DoT follow the per-app rule. See `SECURITY.md` for the caveats.
- **Windows/macOS** use a privileged helper service instead of a setuid helper.
  The GUI and service complete a mutual HMAC challenge-response over a Windows
  named pipe or a macOS Unix socket (the token is never sent on the wire); the
  service runs the same sanitized `helper run` path. Real Windows/macOS tunnel
  verification is a release step; see
  [`docs/windows-macos.md`](docs/windows-macos.md).
- **Always-on/lockdown** is an Android platform feature. The desktop offers an
  explicit nftables kill switch on Linux only; when it is off, the app does not
  claim system-wide protection. Per-app split tunneling is also Linux-only;
  macOS has no pf-based kill switch, and there is no Linux daemon or headless
  mode (the GUI must run in the user session).
- **Storage** opens automatically per user: there is no master password,
  vault screen or recovery key. Profiles, credentials and settings live in one
  Argon2id + AES-256-GCM file encrypted with a random key protected by DPAPI
  (Windows), libsecret (Linux when available) or a private `0600` key file. An
  unreadable legacy password-protected file is backed up and replaced on first
  launch.
- **Captive portals** use an explicit HTTP connectivity probe rather than an
  OS connectivity API. The app can pause the tunnel, open the portal's
  validated http(s) URL, and reconnect after a successful check. There is no
  background captive-portal monitor beyond the automatic check after a failed
  connection (which can be disabled).
- **OpenVPN engine.** Android embeds OpenVPN 3 Core; the desktop uses the
  system's OpenVPN 2.7+ binary. The same profile trust/DNS/cipher/MTU policies
  are enforced in Go before the helper runs.

### Platform support

- **Linux:** production target; per-app split tunneling, nftables kill switch,
  XDG start-at-login, root helper; live-tunnel PASS predates round-2 helper
  changes, re-run pending. Packages include the
  helper and can install it through the GUI's polkit prompt.
- **Windows:** LocalSystem helper service, bundled OpenVPN 2.7.1 installer
  (which installs TAP-Windows6 by default; OpenVPN is forced to it with
  `--disable-dco`), start at login, tray/captive portal/public IP, route-based
  split; per-app/kill switch are Linux-only. Windows **Require tunnel DNS**
  relies on `--block-outside-dns`, which does not cover DoH/DoT, LLMNR or mDNS.
  The NSIS installer includes the helper and starts the service with UAC; the
  GUI offers the same install if it was skipped. Real-device tunnel
  verification remains.
- **macOS:** launchd privileged helper, root-owned OpenVPN copy,
  `networksetup` DNS, start at login, tray/captive portal/public IP, route-based
  split; per-app/kill switch are Linux-only. The app bundles the helper and
  installs it with one administrator prompt. Real-device tunnel verification
  remains.

Windows/macOS details, requirements and verification checklists:
[`docs/windows-macos.md`](docs/windows-macos.md).

---

## Requirements

- Linux, Windows 10/11 or macOS 13+.
- **OpenVPN 2.7+.** Linux: root-owned and not group/world writable. Windows:
  none needed up front. The helper install runs the bundled official OpenVPN
  2.7.1 installer (TAP-Windows6 is the default driver feature; the helper
  passes `--disable-dco` to select it); an existing
  `C:\Program Files\OpenVPN` installation is reused. macOS: Homebrew or
  official; the installer copies it and its non-system dylibs into a root-owned
  location.
- Go 1.27+ to build from source; the release installers do not need Go.
- Linux: `nft` for the kill switch (optional), `resolvectl` or `resolvconf` for
  DNS (or a writable `/etc/resolv.conf`), and `pkexec` (polkit) or `sudo`.
- Native UI: MyGo draws the UI itself (no cgo); Linux needs the GTK 3 runtime.

Windows and macOS details, installers and verification checklists:
[`docs/windows-macos.md`](docs/windows-macos.md). Release/signing steps:
[`docs/release.md`](docs/release.md).

---

## Build and run

```bash
cd desktop
go test ./...
go vet ./...
go build ./...

# bundle the helper for every target, then build the native app
./scripts/build-helpers.sh
go tool mygo build

# development (uses the helper in resources/ when present)
go tool mygo dev
```

Release flow, signing secrets and the platform verification checklist:
[`docs/release.md`](docs/release.md). Windows binaries can optionally be signed
with free [SignPath Foundation signing](docs/signpath.md); the
[`code signing policy`](../CODE_SIGNING.md) lists what would be signed.

The packages contain the GUI **and** the platform helper. The first **Connect**
(or **Settings → Privileged helper → Install privileged helper**) asks for
administrator approval once, installs the helper in a privileged location and
rechecks it without restarting. The helper writes its version next to the
installed binary; after an app update, Settings shows **Update privileged
helper** if the service is stale.

- **Linux:** the `.deb`/`.rpm` place the root-owned helper in
  `/opt/openvpn-desktop/`; the GUI uses `pkexec` (polkit `auth_admin`, so a
  password prompt is shown on each privileged action) to install a polkit
  action. The sudo fallback writes only `${HELPER} run *` to sudoers; setuid is
  restricted to `run`/`doctor`/`version`. The portable tarball's helper is
  user-owned, so the GUI refuses to elevate it; run
  `sudo ./scripts/install-helper.sh` once for that layout.
- **Windows:** the NSIS installer starts the LocalSystem service with UAC; if it
  is skipped, the GUI runs the bundled helper with `runas`.
- **macOS:** the GUI runs the bundled helper with `osascript` administrator
  approval, which installs a launchd daemon and a root-owned OpenVPN copy.

Terminal fallbacks (also useful for source builds):

```bash
# Linux
cd desktop && sudo ./scripts/install-helper.sh

# macOS
cd desktop && sudo ./scripts/install-macos-service.sh

# Windows (elevated PowerShell)
powershell -ExecutionPolicy Bypass -File desktop\scripts\install-windows-service.ps1
```

The Linux installer chooses polkit or passwordless sudo; `setuid` is available
for minimal systems but discouraged. See [`SECURITY.md`](SECURITY.md). Remove
the Linux helper with `sudo ./scripts/uninstall-helper.sh`; Windows and macOS
installers call the helper's `uninstall-service --purge` path.

Run the app:

```bash
./build/linux-amd64/openvpn-desktop
```

Open the app and import a `.ovpn` profile (and its certificate/key files, if it
references them) from **Profiles → Import .ovpn**, enter credentials if the
profile needs them, and press **Connect**. There is no master password prompt:
the app opens straight to its main window.

For unattended launch, use `--autoconnect` (or `--hidden` without auto-connect)
and **Install start at login** in Settings (Linux XDG, Windows Run key, macOS
LaunchAgent). With a tray available, `--autoconnect`/`--hidden` starts
minimized to the tray. `OPENVPN_DESKTOP_AUTOCONNECT=1` is honored only by
development/test builds built with `-tags testenv`; release builds ignore it.

Data lives in `$XDG_CONFIG_HOME/openvpn-desktop` (normally
`~/.config/openvpn-desktop`) on Linux, `%APPDATA%\openvpn-desktop` on Windows,
or `~/Library/Application Support/openvpn-desktop` on macOS.
`OPENVPN_DESKTOP_DATA_DIR` overrides it.

---

## Verify

```bash
cd desktop
go test ./...                # all packages; the live tunnel test is separate
go vet ./...
go build ./...
go tool mygo build

# real tunnel: root, OpenVPN, TUN and two network namespaces
sudo ./scripts/test-live-tunnel.sh
```

```bash
sudo ./scripts/test-per-app-split.sh
```

The per-app test creates a network namespace with a physical veth default and a
dummy VPN device, binds the host cgroup tree, and runs the real cgroup/nftables/
policy-routing setup in both include and exclude modes. It checks existing and
newly started process membership, the nft mark rule, `ip rule`/table 51820,
marked-vs-unmarked route selection, the VPN process exemption, and cleanup.

The live test creates a throwaway CA/server/client, runs the server in its own
network namespace, runs the client inside another, and drives the real
service/helper/management path. It asserts `CONNECTED`, the `10.8.0.2` tunnel
address, a successful `ping` to `10.8.0.1` through the tunnel, moving byte
counters, no secret material in the logs, and a clean disconnect. It also runs
`TestLiveTunnelService`, which drives the Windows/macOS service protocol and GUI
client through a real `helper serve` process and tunnel. See
[`docs/testing.md`](docs/testing.md) for the recorded output and the manual
checklist.

---

## Using the app

### Home

Shows the honest state (`Disconnected`, `Connecting`, `Protected`,
`Reconnecting`, `Authentication failed`, `Error`), the profile, server, tunnel
IP, TUN device, DNS, MTU, byte counters and session duration. A warning card
lists every active leak surface (split tunneling, LAN bypass, kill switch,
DNS opt-out, compression compatibility, missing helper). The **Network /
captive portal** card can check connectivity, pause the tunnel for sign-in,
open the portal page, and reconnect. **Check now** performs the optional
public-IP lookup; **Check network** performs the captive-portal probe.

### Profiles

Import, select, edit credentials and delete profiles. Warnings from import
(legacy ciphers, ignored peer-fingerprint, CA change, removed script directives)
are shown on the profile card. Stored profiles, credentials and settings are
encrypted in the local data store; deleting a profile also deletes its
credentials.

### Logs

OpenVPN's own log, with credential/key lines replaced by
`[redacted: sensitive log line]`. Filter, copy all, or clear. Logs are never
persisted.

### Settings

DNS fail-closed and fallback resolvers; MTU; compression; cipher policy;
nftables kill switch; automatic public-IP check and URL; theme; route-based split
tunneling and LAN bypass; per-app include/exclude with a running-application
picker and manual paths; captive-portal probe URL and auto-detect; start at
login, auto-connect on launch; helper status; data folder. Closing or minimizing
the window keeps the app running in the system tray.

### Menus and notifications

- **File → Import Profile…** (`Ctrl+O`), **Quit** (`Ctrl+Q`).
- **Connection → Connect** (`Ctrl+Shift+C`), **Disconnect**
  (`Ctrl+Shift+D`), **Check Public IP**. Disconnect stops the tunnel and keeps
  the app open on the home screen.
- Desktop notifications on connect, disconnect and failure (clicking one shows
  the window).
- System tray: clicking the icon reopens the window; right-click shows the
  current status, Show Window, Connect or Disconnect, Check Public IP and Quit.
  Closing or minimizing the main window hides it to the tray instead of
  quitting; use **File → Quit**, `Ctrl+Q` or the tray **Quit** item to exit.

---

## Security in one page

- The profile is untrusted. `internal/profile` uses an allowlist of client
  directives (scripts, plugins, `config`, `management`, `ignore-unknown-option`,
  arbitrary pull-filters, file-writing/file-reading options and
  `<connection>` blocks are dropped or rejected), rejects any profile with a
  NUL byte or a raw line of 254+ bytes, inlines PKI only from `<ca>`,
  `<cert>`, `<key>`, `<tls-auth>`, `<tls-crypt>`, `<tls-crypt-v2>` and
  `<peer-fingerprint>` blocks, and enforces a TLS 1.2 floor. The helper
  re-sanitizes the profile and builds the argv (management endpoint,
  route-up/down scripts with `--policy`, `auth-nocache`, credentials path)
  itself. `static-challenge` profiles answer credentials over the management
  interface rather than an auth file.
- The helper resolves binaries only from fixed root-owned locations and runs
  them with a minimal environment; it never uses a user `PATH`.
- Profiles, credentials and settings are stored in one Argon2id + AES-256-GCM
  file. The random data key is protected per user by DPAPI (Windows), libsecret
  (Linux) or a private `0600` key-file fallback; Windows data/key files use
  explicit user + SYSTEM ACLs and the in-memory key is zeroed when the app
  quits. There is no master password or vault screen.
- Credentials are written to `0600` files for the life of a connection,
  overwritten with zeroes and removed when it ends; `--auth-nocache` keeps
  OpenVPN from caching them.
- Certificate verification is never disabled. Profiles without a CA are refused
  at import and again at connect; `remote-cert-tls server` is always enforced.
- DNS is fail-closed by default; resolvers of an address family the tunnel does
  not carry are dropped instead of unblocking that family.
- The Linux kill switch is opt-in and drops everything except the tunnel,
  the profile's server protocol/port, broadcast DHCP/NDP and (with per-app
  split) marked bypass traffic. It stays installed across in-session retries
  and the GUI removes it with `helper run --cleanup` on the final stop and once
  at startup to recover a crash. `run --cleanup` refuses while a live session
  holds the lock. In pkexec mode the final-stop and startup cleanup show an
  extra administrator authentication prompt; if it is dismissed or times out
  the table remains active and the app shows a visible error with the recovery
  command. Manual recovery: `sudo /usr/local/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup` (scripts/source install) or `sudo /usr/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup` (distribution package). Windows and macOS
  have no app kill switch.
- Update archives are signed with the built-in Ed25519 key; the update manifest
  metadata (version/URL) is not signed, so preserving the release feed's
  integrity is still required.
- Network-interface changes and sleep/resume while connected trigger a
  management `signal SIGUSR1` reconnect (not for single-use static-challenge
  sessions).

Full threat model, cryptographic details, limitations and reporting:
[`SECURITY.md`](SECURITY.md).

---

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| “The privileged helper is not ready” | Run `sudo ./scripts/install-helper.sh` (or `polkit`/`sudo` explicitly), then restart the app. Check `openvpn-desktop-helper doctor`. |
| `pkexec` prompt does not appear | No polkit agent in the session. Use `sudo ./scripts/install-helper.sh sudo`, or install a polkit authentication agent. |
| Windows helper service not ready | Run the PowerShell installer as administrator; check `Get-Service OpenVPNDesktopHelper`. The helper install also installs the bundled OpenVPN 2.7.1 (TAP-Windows6; `--disable-dco`); if that step failed, run `openvpn-desktop-helper.exe install-service` again from the app folder. See `docs/windows-macos.md`. |
| macOS helper service not ready | Run `sudo ./scripts/install-macos-service.sh`; check `launchctl print system/com.smhasnanmonir.openvpndesktop.helper`; install OpenVPN 2.7+. |
| Per-app split will not start | It needs Linux cgroup v2 (`/sys/fs/cgroup/cgroup.controllers`), `nft`, `ip`, a non-VPN default route and the privileged helper. The connection is aborted rather than silently ignoring the setting. |
| A newly started app uses the wrong path for a moment | The monitor scans once per second; there is a short window. Select the real executable (`/proc/PID/exe`), not a wrapper script. |
| Tray icon does not appear | The desktop needs a StatusNotifier/AppIndicator host. The app logs `tray icon unavailable` and does not hide the window on close in that case. |
| Window disappeared after closing or minimizing | The app is still running in the system tray. Left-click the tray icon to restore it, or right-click for Connect, Disconnect and Quit. |
| Start at login opens but does not connect | Enable **Connect automatically when the app starts** in Settings, or use `--autoconnect`. |
| Captive portal still detected after signing in | Press **I signed in — reconnect**; it probes the network and only reconnects after a 204. Change the probe URL in Settings if the network blocks the default endpoint. |
| Connection stops with a DNS message | The server pushed no usable resolver and **Require tunnel DNS** is on. Add a fallback resolver in Settings or use a profile that pushes DNS. This is fail-closed by design. |
| Large downloads stall | Lower the MTU (Settings → 1400 or 1280). |
| Provider needs LZO compression | Keep **Compression: Compatibility**; switch to Strict only if the provider does not require compression. |
| “non-AEAD data cipher” error | The profile pins a CBC cipher and **Data ciphers: AEAD only** is selected. Use the profile-default policy or a provider that offers AES-GCM/ChaCha20-Poly1305. |
| Network is blocked after a crash with the Linux kill switch on | `sudo /usr/local/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup` (scripts/source install) or `sudo /usr/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup` (distribution package) removes the nftables table and restores `/etc/resolv.conf` (the helper's state lives in `/var/lib/openvpn-desktop`). |
| `openvpn` not found / not trusted | Install OpenVPN 2.7+ from the distribution; the helper refuses a group/world-writable binary. |

---

## Repository layout

```
desktop/
  main.go                     window, menus, data dir, helper discovery
  cmd/openvpn-desktop-helper  privileged helper entry point
  internal/app                service: sessions, retry, logs, importer, public IP
  internal/appui              MyGo native UI (Home, Profiles, Logs, Settings)
  internal/ovpn               process/session runner + management protocol client
  internal/helper             root-side sanitizer, DNS script, kill switch
  internal/profile            import/trust/cipher/compression/MTU/split policies
  internal/dnspolicy          fail-closed DNS decisions
  internal/serviceproto       GUI ⇄ privileged-service job/log protocol
  internal/perapp             running-process discovery for per-app split
  internal/captiveportal      portal probe + URL safety
  internal/autostart          start-at-login entries (XDG, Run key, LaunchAgent)
  internal/winhelper          Windows service install/run
  internal/security           log redaction
  internal/settings           validated preferences
  internal/vault              automatically opened encrypted local data store
  scripts/                    install/uninstall helper, live tunnel test
  docs/                       architecture, testing, parity, windows-macos
```

## License

AGPL-3.0, the same as the Android client. See [`../LICENSE`](../LICENSE).
