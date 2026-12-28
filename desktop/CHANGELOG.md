# Changelog

## Unreleased

<!-- integration: add entries from other fix branches after merge -->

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
- Windows **Require tunnel DNS** relies on `block-outside-dns` with the driver
  selected by the helper (see `internal/helper/platform_windows.go`); it does
  not cover DoH, LLMNR or mDNS.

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
  with a token-authenticated loopback protocol and protected token files.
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
- Windows DNS relies on `--block-outside-dns` with the driver selected by the
  helper (see `internal/helper/platform_windows.go`); it does not cover DoH,
  LLMNR or mDNS.
