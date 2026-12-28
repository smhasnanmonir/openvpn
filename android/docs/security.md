# Security and threat model

This app is a VPN client, not a security boundary by itself. Its job is to use
the official OpenVPN 3 Core implementation correctly, keep local secrets
private, and avoid overstating what Android and the server guarantee.

## What the app protects

- **Profiles at rest.** Unified profile content (including inline certificates
  and keys) is encrypted with AES-256-GCM using a non-exportable Android Keystore
  key, stored in `noBackupFilesDir/profiles`. Each blob is bound to its store and
  id with GCM associated data (`profile:<id>`), so blobs cannot be swapped
  between records. Legacy version-1 blobs (written before AAD binding) are
  decrypted backward-compatibly and re-encrypted as version 2 on load.
  Credentials inlined by Core during merge (`<auth-user-pass>` blocks) are
  stripped from the stored profile and moved to the credential store (unless the
  profile sets `auth-nocache`, in which case the password is dropped with a
  warning); profiles saved by older builds are migrated on refresh; inline
  `<http-proxy-user-pass>` blocks are rejected.
- **Stored credentials.** Optional username/password/private-key password are
  encrypted with a separate Keystore key in
  `noBackupFilesDir/credentials`, bound with associated data
  (`credential:<id>`), and the JSON payload also records and verifies the owning
  `profileId` so a copied blob cannot be loaded under another id. Files are
  private to the app UID. Deleting a profile also deletes its credential blob,
  and a refresh sweeps orphans using the profile files on disk (not decrypted
  summaries), so a profile that temporarily fails to decrypt keeps its saved
  credentials.
- **Keystore key choices.** The keys are ordinary AndroidKeyStore AES keys: not
  StrongBox-backed and not user-authentication-bound. Always-on VPN must be able
  to decrypt profiles/credentials after a reboot and while the screen is locked,
  so an unlocked-device-only or StrongBox-only key would break system Always-on
  reconnects. See ADR-003.
- **Settings at rest.** The split-tunnel package list and fallback DNS text are
  encrypted with the settings Keystore key, bound to their preference key via
  associated data.
- **Backups.** `android:allowBackup="false"` plus a `data_extraction_rules.xml`
  that excludes every domain from cloud backup and device transfer.
- **Logs.** Kotlin logs are sanitized and kept in memory only. Native log lines
  are redacted in C++ before crossing JNI. Passwords, private keys, complete
  profiles, auth payloads, and session tokens are never intentionally logged.
- **Transport sockets.** OpenVPN transport fds are passed to
  `VpnService.protect()` so they do not route into the VPN's own TUN.
- **Server certificate usage.** For every CA-based profile the app removes any
  profile-supplied `remote-cert-tls`, `remote-cert-ku` or `remote-cert-eku`
  directive and enforces the canonical `remote-cert-tls server` at import (and
  connect). This prevents a client certificate signed by the same CA from being
  accepted as the server (see `ProfileImportPolicy`). A `verify-x509-name`
  directive must name a non-empty server name; an empty one is rejected. A
  consequence is a deliberate compatibility break: a server certificate without
  the `serverAuth` extended key usage (or with incompatible key usage) now fails
  `CERT_VERIFY_FAIL` instead of being accepted on CA trust alone. **Breaking
  change for `remote-cert-eku` profiles:** a profile that previously relied on
  a custom `remote-cert-eku` (or `remote-cert-ku`) check alone is rewritten to
  the canonical `remote-cert-tls server`; its server may now fail the handshake
  if the certificate lacks the standard `serverAuth` EKU / key usage.
- **In-session reconnect window (persistent TUN).** Since the android-native
  branch (A1), `cfg.tunPersist = true` and `tun_builder_persist()` returns true
  (ADR-007 addendum). During in-session reconnects — `PAUSE`/`RESUME`,
  `reconnect(0)` after a network change, and restarts after transport errors,
  ping timeouts or a server `RESTART` — Core keeps the TUN fd and Android keeps
  routing ordinary traffic into it, where Core drops it until the tunnel is
  back: internet traffic is **blocked**, not leaked. If TunBuilder options
  change, Core builds a new interface and switches with no gap. The TUN is
  closed on final disconnect, captive-portal pause, fatal error,
  dynamic-challenge restart, `onRevoke`, and the bounded retry give-up; the
  give-up error says traffic is no longer protected. Split-tunnel excluded apps
  still bypass the VPN to the normal connection during the reconnect window and
  the UI says so. Always-on lockdown keeps its system-level block.
