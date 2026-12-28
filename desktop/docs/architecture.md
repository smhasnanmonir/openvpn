# Architecture — OpenVPN Desktop

## Layers

```
main.go
  │  window, menus, data directory, helper discovery
  ▼
internal/appui (MyGo native UI)
  │  App state, Home/Profiles/Logs/Settings, dialogs, notifications
  ▼
internal/app (service)
  │  local store, profiles, import, session supervisor, retry, logs, public IP
  ▼
internal/ovpn            internal/helper (root)
  │  Session/process       │  sanitize, argv, DNS up/down, kill switch
  ▼                        ▼
openvpn 2.7+ (management interface)
```

Supporting pure packages: `internal/profile` (import/trust/cipher/compression/
MTU/split policies), `internal/dnspolicy`, `internal/perapp`,
`internal/captiveportal`, `internal/autostart`, `internal/serviceproto`,
`internal/winhelper` (Windows), `internal/security`, `internal/settings`,
`internal/vault`, `internal/model`.

No package except the helper changes the host's network configuration. The GUI
is safe to run as the user.

## Connect sequence

1. The user selects a profile and presses **Connect**.
2. `app.Service.Connect`:
   - loads the encrypted profile and credentials from the local store;
   - validates credentials (username/password, static challenge);
   - calls `profile.BuildRuntimeConfig`, which:
     - re-validates the CA trust anchor (`tls-remote` is not accepted);
     - applies the directive allowlist and rejects NUL/254+-byte lines,
       scripts/plugins/management/external refs and `<connection>` blocks;
     - enforces `remote-cert-tls server` and a TLS 1.2 floor;
     - applies MTU, compression, AEAD-only and split-tunnel policies;
     - adds the generated pull-filters and bounded reconnect options; DNS policy
       is passed by the helper through a root-owned policy file, not setenv;
   - sets the snapshot to `preparing`, then starts `runLoop` in a goroutine.
3. `runLoop` calls `ovpn.Start`:
   - writes `profile.ovpn` and the management password to a `0700` session
     directory (files `0600`), plus a plain credentials file for non-static-
     challenge profiles (`static-challenge` answers over management);
   - finds or asks for a free loopback port;
   - launches the helper through pkexec/sudo/direct (or dials the service);
   - the helper re-sanitizes the profile, writes a root-owned copy and a
     `policy.json` in its work dir, installs the kill switch if requested, and
     starts OpenVPN with a controlled argv (`--policy` on its hooks);
   - the helper keeps `dns-up`/`dns-down` for the session; a static-challenge
     profile uses `--management-query-passwords`;
   - the GUI connects to the management interface, authenticates, enables
     `state on`/`bytecount 1`, queries `state`, polls it every 2 s and watches
     for interface/sleep changes to send `signal SIGUSR1`.
4. Management events update the snapshot: `ADD_ROUTES` → `connecting`,
   `CONNECTED` → `connected`, `RECONNECTING` → `reconnecting`, auth failure →
   `auth-failed`, `EXITING` → `disconnecting`.
5. Process output is read line by line, sanitized, and appended to the in-memory
   log ring. The helper's `dns-up` prints
   `[openvpn-desktop] dns=... fallback=0|1`, which becomes the DNS details.
