# Changelog

## Unreleased

### Security

- `.ovpn` import and the privileged helper now tokenize options the way OpenVPN
  does (quoting, escapes, whitespace and leading `--`) and accept only a strict
  allowlist of safe client directives. Scripts, plugins, config includes,
  management options, extra file and credential paths, and code-loading options
  are removed or rejected. `remote-cert-tls server` is always enforced, `CA`
  trust is required, and legacy `tls-remote` is refused.
- The privileged helper refuses install, uninstall, cleanup and kill-switch
  actions from unprivileged callers, limits sudo to `helper run *`, uses
  non-retained admin authorization, and clears the environment when installed
  setuid. Credential files are opened without following symlinks and must be
  owned by the invoking user or root.
- The Windows/macOS helper service is hardened: jobs use an authenticated local
  channel instead of an unauthenticated fixed loopback port, service state uses
  protected locations and explicit owner/DACLs, paths reject symlinks and
  reparse points, and OpenVPN runs only from a trusted path. The bundled MSI is
  staged in an admin-only directory, verified by digest and installed with the
  absolute system `msiexec.exe`.
- The Windows uninstaller runs the admin-only Program Files helper copy instead
  of a copy in user-writable `%TEMP%`, verifies elevated helper copies, and
  removes the per-user start-at-login value.
- DNS policy is passed from the helper through a root-owned file and can no
  longer be overridden by a profile or server `setenv`. Windows **Require
  tunnel DNS** relies on `block-outside-dns`, which does not cover DoH, LLMNR
  or mDNS.
- Log redaction now covers proxy authorization, static-challenge `CRV1`, web
  auth and inline keys. **Remember on this device** is opt-in and off by
  default; locking clears credential fields, and password/auto-connect
  environment overrides are ignored in release builds (only `testenv` builds
  honor them).
- Release workflows pin every action to a full commit SHA, use read-only
  permissions by default, expose the update signing key only to tag-ref build
  steps, and refuse to modify an already published release. Unsigned macOS
  assets are not shipped. Update manifests themselves are not signed by MyGo
  0.9.x; only archive/delta digests are verified, which is a known limitation.

### Reliability

- Session shutdown and reconnect no longer race or panic on closed channels;
  stop waits for OpenVPN to exit, stale retries do not replay a static-challenge
  response, client/server connection errors surface promptly, and network
  changes or sleep/resume trigger a reconnect.
- One-click helper install runs off the UI thread with an "Installing helper…"
  state and checks the installer exit code. Quitting while connected asks for
  confirmation, stops the session and closes the service. The tray reflects
  connection state, and `--autoconnect`/`--hidden` starts minimized to the tray
  when one is available.
- Lock clears credential fields and import no longer reads a service reference
  that locking can clear. Windows start-at-login checks that the entry points
  at the current executable, and uninstall removes it.
- Linux per-app split tunneling filters processes by the invoking user and
  restores original cgroups; DNS state is stored in persistent root-only
  directories and stale state is recovered at startup; the kill switch updates
  atomically. Kill switch and per-app split remain Linux-only.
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
- Redesigned neutral light/dark/system native UI and refreshed icons (#51).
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