- **Known risk — hostname `remote` after `PAUSE`.** Core's `resume()` clears its
  cached server address, so a profile with a hostname `remote` may re-resolve
  DNS while the persistent TUN blocks the network and fail to resume. Flagged
  for device testing (leak-test matrix L-51); not claimed as verified.
- **System-level kill switch support.** The service handles Android's
  Always-on/lockdown start action (`VpnService.SERVICE_INTERFACE`) and connects
  the persisted selected profile with stored credentials. Settings exposes a
  best-effort readiness card that reads the hidden
  `always_on_vpn_app`/`always_on_vpn_lockdown` settings where readable
  (UNKNOWN otherwise), explains the trade-offs, and links to system VPN
  settings. The app **does not** claim a guaranteed kill switch: when lockdown
  is off, Android restores the underlying network whenever the TUN is closed
  (final disconnect, captive-portal pause, fatal error, challenge restart,
  `onRevoke`, or retry give-up), and split-tunnel excluded apps always use the
  normal connection. During an in-session reconnect the persistent TUN blocks
  ordinary traffic, but that is a Core/TUN behaviour, not a system kill
  switch.
- **Tunnel DNS fail-closed by default.** `Require tunnel DNS` defaults to ON: a
  connection that would have no usable pushed resolver (and no validated
  user-configured fallback) is refused instead of silently falling back to the
  underlying network's DNS (ADR-008). Resolvers whose address family is not
  routed through the tunnel are dropped too (an IPv6 resolver on an IPv4-only
  tunnel cannot be used without restoring the underlying IPv6 route), so
  "usable" means reachable through the tunnel.
- **Strict server-trust policy.** Profiles must carry a CA (a `<ca>` block or a
  `ca` file reference); profiles with no trust material are rejected at import
  and refused at connect. The legacy `tls-remote` option (removed in OpenVPN
  2.4) is **not** accepted as an anchor and a profile relying on it alone is
  rejected with a clear message; a profile that also has a CA still imports and
  the leftover `tls-remote` line produces an import warning. A
  `peer-fingerprint` is recorded and reported, but it is **not** an accepted
  anchor: the pinned mbedTLS backend does not enforce pins, so a
  fingerprint-only profile is rejected with an explicit "cannot be enforced"
  message (CA + pin is allowed with a warning). Inline tags match OpenVPN's
  case-sensitive rules. A same-name re-import with different CA material
  produces an explicit warning (ADR-009).
- **Blocked profile directives.** `ignore-unknown-option`, `capath`,
  `setenv FORWARD_COMPATIBLE` and `http-proxy` with an authfile argument are
  rejected with a clear message (comments and inline block bodies are ignored).
- **Intent-delivered profiles require confirmation.** `.ovpn` files opened or
  shared from another app via `ACTION_VIEW`/`ACTION_SEND` must be `content://`
  URIs (`file://` and `BROWSABLE` are not declared), show a confirmation dialog
  with the file name, and are never auto-selected after import; the in-app
  picker remains the only auto-selecting path.
- **Explicit compression/cipher modes.** Compatibility compression
  (LZO-ASYM, ADR-005) and profile-driven ciphers remain the defaults; users can
  opt into Strict compression (profile compression directives are stripped and
  every server-pushed `comp-lzo`/`compress` option is refused — including
  stubs — so a compression-requiring provider must use Compatibility) and
  AEAD-only ciphers (connect-time `pull-filter` accepts AES-GCM
  variants/ChaCha20-Poly1305 and rejects a non-AEAD pushed cipher)
  (ADR-010). The active policy is shown in diagnostics; hardening is never
  silent.
- **Split tunneling is explicit and warned.** Off by default; when enabled the
  Home/Settings screens state how many apps bypass the tunnel and their traffic
  is not protected (ADR-011).
- **Captive-portal pause is honest.** The portal flow never shows
  "Protected" while the tunnel is down; it says traffic is not protected until
  the tunnel auto-resumes (ADR-012).
- **Desired-state lifecycle.** The app persists the profile the user asked to
  connect, never a native pointer; `START_STICKY` restores a fresh session for
  Always-on starts, retries use bounded exponential backoff with bounded jitter,
  and force-stop/reboot/other-VPN behaviour is documented (ADR-013).
