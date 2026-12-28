# Changelog

## Unreleased

### Security (helper/service round 2)

- DNS fail-closed hook no longer relies on OpenVPN's ignored route-up exit
  code: a refusal writes `dns-refused` next to the root-owned `policy.json`,
  SIGTERMs the OpenVPN parent, and `helper run` returns distinct exit code 78
  which the GUI treats as a fatal DNS policy error without retrying.
- Input files opened by the helper require `O_NOFOLLOW`/no-reparse and the exact
  invoking uid (root-owned files such as `/etc/shadow` are refused for a
  non-root caller); setuid sessions switch to real uid 0 before OpenVPN so the
  re-executed DNS hooks keep working, with commands restricted to `run`/`doctor`
  in setuid mode. sudo relies on the sudoers `run *` rule and pkexec on polkit
  `auth_admin`; the install script rewrites older broad sudoers rules.
- The session lock uses an OS file lock (`flock`/`LockFileEx`) instead of a
  reused pid; `run --cleanup` takes the lock and refuses while any live session
  holds it (even the same uid), and the lock descriptor is inherited by OpenVPN
  on Unix so a SIGKILLed helper does not release it early. Managed
  `setenv`/`setenv-safe` stripping now uses the
  OpenVPN-compatible tokenizer and drops `SUDO_*`, `PKEXEC_*`, `LD_*`, `PATH`
  and `HOME`; hooks require `getuid()==0`.
- Service protocol version 3: Windows named pipe (`SYSTEM` + installing-user
  DACL, `FILE_FLAG_FIRST_PIPE_INSTANCE`, remote clients rejected, client SQOS
  identification, `0x12019b` user rights), macOS Unix socket with peer-uid
  check, mutual HMAC-SHA256 challenge-response with the token never sent on the
  wire and removed from Job JSON; pre-auth deadline, 8-connection cap, pre-v2
  configs refused with "reinstall the helper".
- Windows: reparse-point-free config writes and final-path verification on
  handles; explicit ProgramData owner/SD; `--user-sid` identity validation
  against the installing SID's `ProfileList` directory; Windows driver
  corrected to `--disable-dco` + `--block-outside-dns` + `--register-dns` +
  `--pull-filter ignore "block-outside-dns"` (OpenVPN 2.7 ignores
  `--windows-driver`; the bundled 2.7.1 MSI installs TAP-Windows6 by default);
  MSI staged in protected ProgramData with a no-write-share handle and system
  `msiexec.exe`, with its log kept; recovery actions on non-crash failures;
  child created suspended and assigned to a `KILL_ON_JOB_CLOSE` Job Object
  before resume; Windows stop uses OpenVPN `--service` event instead of
  management login (taskkill remains the 5 s fallback); uninstall schedules
  running image/version/dir with `MOVEFILE_DELAY_UNTIL_REBOOT` and reports it.
- macOS: Developer ID signature/Team ID verification with `-R` or SHA-256
  equality for unsigned/adhoc builds; `/usr/lib` and `/System/Library` dyld
  shared-cache deps trusted without stat; user token written with `Setgroups`
  plus dropped euid/gid; `/bin/launchctl`.
- Profile: allowlist keeps numeric `port`/`rport`/`lport` and `fast-io`;
  `<connection>` blocks dropped; 254+-byte/NUL rejection and TLS 1.2 floor
  documented.
- Static-challenge profiles now authenticate over management
  (`--management-query-passwords`) with SCRV1 or concatenated password instead
  of an auth file (fixes double SCRV1 wrapping).
- Kill switch: table is atomic (one nft transaction), allows only the profile
  server protocol/port and broadcast/multicast DHCP, and is kept across retries;
  the GUI calls `run --cleanup` on final stop (Disconnect, fatal/retries,
  Close/Lock) and at Startup (Connect waits for startup recovery); docs
  recommend the full path
  `sudo /usr/local/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup`
  or `sudo /usr/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup`.
  In pkexec mode cleanup shows an extra administrator prompt; a dismissed or
  timed-out prompt leaves the table active and shows a visible snapshot error
  with the recovery command.
- Per-app split filters by invoking uid (UID 0 matches all), restores original
  cgroups; stale session/temp trees (`run-*`, `svc-*`, `tmp-*`) are overwritten
  before removal in persistent state directories.
- Reliable `internal/ovpn` service tests over the production transport and a
  deterministic fatal-verify-error test (no retry after P7 stop).