6. On disconnect, the GUI sends `signal SIGTERM` through management (and closes
   the helper's stdin pipe), waits up to 10 s, then kills the process. The helper
   restores DNS but keeps the kill-switch table across retries; the GUI calls
   `helper run --cleanup` on the final stop and once at startup. Session files
   are overwritten and deleted.

## State machine

```
disconnected
  └─ Connect ─► preparing ─► connecting ─► connected
                              │  ▲             │
                              │  └─ retry ◄────┘ (process exit / lost)
                              ├─► reconnecting ─┐
                              ├─► auth-failed   │ (no retry)
                              └─► error ◄───────┘ (budget exhausted / policy)
  any ─ Disconnect ─► disconnecting ─► disconnected
```

Retry policy (`internal/ovpn/retry.go`): 5 s initial delay, doubling to 60 s,
jittered in `[base/2, base]`, at most 6 attempts. Attempts reset only on
`CONNECTED`. Policy errors (untrusted profile, AEAD-only mismatch, missing
helper, DNS refusal, certificate failure, auth failure) fail immediately; a
network loss is retried. The UI never says “protected” while reconnecting; only
OpenVPN's `CONNECTED` state does.

## Management protocol

`internal/ovpn/management.go` speaks OpenVPN 2.x's TCP management protocol:

- server prompt `ENTER PASSWORD:` → send the password;
- `state on`, `bytecount 1`, then `state` and a 2 s `state` poll;
- notifications `>STATE:...`, `>BYTECOUNT:...`, `>LOG:...`;
- the one-shot `state` command returns a **bare CSV line** (not `>STATE:`),
  e.g. `1794865860,CONNECTED,SUCCESS,10.8.0.2,192.168.123.1,1194,,`, followed by
  `END`. The parser handles both forms; without the bare form a management
  connection opened after `CONNECTED` would leave the UI stuck in “connecting”.

The management endpoint binds to `127.0.0.1` with a random per-session password
file (`0600`). The GUI reads the same file. No other local process can control
the session without the password.

## DNS helper

`cmd/openvpn-desktop-helper dns-up` is OpenVPN's `--route-up` hook and is
invoked as `<helper> dns-up --policy <workDir>/policy.json`. The helper starts
OpenVPN with `--dns-updown disable`, so OpenVPN 2.7's own
`/usr/libexec/openvpn/dns-updown` cannot apply a pushed resolver independently
of this decision. The hook reads its policy **only** from that root-owned 0600
JSON file (it ignores every `OPENVPN_DESKTOP_*` env variable), reads
`foreign_option_N` and OpenVPN 2.6+ `dns_server_*`/`dns_search_domain_*` plus
route facts (`redirect_gateway`, `route_*`, `route_ipv6_*`; an `ifconfig_*`
address alone is not a route), and requires `getuid()==0`. It calls
`internal/dnspolicy.Decide`, and:

- on any refusal or error writes `dns-refused` with the reason next to
  `policy.json`, sends SIGTERM to `os.Getppid()` (the OpenVPN process; OpenVPN
  2.7 discards the route-up exit status), and exits non-zero;
- `helper run` turns a `dns-refused` marker into exit code 78 and a
  "DNS policy refused: <reason>" line; the GUI classifies that as a fatal
  fail-closed DNS error and does not retry;
- otherwise applies resolvers through `resolvectl` (when
  `/run/systemd/resolve` exists), `resolvconf`, or a direct `/etc/resolv.conf`
  write (never following a symlink);
- prints the chosen resolvers for the GUI;
- `dns-down` reverts the link, removes the resolvconf stanza, or restores the
  saved `/etc/resolv.conf`.

## Windows/macOS privileged service

Linux launches a root-owned helper process. Windows and macOS instead install a
privileged **service** (`internal/helper/service.go`):

Protocol version 3 uses the platform-native endpoint: a Windows named pipe
`\\.\pipe\OpenVPNDesktopHelper` with a SYSTEM + installing-user DACL,
`FILE_FLAG_FIRST_PIPE_INSTANCE`, remote clients rejected and client SQOS
identification, or a macOS Unix socket in a root-owned 0755 directory (0666,
peer uid root or installing uid). On both, before any job is sent/received the
client and server perform a mutual HMAC-SHA256 challenge-response using the
256-bit token as key; the token is never sent on the wire and is no longer in
the JSON job. The server requires `getuid`-derived identity in the config
(`UserSID` on Windows, `UserUID` on macOS); a pre-v2 config fails with
"reinstall the helper" and `FindHelper` marks it out of date.

1. The GUI creates a random management password and loopback port, dials the
   service (`serviceproto.Dial`), completes the handshake and sends a
   `serviceproto.Job` containing the hardened config, credentials, management
   endpoint and policy flags.
2. The service writes the job to a protected temp directory (ProgramData with
   SYSTEM/Administrators DACL on Windows, `0700` root on macOS) and starts
   `helper run` as a child created suspended and assigned to a
   `KILL_ON_JOB_CLOSE` Job Object (Windows), or its own process group (macOS).
   The child re-sanitizes the profile and builds OpenVPN's argv.
3. The service streams child stdout/stderr as redacted JSON `log` messages. The
   GUI dials OpenVPN's management interface and maps state as in Linux.
4. A stop message, stdin EOF or disconnect terminates the child gracefully:
   Unix sends SIGTERM; Windows sets the per-run OpenVPN `--service` stop event
   (`SetEvent`) and falls back to taskkill after 5 s. The service returns an
   `exit` message with exit code and tail, waits for active jobs with a bounded
   timeout, and uses Windows service recovery actions on failures.

`internal/serviceinstall` installs the helper: Windows copies it into Program
Files (verifying the copy against the running executable's Authenticode signer),
validates the per-user token path against the installing SID's profile
directory, writes SID-protected tokens and creates/upgrades the LocalSystem
service with recovery actions; it rejects reparse points and verifies every
opened handle's final path. macOS copies the helper (Developer ID signature +
Team ID verification, or a byte-for-byte hash for unsigned/adhoc builds) and a
root-owned OpenVPN with non-system dylibs copied into root-owned `lib/` and
load paths rewritten with `install_name_tool`; it writes the launchd daemon and
tokens (user file written after dropping euid/gid/groups); Linux installs the
helper and an `auth_admin` polkit action (sudoers fallback restricted to
`run *`). Uninstall from the installed Windows helper schedules its running
image, locked `helper.version` and directory for deletion at reboot
(`MOVEFILE_DELAY_UNTIL_REBOOT`) and reports that. The GUI can trigger install
with one administrator prompt via `internal/ovpn/install_helper_*.go`, and
rechecks the helper without restarting.

Windows: `internal/winhelper` runs `OpenVPNDesktopHelper` as LocalSystem;
`cmd/openvpn-desktop-helper/main_windows.go` handles `service` and delegates
install/uninstall to `helper.Main`. The helper passes `--disable-dco`,
`--block-outside-dns`, `--register-dns` and `--pull-filter ignore
"block-outside-dns"`: OpenVPN 2.7's default driver is ovpn-dco and
`--windows-driver` is deprecated/ignored, while `--disable-dco` selects
TAP-Windows6 (installed by default by the bundled 2.7.1 MSI). The pull-filter
blocks a pushed/PUSH_UPDATE `block-outside-dns` removal. `block-outside-dns`
does not cover DoH/DoT, LLMNR or mDNS.

macOS: launchd runs the installed `openvpn-desktop-helper serve --config ...`
as root; `dns_darwin.go` applies pushed resolvers with `networksetup` and
restores them on `dns-down`. The helper requires the root-owned OpenVPN copy
made by the installer, never a user-writable binary.

Windows uses a named pipe and macOS a Unix socket (the Linux integration test
uses loopback TCP with the same handshake); the token is never sent on the wire.
`scripts/build-helpers.sh` places the helper in MyGo platform resources, and
`go tool mygo build` bundles it into every package. Windows/macOS device
verification is listed in [`windows-macos.md`](windows-macos.md);
release/signing steps are in [`release.md`](release.md).

## Updates

`mygo.json` configures a GitHub update feed (`desktop-v*` tags) with an Ed25519
public key. `main.go` installs MyGo's native updater plugin and a
**Check for Updates…** menu item. Release tag builds set
`MYGO_UPDATER_PRIVATE_KEY` only on the build steps; installed apps verify the
archive/delta digest signature before replacing the app. The manifest's
version, URL and target are **not signed** by MyGo 0.9.x, so a compromised feed
could replay an older signed archive as a newer version; this is a known
upstream limitation documented in `SECURITY.md` and `docs/release.md`.

## Per-app split tunneling (Linux)

The service passes `PerAppMode` and the selected absolute `/proc/PID/exe` paths
to the helper; the helper passes them to `startSplit` after OpenVPN starts.
`internal/helper/split_linux.go`:

1. creates `/sys/fs/cgroup/openvpn-desktop-<helper-pid>/apps` and `.../vpn`;
2. moves the OpenVPN PID into `vpn` (include mode) and verifies the move;
3. reads the non-VPN default route(s) (`ip route show default`, skipping
   `tun*`/`tap*`) for IPv4/IPv6;
4. installs `table inet openvpn_desktop_split`:
   - **exclude**: `meta nfproto ipv4 meta cgroup <apps> meta mark set 0x1`
     (and the IPv6 equivalent when a physical IPv6 default exists);
   - **include**: `oif "lo" accept`, `meta cgroup <vpn> accept`,
     `meta cgroup <apps> accept`, then `meta mark set 0x1` for each family with
     a physical default;
5. adds `fwmark 0x1/0x1 table 51820` with a per-session priority (20000–29999,
   so cleanup cannot delete an unrelated user rule) and a `default via <gw>
   dev <dev> table 51820` route per family;
6. scans `/proc` every second, moving matching executables into `apps` and (in
   include mode) known resolver processes into `vpn`, recording the resolver's
   original cgroup for restoration;
7. refreshes the physical policy route every five seconds if the non-VPN
   default changes.

`Stop` removes the nft table, rules and table routes, restores resolver and
selected-process cgroups to their recorded original cgroups, and removes the
private tree. With a non-root invoking uid (`UID != 0`) only that user's
processes are moved; `UID == 0` (direct root session) matches all processes.
A setup failure aborts the connection. `internal/perapp` is the shared `/proc`
scanner and canonicalizer (the UI uses it for the running-application picker).

DNS: system resolver processes are kept on the VPN path in include mode; apps
that resolve directly follow their own cgroup. The UI documents the one-second
new-process window and the wrapper-script/interpreter caveat.

## Captive portal

`internal/captiveportal` performs one explicit HTTP probe (default
`http://connectivitycheck.gstatic.com/generate_204`). A 204 is internet, a
redirect or 200 is a portal, and a transport error is offline. Redirects are
not followed; the `Location` is resolved against the probe URL and validated as
http/https before the UI opens it. The service exposes `CheckPortal`,
`PauseForPortal` and `ResumeFromPortal`:

- `PauseForPortal` disconnects, sets `snapshot.PausedForPortal = true` and logs
  that traffic is not protected. The UI shows a warning banner and never
  renders “Protected”.
- `ResumeFromPortal` probes again and only calls `Connect` after a 204.
- `AutoPortalDetect` (default on) runs at most one probe per connection attempt
  after a failure; it is not a continuous monitor.

The probe URL and the automatic check are in Settings; both are optional and
disclosed in `SECURITY.md`.

## Tray and startup

The window has an embedded 1024 px app icon scaled to 32 px for the tray.
Closing the window or minimizing it hides it to the tray whenever the tray is
available, regardless of settings. Left-clicking the tray icon shows and
restores the window; the right-click menu is refreshed from the service
snapshot and shows the current status, Show Window, Connect or Disconnect,
Check Public IP and Quit. A 500 ms ticker keeps the tray tooltip and menu
current even while the window is hidden. If tray creation failed (no
StatusNotifier host), the app does not hide, so the user is never stranded.
Desktop notification clicks restore the window. The UI confirms before quitting
while a session is active; a real quit goes through `OnBeforeQuit`
(confirmation), then `OnWillQuit` sets `forceQuit` and shuts down the service
before the app exits.

`internal/autostart` writes
`$XDG_CONFIG_HOME/autostart/openvpn-desktop.desktop` with
`Exec="<absolute app path>" --autoconnect`. The local store opens automatically
at startup and the pending auto-connect runs without a password prompt.
`--autoconnect` and `--hidden` start minimized to the tray when one is
available. The `--autoconnect` flag and `OPENVPN_DESKTOP_AUTOCONNECT=1` do the
same for headless launches; the environment variable is honored only by builds
with the `testenv` tag (release builds ignore it).

## Kill switch

`internal/helper/killswitch.go` generates an atomic nftables transaction
(`add table; delete table; table ...` in one `nft -f`) for
`inet openvpn_desktop_ks` with an output chain policy `drop`, allowing:

- `lo`, `tun*`, `tap*`;
- established/related connections;
- DHCP to the limited broadcast address (`255.255.255.255`, 68->67) and DHCPv6
  to `ff02::1:2` (546->547);
- IPv6 neighbour discovery and essential ICMPv6;
- the VPN server's IPv4/IPv6 addresses on the profile's own protocol/port
  (resolved before installation and pinned in the profile; `<connection>`
  blocks are dropped by the profile allowlist).

The table is **kept across in-session retries**. The GUI calls
`helper run --cleanup` through the same privilege path on every final stop
(Disconnect, fatal failure, retries exhausted, app quit) and once at Service
start to recover a crash. `run --cleanup` refuses while any live session holds
the session lock, and in pkexec mode it shows an extra administrator prompt (a
dismissed/timed-out prompt leaves the table active and the GUI shows a visible
error with the recovery command). Manual recovery:
`sudo /usr/local/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup`
or
`sudo /usr/libexec/openvpn-desktop/openvpn-desktop-helper run --cleanup` (the
helper's `cleanup` command also works from a root shell). The helper's `doctor`
command lists the trusted tools.

## Local data store

See [`../SECURITY.md`](../SECURITY.md). In code:
`internal/vault/vault.go` + `auto.go` — Argon2id → AES-256-GCM with a random key
stored through the OS credential store (DPAPI / libsecret) or a private `0600`
key-file fallback, magic/version AAD, atomic `0600` write in a `0700`
directory. The store opens automatically (`vault.OpenOrCreate`): no master
password, unlock screen or lock action exists. An unreadable legacy
password-protected file is renamed to a dated `.locked-backup-*` file before a
fresh store is created, and Windows ACLs are repaired so files stay readable by
the same user after restart. The service reads profiles/credentials through the
store's mutex-protected API; the UI never touches the file.

## Importer

`internal/app/importer.go` + `internal/profile`:

- accepts one or more selected files; `.ovpn` files are profiles, the rest are
  companions matched by base name;
- inlines referenced certificate/key files, rejects missing/oversized ones;
- parses metadata (remote, protocol, auth, static challenge, inline material);
- rejects TAP, `tls-remote`, `config` includes, plugins and external PKI
  without user/pass;
- removes legacy-only TLS 1.2 cipher pins, always enforces
  `remote-cert-tls server`, enforces a CA trust anchor, sanitizes scripts, and
  hashes the result;
- deduplicates by hash (including the pre-hardening hash), warns on a same-named
  CA change, legacy ciphers, and ignored peer-fingerprint;
- stores the profile encrypted and selects it.

## UI

`internal/appui` is a single MyGo window with four tabs (Home, Profiles, Logs,
Settings) and no lock/unlock screen.
The view polls thread-safe service snapshots every 750 ms (`Context.After`);
background work never mutates view state directly. The layout uses
`WidthPercent(100)` for nested rows/cards rather than `Fill()`, because a
nested `Fill()` in MyGo's flex layout consumes the remaining height and pushes
the page content out of view; `TestContentIsInsideTheViewport` pins this.

## Packaging

`mygo.json` names the app, identifier and version. `go tool mygo build` emits a
Linux binary, icons, `.deb`, `.rpm`, tarball and `install.sh` under
`build/linux-amd64/`. The app's own installer script installs the helper; the
MyGo package installs the GUI. Both are needed for a working connection.