- **UI lock.** Optional app-lock gate implemented with `BiometricPrompt`:
  strong biometrics or, on Android 11+, the device credential (PIN, pattern,
  password). The gate protects the UI; it does not stop an active VPN.

The full item-by-item audit against the product-readiness review, including
known gaps and tracking issues, is in
[`docs/security-readiness.md`](security-readiness.md).

## What the app does not protect against

- A rooted device, compromised OS, malicious accessibility service, or attacker
  with the app process while unlocked.
- A malicious OpenVPN server or a profile that intentionally disables/weakens
  security. The app keeps certificate verification enabled and does not add
  "insecure" overrides, but server/profile policy still matters.
- A user who deliberately installs a CA, disables the system lock, or grants
  broad permissions to other apps.
- Full traffic-leak guarantees during every possible Android transition. The
  app provides deliberate routing defaults and logs warnings, but a guaranteed
  system kill switch is an Android Always-on VPN / Lockdown feature.
- Keystore extraction on a fully compromised OS. Android Keystore raises the bar
  and keeps keys non-exportable under normal operation; it is not an absolute
  guarantee.

## TLS and certificate validation

All OpenVPN TLS, certificate parsing/validation, cipher negotiation, and data
channel crypto are performed by OpenVPN 3 Core 3.9 with mbedTLS 3.6.2.

The app:

- sets a **TLS 1.2 floor**: the native connect config sets
  `tlsVersionMinOverride = "tls_1_2"` (Core's `tls_1_2` keyword), so TLS 1.0/1.1
  is refused regardless of profile options; TLS 1.3 is still negotiated when
  offered;
- never disables certificate verification;
- never sets an "accept all certificates" option;
- never sets `tls-cert-profile insecure`;
- never sets `enableLegacyAlgorithms` unless the profile itself demands it
  (currently the app does not expose that override);
- does not copy the CA out of the profile into logs or UI state;
- rejects profiles that explicitly request an external PKI certificate/key
  provider instead of silently bypassing them;
- replaces any profile-supplied `remote-cert-tls`/`remote-cert-ku`/
  `remote-cert-eku` with the canonical `remote-cert-tls server` for CA-based
  profiles at import and connect time; a server certificate without the
  serverAuth extended key usage now fails verification by design and is
  documented as a breaking compatibility change; an empty `verify-x509-name`
  is rejected;
- enforces a strict trust policy: a profile is accepted only when it carries a
  CA. Profiles with no trust material are rejected at import with an actionable
  message and refused at connect time even if an older app version stored them;
  profiles relying on the removed `tls-remote` option are rejected with an
  explicit message; profiles whose only anchor is a `peer-fingerprint` are
  rejected with an explicit "pin cannot be enforced by this client" message
  (ADR-009);
- warns when a same-name profile is re-imported with different CA material, so
  a silent trust-anchor replacement is visible;
- for certificate-less username/password profiles only, adds Core's
  `setenv CLIENT_CERT 0` directive (no client certificate is sent); the server
  certificate, CA, `remote-cert-tls server`, and `verify-x509-name` checks are
  unaffected (ADR-004);
- lets core reject invalid server certificates and reports the engine error.

The app supports profiles that use standard CA-based validation according to
what OpenVPN Core 3.9 supports (a legacy `tls-remote` line alone is rejected; a
CA profile with a leftover `tls-remote` line imports with a warning). It does
not add custom
pinning or custom crypto, and the pinned mbedTLS build does not enforce
`peer-fingerprint`, so pins are reported rather than trusted.

**Revocation is server/PKI-side.** The pinned client has no CRL/OCSP
integration. A certificate revoked by the server/PKI operator cannot complete
the server side of the handshake; the app does not claim to check revocation
locally, and there is no "revocation verified" indicator. See ADR-009.

Two compatibility accommodations are documented in ADR-005, and both are now
explicit policy choices (ADR-010):

- Server-pushed **asymmetric** (server-to-client) compression is accepted in
  the default `Compatibility` mode (`compressionMode = "asym"`), because some
  providers require it. Symmetric compression remains refused, and legacy
  `comp-list`/`comp-lzo` negotiation that would compress client-to-server data
  is not enabled. The `Strict` policy switches to `compressionMode = "no"` and
  a generated Core patch fails a server-pushed compressor loudly instead of
  silently degrading.
- At import, a `tls-cipher` pin whose suites are all legacy non-ECDHE (TLS 1.2)
  suites is dropped so the pinned core can negotiate TLS 1.3; defaults from the
  bundled mbedTLS are used instead. Certificate and server-name verification are
  unchanged. Data ciphers are profile-driven by default; the `AEAD-only` policy
  adds connect-time `pull-filter accept` entries for AES-GCM variants/ChaCha20-Poly1305
  plus `pull-filter reject cipher`, so a non-AEAD server push fails visibly.
  Neither mode weakens certificate verification. The active policies are shown
  in diagnostics; hardening is never silent.

## Secret handling

- Credentials entered in the UI are handed to the service through an in-process
  `ConcurrentHashMap` (`CredentialHandoff`), not Intent extras, notification
  text, logs, or command-line arguments. The entry is removed as soon as the
  service starts.
- Native JNI receives secret text as UTF-8 byte arrays and copies them into the
  OpenVPN `Config`/`ProvideCreds` structures. They are not written to disk by
  native code. **Residual copies:** the config and credentials inside Core
  (`ovpncli.cpp`) and `JniSession::config_` in `native_bridge.cpp` are not
  wiped after use; `JniSession::config_` is deliberately retained so a dynamic
  challenge can restart the session. These copies exist only in process memory
  and disappear with the process; the app does not claim all native credential
  copies are zeroized.
- Credentials that Core inlines into a merged profile from an
  `auth-user-pass <file>` companion are extracted during import, the inline
  `<auth-user-pass>` block is replaced by a bare `auth-user-pass` directive, and
  the username/password are stored only in the encrypted credential store.
  Inline `<http-proxy-user-pass>` blocks are rejected with a clear message.
  Companion files are capped (32 files, 16 MiB total) and only files actually
  referenced by the profile are copied into the private import directory.
- Static/dynamic challenge responses are never persisted.
- Credential saving is opt-in and only offered when the profile does not set
  `auth-nocache` (`allowPasswordSave`); the ViewModel enforces the same rule.
- Dynamic challenge (`CRV1`) payloads, OpenVPN static keys, tls-crypt/tls-auth
  blocks and any `-----BEGIN` PEM header are redaction markers in both the
  Kotlin and native log sanitizers.
- Profile content is decrypted only when needed by the service/importer and is
  not part of UI state; the UI receives `ProfileSummary` metadata only.
- Clipboard is used only when the user taps "Copy" on sanitized logs.
- No analytics, crash reporter, backend, or Firebase is present.

## App lock (biometrics or device credential)

The lock is implemented with `androidx.biometric`. On Android 11+ it allows
`BIOMETRIC_STRONG | DEVICE_CREDENTIAL` (fingerprint/face or the device PIN,
pattern, or password, with no negative-button requirement); on older releases
it uses `BIOMETRIC_STRONG` with a Cancel button. It is a UI gate:

- On process start, the app shows the lock screen if the setting is enabled.
  `FLAG_SECURE` is applied in `onCreate` before `setContent` so the first frame
  is already protected against screenshots/Recents thumbnails.
- After 20 seconds in the background, the UI re-locks. Configuration changes
  (rotation, resize, theme) do not re-lock; the last-stop timestamp lives in the
  process-wide `AppLockState` so a recreated Activity sees the real elapsed time.
- `AppLockState` survives Activity recreation but not process death.
- Cancelling or failing authentication does not unlock the app.
- If biometrics become unavailable, the lock screen explains the problem and
  links to system security settings; it does not silently bypass the lock.
- The VPN foreground service and notification Continue to work while locked.
  A notification Disconnect action is intentionally available without
  unlocking the UI.

The lock is not bound to the Keystore keys with `setUserAuthenticationRequired`.
Profiles are already encrypted at rest; the lock protects casual access to the
unlocked app UI. Do not describe it as full-disk or hardware-backed user
authentication for the VPN tunnel.

## Routing, DNS, IPv4, and IPv6

- Addresses, routes, DNS servers, search domains, MTU, and proxy settings come
  from OpenVPN Core's TunBuilder callbacks. No production values are hardcoded.
- Android's `VpnService` blocks an address family by default when the VPN has
  no address, route, or DNS server of that family. The app keeps this baseline
  and sets `blockUnusedFamilies` accordingly.
- Turning off "Block untunneled address families" calls `allowFamily()` for a
  family with no tunnel address, which can intentionally let that family fall
  back to the underlying network. The app logs a warning when this happens.
- `allowFamily()` cannot **block** a family that has an address. If a profile
  requests `block-ipv6`/`block-ipv4` while that family has an address, the app
  logs that Android cannot enforce it safely rather than claiming success.
- **Tunnel DNS fails closed by default.** With "Require tunnel DNS" on
  (default), the service evaluates the DNS the server pushed for both address
  families at TUN establishment. If there is no usable resolver for a family
  and no validated user fallback, the connection is refused with an explicit
  error instead of letting Android fall back to the underlying resolver. The
  optional `fallbackDnsServers` setting accepts only validated IPv4/IPv6
  literals and is installed through the tunnel; diagnostics state when the
  fallback is used. Turning the setting off restores the old behaviour and is
  explicitly a leak risk (ADR-008). The app never silently injects a public DNS
  resolver and never enables Core's `googleDnsFallback`.
- IPv6 support depends on the profile, server, and Android version. IPv6 route
  emulation is enabled in OpenVPN Core for older Android versions.
- DNS behavior is not a complete leak test. Use a controlled server and
  external leak tests on a physical device; see
  `docs/security/leak-test-matrix.md`.

### Split tunneling and package visibility

Split tunneling is off by default. When enabled (`Include selected` or
`Exclude selected`), the per-app lists are applied when the TUN is created and
the UI warns how many apps bypass the tunnel; bypassing apps are **not**
protected. The connect-time plan is validated fail-closed (an include list with
no usable app is refused), stale/uninstalled packages are filtered, and the
service logs the mode and effective app count plus the explicit leak warning.

Android 11+ package-visibility rules require the Play-restricted
`QUERY_ALL_PACKAGES` permission for the app to enumerate installed apps and
pass arbitrary package names to `addAllowedApplication`/
`addDisallowedApplication`; without it split tunneling silently degrades.
The permission is used only for the local picker and connect-time validation:
the package list is not transmitted, logged, or used for analytics/advertising,
and the app does not access other apps' data. Play declaration wording and Data
safety consistency are documented in
`docs/legal/play-store-vpn-disclosure.md` and the privacy policy.

## Kill switch

There is no application-level guaranteed kill switch. Android's system
Always-on VPN and Lockdown features are the supported mechanism. Settings shows
a best-effort readiness card that detects whether this app is the Always-on VPN
app and whether lockdown is enabled (hidden `Settings.Secure` keys
`always_on_vpn_app`/`always_on_vpn_lockdown`; UNKNOWN when the platform does not
expose them), explains the trade-offs, and links to system VPN settings. The app
never labels a session "protected" merely because the service runs, and never
claims a guaranteed kill switch when lockdown is off. Closing the app, killing
the process, a force-stop, or a network transition are not claimed to block all
traffic.

## Captive portals

When Android reports a captive-portal/unvalidated network, the app can offer an
explicit "Pause VPN to sign in" action. Unlike an in-session reconnect, a
captive-portal pause closes the persistent TUN so the portal can complete on the
underlying network; the UI then says traffic is **not** protected and never
shows Protected/Connected while paused. Once the network validates, the app
reconnects the same profile with a fresh session and TUN. Portal detection is
best-effort and OEM-dependent; the manual sign-in URL
`http://connectivitycheck.gstatic.com/generate_204` is offered as a fallback.
See ADR-012.

## MTU and path-MTU black holes

The TUN MTU comes from the profile/server (`Auto`) unless the user picks a fixed
value (1500/1400/1280). A fixed value is applied at connect time by appending
`pull-filter ignore tun-mtu` and `tun-mtu N` to the configuration so a
server-pushed value cannot override it, and the chosen MTU is shown in
connection details. This is a diagnostics/workaround control, not automatic
PMTU discovery; a fixed MTU that is larger than the real path MTU can still
black-hole large packets. The app logs one `Message too long`/EMSGSIZE hint per
connection and does not auto-reconnect on MTU errors.

## Lifecycle, process death, and reconnect exposure

The app persists the profile the user asked to connect
(`desiredConnectedProfileId`) separately from the native session. An Always-on
system start / handled null-intent redelivery returns `START_STICKY` and
restores a **fresh** native session and **fresh** TUN from the encrypted profile
and stored credentials; a stale fd or native pointer is never restored across
process death or service restart. A bounded exponential backoff with bounded
jitter (5 s base, 60 s cap, 6 attempts) is used for post-connect pauses, then an
explicit "traffic is no longer protected" error (ADR-007/ADR-007 addendum/
ADR-013). **During in-session reconnects** (pause/resume, network-change
reconnect, transport/ping/RESTART retries) the persistent TUN stays up and
ordinary traffic is blocked/dropped until the tunnel returns; split-tunnel
excluded apps still use the underlying connection (the UI states both). **After
the retry give-up, a fatal error, a dynamic-challenge restart, a captive-portal
pause or `onRevoke`** the TUN is closed and only Android lockdown (if enabled)
protects traffic. **Android 12+ background sticky restart:** when the app is not
the Always-on VPN, a background restart that would throw
`ForegroundServiceStartNotAllowedException` stops quietly, clears the persisted
desired-connected choice, and shows no error banner (A13). There is no boot
receiver: boot recovery depends on Android Always-on, and before the first
unlock the app cannot decrypt its Keystore material. Force-stop disables
background starts; another VPN app taking over stops this app's service.

## Supply chain and release gates

- The OpenVPN Core submodule is pinned and unmodified; compatibility changes
  are generated-header patches with fail-fast checks (ADR-006/ADR-010).
- CI checks every packaged `.so` `LOAD` segment `p_align >= 0x4000` and
  `zipalign -c -P 16 4` on the built APK; native hardening flags include
  `-fstack-protector-strong`, `-D_FORTIFY_SOURCE=2`, `-Wl,-z,relro`,
  `-Wl,-z,now` and `-Wl,-z,max-page-size=16384`.
- A CycloneDX SBOM (`scripts/generate-sbom.sh`) is generated in CI, attached to
  GitHub releases, and scanned by the scheduled `security.yml` workflow
  (osv-scanner + gitleaks). Dependabot tracks Gradle and GitHub Actions.
- `SECURITY.md` defines disclosure, patch deadlines (critical 7 / high 30 /
  medium 90 days), the advisory-monitoring owner, and the emergency-release
  process. License deltas are reviewed when the core changes.

## Public IP check

The "Public IP" card makes an HTTPS request to `https://api.ipify.org` using the
active network. When the VPN is connected, Android routes that request through
the VPN. The app validates the response shape and displays the address. It is
one signal, not a complete leak test, and the app labels it that way.

The service is third-party and sees the request/IP. No credentials or profile
data are sent. Automatic checks after connecting are **off by default** (opt-in
in Settings); the manual "Check IP address" button remains available. In
Include split-tunnel mode the service always adds the app's own package to the
allowed list, so an IP check made while connected travels through the tunnel
instead of bypassing it.

## Log redaction

`LogSanitizer.kt` and `native_bridge.cpp` redact lines containing markers such
as password, passphrase, private key, `-----begin`, `static key`,
`tls-crypt-v2`, `<tls-auth>`, `<tls-crypt>`, `<key>`, `crv1` (dynamic
challenge), auth-user-pass/proxy credentials, auth tokens, and session tokens.
The native bridge also truncates oversized errors and never passes the profile
content into a log callback. This is defense in depth, not a guarantee that
arbitrary third-party log text is safe; logs are kept in memory and can be
cleared.

## Platform target (Android 16 / API 36)

`targetSdk` is 36 (`compileSdk` 37). The Android 16 behavior changes reviewed
for this app:

- **Edge-to-edge enforced.** Already enabled with `enableEdgeToEdge()`; tab
  content uses Scaffold insets and the lock screen applies
  `WindowInsets.safeDrawing`.
- **Predictive back enabled by default.** The only back handling is Compose
  `BackHandler` (split-tunnel screen), which is wired through
  `OnBackPressedDispatcher`/`OnBackInvokedCallback`; there are no
  `onBackPressed()` overrides.
- **Large-screen orientation/resizability changes.** The app does not restrict
  orientation or request non-resizable windows.
- **Foreground service `specialUse`.** The manifest already declares
  `FOREGROUND_SERVICE_SPECIAL_USE` with the `vpn` subtype. Android 16's new FGS
  timeout classes (dataSync/mediaProcessing) do not apply to `specialUse`; the
  existing background-start handling and Always-on exception remain the
  controlling rules (see MyVpnService).
- **`QUERY_ALL_PACKAGES`.** Unchanged by the OS; still a Play policy
  declaration (see `docs/legal/play-store-vpn-disclosure.md`).

## Reporting

See [SECURITY.md](../SECURITY.md). Do not include real credentials, private
keys, or full profiles in a report.