### Added

- Redesigned neutral light/dark/system native UI and refreshed icons (#51).

### Security

- The Windows uninstaller runs the admin-only Program Files helper copy instead
  of a copy in user-writable `%TEMP%`, skips the UAC prompt when that copy is
  missing (the service/config must then be removed manually), and removes the
  per-user start-at-login value. Windows start-at-login checks that the entry
  points at the current executable.
- **Remember on this device** is opt-in and off by default; an existing saved
  password keeps the option checked so a manual unlock does not silently forget
  it. Locking clears credential fields, and password/auto-connect environment
  overrides are ignored in release builds (only `testenv` builds honor them).
- Release workflows pin every action to a full commit SHA, use read-only
  permissions by default, expose the update signing key only to tag-ref build
  steps, and refuse to modify an already published release. Unsigned macOS
  assets are not shipped. Update manifests themselves are not signed by MyGo
  0.9.x; only archive/delta digests are verified, which is a known limitation.
- Windows **Require tunnel DNS** relies on `block-outside-dns` with
  `--disable-dco` selecting TAP-Windows6 (installed by default by the bundled
  2.7.1 MSI); it does not cover DoH/DoT, LLMNR or mDNS.

### Reliability

- One-click helper install runs off the UI thread with an "Installing helper…"
  state, checks the installer exit code, and keeps a connect request made while
  an install is already running.
- Quitting from the menu/tray while connected asks for confirmation; the
  service closes only after the quit can no longer be canceled (the synchronous
  OS session-end path is preserved). The window starts minimized to the tray
  with `--autoconnect`/`--hidden`, and the tray tooltip/menu state updates from
  a main-thread ticker even while the window is hidden.
- The import dialog uses the service instance captured before the dialog opens,
  and the lock action clears in-memory credential fields.
- CI runs the bundled-OpenVPN pin check, builds the Windows installer in PR CI,
  runs Windows race tests when cgo is available, pins `govulncheck`, stops
  building the unshipped Windows arm64 helper/MSI, and keeps MyGo 0.x updates
  out of Dependabot minor/patch groups.

### Known limitations

- Real Windows/macOS tunnels, DNS behavior, reboot/upgrade/uninstall flows and
  code signing/notarization still require real-device verification and are not
  claimed by the automated tests in this change.
- The recorded Linux live-tunnel PASS predates the round-2 helper changes;
  `sudo ./scripts/test-live-tunnel.sh` must be re-run and is pending.

## 1.0.0 - 2026-11-17

### Added

- Native MyGo desktop client for Linux, Windows and macOS: vault unlock, Home,
  Profiles, Logs and Settings, tray, notifications and public-IP check.
- `.ovpn` import with inline/companion certificates, strict CA trust,
  `remote-cert-tls server`, cipher/compression/MTU policies and fail-closed DNS.
- Argon2id + AES-256-GCM encrypted vault for profiles, credentials and settings.
- OpenVPN 2.7+ management integration with honest state, bounded reconnects,
  byte counters and redacted logs.
- Linux per-app split tunneling (cgroup v2 + nftables + policy routing), opt-in
  nftables kill switch, XDG start-at-login and auto-connect after unlock.
- Privileged helper separation: unprivileged GUI, sanitized OpenVPN argv,
  trusted binary paths and process-group cleanup.
- Windows `OpenVPNDesktopHelper` LocalSystem service and macOS launchd daemon,
  with a token-authenticated local service protocol and protected token files.
- One-click helper install from the GUI (UAC/polkit/osascript), bundled helper
  binaries in every platform package, and Windows/macOS start-at-login.
- Bundled Windows OpenVPN 2.7.1 installer with digest verification and clearer
  sign-in guidance, plus an optional remembered master password (#42).
- Signed MyGo updates with `desktop-v*` tags and a GitHub update feed.
- macOS `networksetup` DNS and a root-owned OpenVPN copy so the daemon never
  executes a user-writable binary.
- Release workflow, SBOM, vulnerability scan, checksums and signing hooks.

### Known limitations

- Windows/macOS real-device tunnel tests, code signing/notarization and an
  independent security audit remain release gates.
- Kill switch and per-app split tunneling are Linux-only.
- Windows DNS relies on `--block-outside-dns` with `--disable-dco`
  (TAP-Windows6, installed by default by the bundled MSI); it does not cover
  DoH/DoT, LLMNR or mDNS.
