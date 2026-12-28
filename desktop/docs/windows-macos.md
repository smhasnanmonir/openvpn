# Windows and macOS privileged services

The Go/MyGo client runs on Windows and macOS. Neither platform has a
universally available unprivileged TUN API, so the GUI does not run OpenVPN
itself. A System/root helper service starts OpenVPN on the GUI's behalf and
streams its logs over an authenticated platform-local connection (Windows named
pipe; macOS Unix socket).

> **Verification status:** the shared service protocol, job runner, GUI client,
> one-click installers and packages are verified on Linux
> (`TestLiveTunnelService` uses the real `helper serve` process and a real
> OpenVPN tunnel; the Windows NSIS installer and macOS `.app` build with the
> helper bundled). The real Windows service and macOS launchd install/uninstall
> smoke tests passed on GitHub-hosted runners. A real Windows/macOS **tunnel**,
> DNS behavior, reboot/upgrade, code signing and notarization still require
> those devices. Use the checklists below; they remain release gates.

## Architecture

```
GUI (user, unprivileged)
  ?  Windows named pipe / macOS Unix socket; mutual HMAC-SHA256 handshake
  ?  (the random token is the HMAC key and is never sent on the wire)
  ?
helper service (Windows: LocalSystem / macOS: launchd root)
  ?  authenticates the peer, sanitizes the job, writes protected temp files
  ?
helper `run` child ??openvpn??? management interface 127.0.0.1:<random>
```

- `internal/serviceproto` defines protocol version 3: the JSON job (`config`,
  credentials, management endpoint, DNS flags, static-challenge flag) and
  log/exit messages. The job has no token field; `Dial`/`Listen` and the
  mutual HMAC-SHA256 challenge-response authenticate both ends before any job is
  read. Windows uses `\\.\pipe\OpenVPNDesktopHelper` (SYSTEM + installing-user
  DACL, `FILE_FLAG_FIRST_PIPE_INSTANCE`, remote clients rejected, client SQOS
  identification); macOS uses a Unix socket in a root-owned 0755 directory
  (0666) and checks the peer uid is root or the installing uid. The handshake
  has a 10 s pre-auth deadline.
- `internal/helper/service.go` implements the listener, concurrency cap (8),
  protected temp directory, child `run` process, log streaming, exit code/tail
  and stop/cleanup.
- `internal/serviceinstall` installs the platform helper: Windows service,
  macOS launchd daemon, Linux polkit action. It reuses a valid system token on
  upgrade and writes the per-user token.
- `internal/ovpn/service_session.go` is the GUI client: it sends the job, streams
  logs, dials OpenVPN's management interface, and treats service exit as the
  session exit.
- `internal/ovpn/install_helper_*.go` performs the one-click install in the
  background with `ShellExecuteEx runas` waiting for the elevated process exit
  code (Windows), `osascript ... with administrator privileges` (macOS) or
  `pkexec` (Linux); the UI shows an "Installing helper…" state meanwhile.
- The service runs the same `helper run` path as Linux, so profile sanitization,
  trust enforcement, credential redaction and OpenVPN argv construction are
  shared.
- Windows/macOS tokens:
  - Windows system config: `%ProgramData%\OpenVPN Desktop\service.json`
    (explicit Administrators/SYSTEM owner and protected DACL, stores `userSid`);
    user token: `%APPDATA%\openvpn-desktop\service.json` (installing user +
    SYSTEM only, path validated against the installing SID's `ProfileList`
    profile directory).
  - macOS system config:
    `/Library/Application Support/OpenVPN Desktop/service.json` (root 0600,
    stores `userUid`); user token:
    `~/Library/Application Support/openvpn-desktop/service.json` (user 0600,
    written after dropping euid/gid/groups).
  - A pre-v2 config without that identity is treated as out of date ("reinstall
    the helper") and is never used to build a SYSTEM-only or unauthenticated
    endpoint.
- The token is 256-bit random and used only as the HMAC key; it is never sent on
  the wire. Windows ACLs use well-known SIDs (`S-1-5-18`, `S-1-5-32-544` and the
  current user's SID), not localized account names; privileged writes reject
  reparse points and verify the opened handle's final path.

## Windows

### Requirements

- Windows 10/11, administrator for the one-time helper install.
- No separate OpenVPN download. The app ships the official OpenVPN 2.7.1
  installer as `openvpn-installer.msi` next to the executable; the elevated
  helper stages it in a SYSTEM/Administrators-only directory under ProgramData,
  verifies its SHA-256 through a no-write-share handle, runs it silently with
  the system `msiexec.exe`, and then uses
  `C:\Program Files\OpenVPN\bin\openvpn.exe`. The MSI installs TAP-Windows6
  by default; the helper passes `--disable-dco` to select TAP-Windows6 (in
  OpenVPN 2.7 `--windows-driver` is deprecated/ignored and the default is
  ovpn-dco), plus `--block-outside-dns`, `--register-dns` and `--pull-filter
  ignore "block-outside-dns"`. The MSI log is kept at
  `%ProgramData%\OpenVPN Desktop\openvpn-install.log`.
- An existing OpenVPN installation is reused and the bundled installer is not
  run.
- The installer comes from the build step `scripts/fetch-openvpn-msi.sh`; it is
  not committed. Offline builds fall back to the previous behaviour: install
  OpenVPN 2.7+ yourself.

### Install

The MyGo NSIS installer includes `openvpn-desktop-helper.exe` and offers the
service install with a UAC prompt. If it is skipped or fails, open
**Settings → Privileged helper → Install privileged helper**; the GUI runs the
bundled helper with `runas`.

Terminal fallback from an **elevated** PowerShell:

```powershell
powershell -ExecutionPolicy Bypass -File desktop\scripts\install-windows-service.ps1
```

The installer/helper:

1. copies the helper to `C:\Program Files\OpenVPN Desktop\` and verifies the
   copy with WinVerifyTrust and a matching signer when the running helper is
   signed;
2. writes the SYSTEM/Administrators system token and the installing user's token
   with explicit SID-based ACLs on no-reparse handles (the unelevated GUI passes
   its own `--user-sid`; over-the-shoulder UAC gets the right SID and the
   `--user-config` path is checked against that SID's profile directory);
3. creates or upgrades the automatic `OpenVPNDesktopHelper` service
   (LocalSystem) with restart recovery actions;
4. starts it.

The GUI reads the user token and connects without a restart.

### Windows networking

- OpenVPN creates the tunnel adapter and routes; the helper does not use
  Linux `nft`/`ip`. The helper selects TAP-Windows6 with `--disable-dco` (the
  bundled MSI installs it by default; OpenVPN 2.7 defaults to ovpn-dco and
  ignores `--windows-driver`).
- DNS: **Require tunnel DNS** relies on OpenVPN's `--block-outside-dns`
  (with `--pull-filter ignore "block-outside-dns"` so a pushed removal cannot
  disable it). That blocks ordinary DNS outside the tunnel but does not cover
  DoH/DoT, LLMNR or mDNS.
- Kill switch and per-app split tunneling are **Linux-only** in this client; the
  GUI hides the kill switch and per-app picker on Windows. There is no Windows
  app kill switch.
- Route-based split tunneling (CIDR include/exclude and LAN bypass) is
  OpenVPN-route based and works on Windows.
- System tray, captive-portal pause/sign-in, public-IP check and start-at-login
  (per-user `Run` key) work on Windows.

### Uninstall

Use **Settings ? Apps ? OpenVPN Desktop ? Uninstall**. The NSIS uninstaller
stops and removes the service by running the admin-only Program Files helper
copy and deletes the per-user start-at-login value. The helper removes what it
can and schedules its running image, `helper.version` and directory for deletion
at the next reboot with `MOVEFILE_DELAY_UNTIL_REBOOT`, printing each scheduled
path. If that Program Files helper copy is missing, the uninstaller skips the
UAC prompt; remove the `OpenVPNDesktopHelper` service and the config manually.
Terminal fallback:

```powershell
powershell -ExecutionPolicy Bypass -File desktop\scripts\install-windows-service.ps1 -Uninstall
```

### Verify on a Windows machine

Run the service smoke test first (elevated, no VPN needed):

```powershell
powershell -ExecutionPolicy Bypass -File desktop\scripts\test-windows-service.ps1
```

- [ ] Service `OpenVPNDesktopHelper` is Running and Automatic.
- [ ] `%APPDATA%\openvpn-desktop\service.json` is readable by the current user
      only; `%ProgramData%\OpenVPN Desktop\service.json` is admin/System only.
- [ ] Import a profile, enter credentials, connect; management state reaches
      `CONNECTED`.
- [ ] `ping`/browse through the tunnel; DNS resolves through the tunnel and a
      DNS-leak test shows only the VPN resolver.
- [ ] Logs show the service's child output and no credentials.
- [ ] Stop/disconnect; the service child exits and no `openvpn.exe` remains.
- [ ] Reboot; the service starts, the GUI opens and connects if auto-connect is enabled.
- [ ] Upgrade over an installed version; the service keeps working and the
      token remains valid.
- [ ] Uninstall removes the service, the per-user token and the `Run` value
      (`HKCU\Software\Microsoft\Windows\CurrentVersion\Run\OpenVPN Desktop`).

## macOS

### Requirements

- macOS 13+ with an administrator account.
- OpenVPN 2.7+; Homebrew (`/opt/homebrew/sbin/openvpn` or
  `/usr/local/sbin/openvpn`) or the official package. The installer copies the
  binary to a **root-owned** location, copies every non-system (and any
  non-root-owned) dylib dependency into root-owned
  `/Library/Application Support/OpenVPN Desktop/lib/`, rewrites load paths with
  `install_name_tool`, ad-hoc re-signs the copies, and refuses a residual
  non-root-owned dependency. Apple `/usr/lib/` and `/System/Library/`
  dependencies (including macOS 11+ dyld shared-cache entries) are trusted
  without stat'ing. The daemon never executes a user-writable binary.
- The helper copy is verified after copying: a real Developer ID signature must
  verify with `codesign --verify --strict` and the same Team ID; unsigned or
  ad-hoc (Go's darwin/arm64 default) builds must match `os.Executable()`
  byte-for-byte (SHA-256).

### Install

Open the app and use **Settings → Privileged helper → Install privileged
helper**. macOS asks for administrator approval; the bundled helper installs
itself, copies OpenVPN to a root-owned location, writes the tokens and loads the
launchd daemon.

Terminal fallback:

```bash
cd desktop
sudo ./scripts/install-macos-service.sh            # builds the helper
sudo ./scripts/install-macos-service.sh --helper "build/darwin-universal/OpenVPN Desktop.app/Contents/Resources/openvpn-desktop-helper"
```

The helper is installed at
`/Library/PrivilegedHelperTools/com.smhasnanmonir.openvpndesktop.helper`; the
daemon plist at
`/Library/LaunchDaemons/com.smhasnanmonir.openvpndesktop.helper.plist`.

### macOS networking

- OpenVPN uses `utun`; no extra driver.
- DNS is applied with `networksetup` to the active network service(s). The
  previous DNS servers/search domains are saved once (O_EXCL) in the persistent
  root-only state directory `/Library/Application Support/OpenVPN Desktop/state`
  and restored on disconnect. `--dns-updown disable` prevents OpenVPN's own
  script from bypassing the fail-closed policy; the helper's `--policy` JSON
  hook writes `dns-refused` and SIGTERMs the OpenVPN parent on refusal.
- `networksetup` applies DNS per network service, so split-domain routing is
  approximate; full-tunnel DNS is the reliable mode.
- Kill switch and per-app split tunneling are Linux-only; the GUI hides them.
  Route-based split tunneling works.
- System tray, captive-portal pause/sign-in, public-IP check and start-at-login
  (per-user LaunchAgent) work on macOS.

### Uninstall

```bash
sudo ./scripts/install-macos-service.sh --uninstall
```

### Verify on a Mac

Run the service smoke test first (it needs OpenVPN installed and no VPN
connection):

```bash
sudo desktop/scripts/test-macos-service.sh
```

- [ ] `launchctl print system/com.smhasnanmonir.openvpndesktop.helper` shows the
      daemon running.
- [ ] `/Library/Application Support/OpenVPN Desktop/service.json` is root 0600;
      `~/Library/Application Support/openvpn-desktop/service.json` is user 0600.
- [ ] `/Library/Application Support/OpenVPN Desktop/bin/openvpn` is root-owned
      and not group/world writable.
- [ ] Connect; `CONNECTED`, `utun` address, DNS from the pushed resolver.
- [ ] `scutil --dns`/browser resolution goes through the VPN; disconnect restores
      the previous DNS servers.
- [ ] Logs are redacted; no credentials/keys.
- [ ] Disconnect leaves no `openvpn` process.
- [ ] Reboot/relogin; daemon starts, GUI opens and connects if auto-connect is enabled.
- [ ] Upgrade the app; the daemon and token keep working.

## Signing and distribution

The release workflow is in `.github/workflows/desktop-release.yml`; see
[`release.md`](release.md) for the secrets and checklist.

- **Windows:** set `windows.certificate` and
  `MYGO_WINDOWS_CERTIFICATE_PASSWORD`; MyGo signs the GUI, bundled helper and
  NSIS installer with Authenticode (timestamped).
- **macOS:** import a Developer ID Application certificate and sign/notarize
  with `-sign` and `macos.notarize`; MyGo signs the app and the helper among its
  resources, then notarizes and staples the app/disk image.
- **Updates:** `updates.publicKey` is committed; `MYGO_UPDATER_PRIVATE_KEY`
  signs update archive/delta digests. The manifest metadata itself (version,
  URL, target) is not signed by MyGo 0.9.x. Never commit the private key.

## Security summary

- The GUI is unprivileged; only the helper service runs as System/root.
- The service authenticates both ends with a mutual HMAC handshake keyed by a
  random token stored in a user-only file; the token is never sent on the wire;
  the root config is System/Administrators or root-only. Windows uses a named
  pipe with a SYSTEM + user DACL; macOS uses a root-owned Unix socket with a
  peer-uid check.
- Windows config files/directories get explicit SID-based DACLs; macOS uses
  root-owned 0700 directories and chowns only the per-user token directory/file.
- The service re-sanitizes the profile and controls OpenVPN's argv; the GUI's
  config is never trusted.
- Credentials are written to 0600 temp files (DACL-protected on Windows) and
  deleted after the session; logs are redacted before streaming.
- OpenVPN's path is fixed/standard; macOS uses a root-owned copy, Windows
  Program Files is admin-only, and Linux uses root-owned binaries.
- Linux-only features are not silently emulated: kill switch/per-app are hidden
  on Windows/macOS and the service rejects them if requested. macOS has no
  pf-based kill switch, and there is no Linux daemon/headless mode.
