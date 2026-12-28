# Testing and verification

## Verification summary

A real tunnel **was** exercised in an Android 11 (API 30, x86_64) emulator
against a controlled OpenVPN 2.7 server on the host. The debug APK at the
v1.0.2 code level:

- launched the Compose UI;
- imported a self-contained test profile through the production import pipeline;
- loaded OpenVPN Core 3.9 and passed the native/Keystore instrumentation tests;
- negotiated TLS 1.3 with `AES-256-GCM` data channel;
- created an Android TUN with `10.8.0.2`, MTU 1500;
- passed ICMP packets to `10.8.0.1` through the tunnel (`3/3` received);
- displayed a real engine-derived CONNECTED state, timer, and traffic counters;
- removed the TUN route and returned to DISCONNECTED on disconnect.

Not yet tested: physical devices, IPv6 routing, DNS leak behavior, invalid
certificate rejection, TCP profiles, Wi-Fi/cellular transitions, VPN permission
revocation, process death, biometric lock on hardware, and notification action
taps. Do not generalize the emulator result into a full leak-protection claim.

> The published `v1.0.0` and `v1.0.1` artifacts are superseded: they contained
> an Activity initialization crash and (for v1.0.1) the TUN delegation bug was
> still being fixed. Use **v1.0.2 or newer**.

## Change-set verification: Home profiles, network card, power pass (PR #2)

Verification run for the `feat/home-network-profiles-performance` change set
(issue #1, PR #2) on a Windows host with JDK 17 and Gradle 8.11.1, using the
x86_64 native dependency build:

```bash
./gradlew -Pabis=x86_64 \
  :app:testDebugUnitTest \
  :app:lintDebug \
  :app:assembleDebug \
  :app:assembleDebugAndroidTest
```

Result: **pass**.

- 85 unit tests, 0 failures across 13 suites. New coverage:
  `EmojiCatalogTest` (custom emoji grapheme/emoji-base validation),
  `StatsRefreshPolicyTest` (connected/screen-off polling cadence),
  `VpnControllerLogBufferTest` (coalesced bounded diagnostics, duplicate
  suppression, thread safety), `ProfileStoreLoadTest` (single-profile decrypt
  path).
- `lintDebug`: 0 errors.
- Debug APK and instrumentation-test APK built.
- The arm64-v8a native dependency build was not exercised on this host;
  `Android CI` builds both ABIs from the pinned sources for the branch/PR.

Manual checks that still require an emulator or device (not run for this change
set):

- [ ] Fail a public-IP check, then retry: the card shows the loading skeleton,
      never the previous address; a successful check shows the egress path and
      check time.
- [ ] Switch profiles from Home; switching is blocked while connected; the
      notification and Quick Settings tile use the newly selected profile.
- [ ] Assign a custom emoji icon (e.g. `👨‍👩‍👧‍👦`, `🇧🇩`, `1️⃣`), restart the
      app, and confirm it persists; confirm plain text is rejected.
- [ ] Connect, background the app and turn the screen off: stats polling drops
      to the 10 s cadence, and no notification/tile update happens for
      stats-only changes.
- [ ] Wi-Fi ↔ cellular transition logs one "Network changed" line, re-applies
      the underlying network, and refreshes connection details once.

## Environment used

| Item | Value |
|---|---|
| Host | Linux x86_64 |
| JDK | OpenJDK 17.0.21 |
| Gradle | 8.11.1 |
| Android Gradle Plugin | 8.7.3 |
| compileSdk / targetSdk / minSdk | 35 / 35 / 26 |
| NDK | 27.2.12479018 |
| CMake | 3.22.1 |
| OpenVPN Core | release/3.9 `10c6a56` |
| ABIs built | arm64-v8a, x86_64 |
| Signing | RSA-4096 release key (not committed) |
| CI | main run `42736092481`; tag runs `42736907921` (`v1.0.0`), `42737674467` (`v1.0.1`), and `42745278800` (`v1.0.2`), **success** |

## Commands run and results

### Native dependencies

```bash
export ANDROID_SDK_ROOT=/opt/android-sdk
./scripts/build-native-deps.sh arm64-v8a
./scripts/build-native-deps.sh x86_64
```

Result: **pass**, both dependency prefixes installed under
`app/src/main/cpp/deps/`. Static libraries: mbedTLS/mbedX509/mbedcrypto,
jsoncpp, lz4; patched asio and fmt headers. Dependencies were checksum-verified
from the pinned archives.

### Debug build

```bash
/opt/gradle/bin/gradle --no-daemon -Pabis=arm64-v8a :app:assembleDebug
/opt/gradle/bin/gradle --no-daemon :app:assembleDebug
```

Result: **pass** for arm64-v8a and for both arm64-v8a + x86_64.
Output: `app/build/outputs/apk/debug/app-debug.apk` (about 16 MB with both ABIs;
debug APK is not minified).

### Unit tests

```bash
/opt/gradle/bin/gradle --no-daemon -Pabis=arm64-v8a :app:testDebugUnitTest
```

Result: **pass** — 26 tests at v1.0.2 (36 after the ADR-004 import fix), 0
failures, 0 errors.

Coverage includes:

- encrypted profile save/load/delete and corrupt-blob isolation;
- credentials do not persist challenge responses;
- import file-name policy and path-traversal rejection;
- profile name validation;
- log redaction;
- engine event → UI state mapping;
- byte/duration formatting;
- emoji normalization.

### CI

GitHub Actions run `42736092481` (commit `96cf898`) completed successfully:
SDK/NDK provisioning, checksum-verified native dependency build, JVM tests,
lint, debug APK, and instrumentation-test APK. The tag release path additionally
builds and publishes the signed APK; see `docs/release.md`.

### Lint

```bash
/opt/gradle/bin/gradle --no-daemon -Pabis=arm64-v8a :app:lintDebug
/opt/gradle/bin/gradle --no-daemon :app:lintRelease
```

Result: **pass** (0 errors; dependency-version and cosmetic warnings remain).

### Signed release / R8

```bash
/opt/gradle/bin/gradle --no-daemon :app:assembleRelease :app:testReleaseUnitTest :app:lintRelease
```

Result: **pass**. `app/build/outputs/apk/release/app-release.apk` is minified,
resource-shrunk, and signed. APK signature verified with `apksigner` (v2 + v3).
JNI callback method names were checked in the R8 output with `dexdump` and
remain unobfuscated.

Published `v1.0.2` GitHub Release asset (built by GitHub Actions, verified with
`apksigner` and `aapt2`, and exercised on the Android 11 emulator):

```
name:         app-release.apk
versionName:  1.0.2
versionCode:  14
size:         6,904,443 bytes
sha256:       38e599042e9b3277ba15c797f14d22c22cdbda6cd3e1c23b56736561700fc5e2
cert sha256:  834d2a58261a6c4113a3170953c1eea4a30d65ebc5ba4386408f09039dd00c9c
```

The signed release APK was installed on the emulator, launched, and ran the
mbedTLS crypto self-test successfully under R8. A CI-built APK for a tag uses
the tag's `APP_VERSION_CODE` and a new signing timestamp, so its byte hash can
differ from a local build. Compare the signing certificate digest and `aapt2`
badging.

`v1.0.0` and `v1.0.1` are marked superseded/pre-release: they contained an
Activity initialization crash; v1.0.1 also lacked the final TUN delegation fix.

### Instrumentation test APK

```bash
/opt/gradle/bin/gradle --no-daemon :app:assembleDebugAndroidTest
```

Result: **pass**. Five tests were executed at v1.0.2 (nine after the ADR-004
import fix) on an Android 11 (API 30) x86_64 emulator with `am instrument`; all
five passed:

- native engine loads, core version is 3.9, crypto self-test passes (mbedTLS is
  built with `MBEDTLS_SELF_TEST`);
- malformed profile is rejected by core;
- native session can be created and destroyed;
- Android Keystore AES-GCM encrypt/decrypt round trip;
- self-contained profile import through `ConfigImporter`/Core merge+eval,
  encrypted persistence, selection, rename, emoji update, and deletion.

## Username/password-only profile import fix (2026-11-10)

Context: importing provider profiles that sign in with a username/password and
have no client certificate/key failed with "External PKI profiles are not
supported" because OpenVPN Core 3.9 reports such profiles as `externalPki`. The
fix and its rationale are in ADR-004 and `docs/profile-import.md`.

Environment: Windows host, JDK 17.0.20, Gradle 8.11.1, NDK 27.2.12479018
(official r27c archive), CMake 3.22.1, ABI `x86_64`, Android 16 (API 36) x86_64
emulator. The pinned Core submodule was checked out at `10c6a56` and the native
dependencies were rebuilt for `x86_64`.

Commands and results:

- `.\gradlew.bat :app:testDebugUnitTest` → **pass**, 36 tests, 0 failures, 0
  errors (10 new `ProfileImportPolicyTest` tests).
- `.\gradlew.bat :app:compileDebugKotlin` → **pass**.
- `.\gradlew.bat :app:lintDebug` → **pass** (0 errors; pre-existing warnings
  only).
- `.\gradlew.bat :app:assembleDebug :app:assembleDebugAndroidTest -Pabis=x86_64`
  → **pass** (`libnativevpn.so` for `x86_64`).
- `adb shell am instrument -w …AndroidJUnitRunner` → **OK (9 tests)**, including
  the new `UserPasswordProfileInstrumentedTest` (4 tests):
  - the real `NCVPN-SG-Singapore-UDP.ovpn` is evaluated by Core 3.9 with
    `error=false`, `externalPki=true`, `autologin=false`;
  - after `ProfileImportPolicy.withoutClientCertificate` the same profile
    evaluates with `error=false` and `externalPki=false`;
  - the production `ConfigImporter` pipeline (merge → eval → adapt → store)
    accepts the profile, stores exactly one `setenv CLIENT_CERT 0` directive and
    `clientCertNotRequired=true` metadata, and a re-import dedupes to the same
    profile id;
  - all 151 provider profiles in the reported set classify as certificate-less
    sign-in profiles (`auth-user-pass`, no `EXTERNAL_PKI` marker).
- Negative control: restoring the old unconditional `externalPki` rejection
  makes the on-device importer test fail; the JVM unit tests still pass, so that
  branch is guarded only by the instrumentation test.

Not verified in that run: a live TLS/auth handshake against the provider (no
credentials were available for that session). A later session verified provider
connectivity with real credentials once the provider-compatibility fixes in
ADR-005 were applied; see "Provider connection compatibility (2026-11-10)" below.

## Provider connection compatibility (2026-11-10)

Context: real provider profiles (an NCVPN `groupedServerList` export with the
user's real credentials) still did not connect after the import and UI fixes.
Two independent causes were found and fixed (ADR-005): legacy-only `tls-cipher`
pins that prevent TLS 1.3 negotiation, and OpenVPN Core's default compression
policy rejecting the provider's server-to-client LZO-ASYM push right after
`CONNECTED`. The failure-reporting defect (silent timeouts) was fixed as well.

Environment: Windows host, JDK 17.0.20, Gradle 8.11.1, NDK 27.2.12479018,
`x86_64`, Android 16 (API 36) x86_64 emulator, real provider credentials.

Results on the fixed debug build:

- **Import normalization:** importing the unmodified original profile logged
  `Profile import: removed a legacy-only tls-cipher pin so the server can
  negotiate TLS 1.3.` The stored profile was re-validated by Core.
- **TLS:** the same profile then negotiated `TLS1-3-AES-256-GCM-SHA384`,
  authenticated, and brought up the tunnel:
  `CONNECTED: …@fra-a42.vpn.wlvpn.com:1194 (69.16.145.14) via /UDP on
  tun/172.21.90.116/ gw=[172.21.90.1/] mtu=1500`.
- **Compression:** `LZO-ASYM … asym=1` from the server is now accepted; no
  `COMPRESS_ERROR` / transport error followed `CONNECTED`, and the Errors filter
  stayed empty.
- **Stability and traffic:** two independent nodes (US and DE) stayed
  `PROTECTED` beyond two minutes with the timer and byte counters increasing;
  `tun0` carried the pushed address, default route, and pushed DNS; a TCP
  connection through the tunnel succeeded; the in-app public-IP check reported
  the provider egress address (`69.16.145.16` vs local `103.175.51.184`).
  Disconnect removed `tun0`, stopped the service, and returned to `INACTIVE`.
- **Failure reporting:** before the logging fix a failing attempt ended as
  `INACTIVE` with empty diagnostics. Now fatal engine events produce an ERROR
  banner and ERROR log row (e.g. "Connection timed out before the TLS handshake
  completed…", "server pushed compression settings that are not allowed…"), and
  a following `DISCONNECTED` event no longer erases the error.
- **Upgrade path:** a profile imported by an earlier app version (stored with
  the legacy `tls-cipher` pin) was connected after the update without
  re-importing: the handshake completed and the (deliberately invalid) test
  credentials produced `AUTH_FAILED` ("Sign-in was rejected") instead of the old
  silent TLS timeout, confirming connect-time normalization.
- **Automated:** 52 JVM unit tests pass (new `VpnController` state-machine tests
  and `tls-cipher` policy tests); lint reports 0 errors.

Residual notes: the in-app public-IP check timed out once through one US node
(transient provider/DNS quirk; it worked on the DE node and tunnel traffic was
independently confirmed); provider byte counters were small (KB) but tunnel data
flow and egress-IP change were confirmed.

## Rekey stability: dynamic tls-crypt on mbedTLS (2026-11-10)

Context: the provider session from ADR-005 stayed up for about 54 minutes and
then disconnected at the first TLS rekey:

```text
02:12:07 INFO UDP send exception: send: Message too long
02:20:18 INFO Transport Error: TLS Keying material export error
02:20:18 INFO DISCONNECTED
02:20:18 ERROR client_connect_unhandled_exception
```

The server had pushed `protocol-flags [cc-exit] [dyn-tls-crypt]`. On the first
rekey, Core tried to export keying material for dynamic tls-crypt, but the
pinned mbedTLS backend returns `false` from `export_keying_material()`. The
resulting `KEY_EXPANSION_ERROR` is not handled by `ClientConnect`, so it became
`client_connect_unhandled_exception`. See ADR-006 for the full trace.

Fix: the CMake build now generates a patched copy of the pinned
`openvpn/ssl/proto.hpp` that only advertises `IV_PROTO_DYN_TLS_CRYPT` when
`SSLLib::SSLAPI::support_key_material_export()` is true, and rejects a
server-pushed `dyn-tls-crypt` flag with a clear server-push error when the
backend cannot export keying material. The submodule commit is unchanged.
`EngineEventMapper` also translates the raw failure into an actionable message;
because Core reports the rekey failure as the generic
`client_connect_unhandled_exception` text, the service supplies the
keying-material hint from the preceding engine log line instead of relying on
the event text alone.

Verification performed on this branch:

```bash
./gradlew --no-daemon \
  :app:testDebugUnitTest \
  :app:lintDebug \
  :app:assembleDebug \
  :app:assembleDebugAndroidTest
```

Result: **pass**. 110 unit tests in 16 suites, 0 failures; lint 0 errors; debug
APK and instrumentation-test APK built. The native target was also built
explicitly with `:app:externalNativeBuildDebug` for `arm64-v8a` and `x86_64`,
and the generated header was inspected to confirm the gated advertisement:

```cpp
if (SSLLib::SSLAPI::support_key_material_export()
    && CryptoAlgs::lookup("SHA256") != CryptoAlgs::NONE
    && CryptoAlgs::lookup("AES-256-CTR") != CryptoAlgs::NONE)
    iv_proto |= IV_PROTO_DYN_TLS_CRYPT;
```

Manual checks still required (a live rekey is time-based and was not run here):

- [ ] On a controlled server, set `reneg-sec 60` (or wait for the provider's
      rekey interval) and keep the tunnel connected past the rekey. Expect no
      `TLS Keying material export error`, no `client_connect_unhandled_exception`,
      and no disconnect.
- [ ] In Diagnostics, confirm this build no longer logs
      `control channel: dynamic tls-crypt enabled` for a server that offers it;
      the session rekeys using the configured control-channel protection.
- [ ] Reconnect and repeat once to rule out a one-off network transition.

Residual notes: the `UDP send exception: send: Message too long` line is a
separate, non-fatal send failure; it is not the cause of the disconnect and was
left as a diagnostic observation. A server that requires dynamic tls-crypt
cannot complete a rekey with the pinned mbedTLS backend; the app now negotiates
without advertising it instead of failing after the session is established.

## Lock/unlock reconnect and traffic counters (2026-11-10)

Two follow-up problems were reported on the same branch:

1. After locking the phone and unlocking it, the app showed
   `Connection timed out before the TLS handshake completed…`. The session had
   already been connected; Core was retrying after the device slept/network
   transitioned, and its `connTimeout` expired. The app returned `false` from
   `pause_on_connection_timeout()` unconditionally, so Core emitted a fatal
   `CONNECTION_TIMEOUT` instead of pausing. `OvpnClient` now returns `true` only
   after the client has reached `CONNECTED`; `PAUSE`/`RESUME` map to
   `RECONNECTING`, and the service retries with `OpenVPNClient::resume()` while
   the network is online. The retry is bounded by `PauseRetryPolicy`: 5 s
   initial delay, doubling to 60 s, at most six attempts per connected session,
   then an explicit "traffic is no longer protected" error. An initial
   connection timeout still produces the existing error. See ADR-007.
2. Download and upload were swapped on Home. Core's TUN counters are named from
   the tunnel device's perspective: `TUN_BYTES_OUT` is written to the TUN
   (server → client, download) and `TUN_BYTES_IN` is read from it (client →
   server, upload). The transport `BYTES_IN`/`BYTES_OUT` fallback uses the
   socket's perspective and is already in the app's order. The mapping now
   keeps `bytesIn` = download and `bytesOut` = upload and never mixes the two
   directions when TUN counters are only partially populated.

Verification performed on this branch:

```bash
./gradlew --no-daemon \
  :app:testDebugUnitTest \
  :app:lintDebug \
  :app:assembleDebug \
  :app:assembleDebugAndroidTest
```

Result: **pass**. 110 unit tests in 16 suites, 0 failures; lint 0 errors; debug
APK and instrumentation-test APK built. `:app:externalNativeBuildDebug` built
`arm64-v8a` and `x86_64`. New coverage: `NativeEngineStatsTest` pins the
download/upload direction (including the transport fallback and partial TUN
counters), `EngineEventMapperTest` covers `PAUSE`/`RESUME`, and
`PauseRetryPolicyTest` pins the backoff/cap of the bounded resume policy.

Manual checks still required:

- [ ] Connect, lock the phone, wait longer than `connTimeout` (60 s), then
      unlock. Expect the state to move to Reconnecting and back to Connected
      without a fatal timeout banner.
- [ ] While reconnecting, tap Disconnect: the service stops and no retry loop
      remains.
- [ ] Leave the session paused against a reachable network but an unreachable
      server: after six bounded attempts the app must show the explicit
      "could not reconnect / traffic is no longer protected" error and stop
      claiming "Reconnecting".
- [ ] Confirm that while reconnecting the notification/state do not claim the
      device is protected; with TUN persistence the interface stays up and
      ordinary traffic is dropped/blocked until the tunnel returns (see
      "TUN persistence manual checks" below).
- [ ] Download a known file and confirm the Home "Download" counter grows;
      upload a file and confirm "Upload" grows.
- [ ] Confirm a first connection to an unreachable server still ends with the
      actionable connection-timeout error.

Residual risk (historical for that 2026-11-10 branch): a paused session tore
down the old TUN, and Android restored the underlying network, so traffic was
unprotected until a resume attempt succeeded and the app forced
`tunPersist = false`. **That is superseded by the android-native TUN
persistence change (A1, ADR-007 addendum):** in-session reconnects now keep the
TUN up and ordinary traffic is blocked until the tunnel is back; the TUN is
closed on final disconnect, captive-portal pause, fatal error,
dynamic-challenge restart, `onRevoke` and retry give-up. See the section below
and matrix rows L-48–L-51.

## TUN persistence manual checks (android-native A1)

The leak-test matrix rows live in
[`docs/security/leak-test-matrix.md`](security/leak-test-matrix.md) §5.11:

- [ ] **L-48 Pause/resume:** force a post-connect `PAUSE`, restore the network.
      The TUN/fd stays up; ordinary traffic is dropped/blocked while Home says
      "Reconnecting…" + "Internet traffic is blocked until the VPN is back.";
      split-tunnel excluded apps still bypass (and the UI adds the caveat);
      after retry give-up the TUN closes and the error says traffic is no
      longer protected.
- [ ] **L-49 Wi-Fi ↔ cellular handover:** `reconnect(0)` after the network
      change reuses the TUN; no plaintext leak during reconnect; traffic
      resumes through the tunnel.
- [ ] **L-50 Option-change rebuild:** when TunBuilder options change across a
      reconnect (server `RESTART` pushing changed routes/DNS, or changed
      connect-time option), Core builds a new interface with no gap and no
      direct leak.
- [ ] **L-51 Hostname `remote` resuming after `PAUSE` (⚠ known risk):**
      `resume()` clears Core's cached server address, so DNS may be resolved
      inside the blocked persistent TUN and the resume may fail/time out.
      Device-test with a hostname (not IP literal) `remote` and record DNS and
      reconnect behaviour before claiming this works.
- [ ] **L-52 First-connect retry before any CONNECTED:** with a black-holed
      network on first connect, Core may emit `RECONNECTING` before a TUN
      exists. Home must say "Still trying to reach the server. Traffic is not
      protected until the VPN connects." (not "traffic is blocked"); only after
      a real `CONNECTED` does an in-session reconnect say traffic is blocked.

Also verify on a real device/emulator: TLS 1.2 floor (`tls_1_2`) still
negotiates TLS 1.3 when offered but refuses TLS < 1.2; on Android 12+ a
background sticky restart without Always-on stops quietly (no ERROR banner) and
clears the persisted desired-connected choice (A13). The unwiped Core copies
(`ovpncli.cpp` config/credentials, `JniSession::config_` retained for challenge
restart) stay in process memory only and are documented in `docs/security.md`.

## Security hardening pass (2026-11-10)

Follow-up audit against the common VPN-client failure classes (leaks, server
impersonation, platform lifecycle, MTU, supply chain) produced these changes:

- **Always-on VPN start.** Android starts a VpnService with
  `VpnService.SERVICE_INTERFACE` for Always-on/lockdown, not the app's own
  `ACTION_CONNECT`. `MyVpnService` now refreshes the profile index, uses the
  persisted selected profile, and connects with stored credentials. Without this
  the system-level kill switch could never bring the tunnel up.
- **Server certificate usage.** `ProfileImportPolicy.withServerCertificateUsage`
  always enforces canonical `remote-cert-tls server` at import and connect for
  CA-based profiles, replacing any profile-supplied `remote-cert-tls`/
  `remote-cert-ku`/`remote-cert-eku` variant (and empty `verify-x509-name` is
  rejected). This prevents a client certificate signed by the same CA from being
  accepted as the server. The change is logged and idempotent.
- **Metered network inheritance.** `VpnService.Builder.setMetered()` is not
  called: the platform default follows the underlying networks set via
  `setUnderlyingNetworks()` from the NOT_VPN network callback, so metered/
  data-saver status tracks the real underlying network on Android 10+ and is not
  bypassed by an always-unmetered VPN.
- **16 KB page-size alignment.** The native shared library is linked with
  `-Wl,-z,max-page-size=16384`; the built `arm64-v8a` library reports `LOAD`
  alignment `0x4000`.
- **MTU diagnostics.** A `UDP send exception: send: Message too long` engine line
  now produces a Diagnostics warning suggesting a lower `tun-mtu`.
- **Clearer failures.** `CERT_VERIFY_FAIL`, proxy credential failures, and
  `Network Unavailable` session endings now have actionable messages; the raw
  engine detail is still logged.

Verification:

```bash
./gradlew --no-daemon \
  :app:testDebugUnitTest \
  :app:lintDebug \
  :app:assembleDebug \
  :app:assembleDebugAndroidTest
```

Result: **pass**. 110 unit tests in 16 suites, 0 failures; lint 0 errors; debug
and instrumentation-test APKs built. `:app:externalNativeBuildDebug` built
`arm64-v8a` and `x86_64`; `readelf -l` on the arm64 library shows `LOAD`
alignment `0x4000`.

Manual checks still required:

- [ ] Enable Android Always-on VPN for this app. Remove the process with
      `adb shell am kill com.smhasnan.openvpn` (not force-stop, which disables
      background starts until the app is opened again) and confirm the system
      starts the service with `SERVICE_INTERFACE` and the tunnel comes back with
      the persisted selected profile. Repeat after reboot; before the first
      unlock the service cannot restore the tunnel because the app is not
      direct-boot aware, so unlock first and confirm it comes up afterwards.
- [ ] Enable lockdown, disable all networks, and confirm protected traffic is
      blocked.
- [ ] Connect to a server whose certificate is signed by the profile CA but is a
      client certificate; confirm `CERT_VERIFY_FAIL` and no connection. Also
      test a CA-signed server certificate without `serverAuth` EKU: this now
      fails by design (the deliberate compatibility break noted in the
      changelog), and the failure message should name the server-auth usage.
- [ ] Connect on a metered network and confirm the VPN is reported as metered.
- [ ] Install and connect on a 16 KB page-size Android 15 device/emulator.
- [ ] Reproduce an MTU black hole and confirm the new Diagnostics hint appears.

The remaining gaps (DNS leak fail-closed mode, configurable MTU, strict
certificate validation, split tunneling, captive portals, process-death/backoff,
supply-chain monitoring, privacy/store compliance, leak-test matrix) are tracked
in `docs/security-readiness.md` and issues #8–#21.

## Review-fix pass: bounded pause retries, rekey hint, Always-on lifecycle (2026-11-11)

Follow-up from the PR #5 review. Changes in this pass:

- Paused-session retries are bounded by `PauseRetryPolicy` (5 s initial delay,
  doubling to 60 s, at most six attempts per connected session), then the
  session fails visibly with a "traffic is no longer protected" error. The loop
  no longer trusts the JNI `resume()` return value (Core's `resume()` is a
  `void` API that silently ignores a non-paused/halted session), and a `PAUSE`
  racing a user disconnect is ignored.
- The rekey explanation is derived from the engine's keying-material log line,
  because Core reports only `client_connect_unhandled_exception` in the event
  payload; the specific message is now reachable and covered by a test using the
  real payload.
- The generated Core header also rejects a server-pushed `dyn-tls-crypt` with a
  clear server-push error; the patch text is line-ending normalised and the
  generated file is only rewritten when its content changes.
- `<peer-fingerprint>` inline blocks are recognised as an explicit
  server-certificate policy.
- Always-on starts use the explicitly persisted profile id (no silent
  substitution), return `START_STICKY` for the system start, and honour a
  null-intent redelivery only when `isAlwaysOn`; a start racing teardown is
  ignored.
- `CancellationException` is rethrown instead of becoming a spurious global
  error after a user disconnect; the resume job is joined before the native
  session is closed; the MTU warning is logged once per connection.
- Import failure after appending `remote-cert-tls server` now carries the
  engine detail, and dedupe accepts the pre-hardening hash so an upgrade
  re-import is not duplicated.
- Documentation: ADR-006/ADR-007 corrected (unprotected pause window, bounded
  retry cadence, server-push rejection); the `serverAuth` EKU compatibility
  break is called out in the changelog; Always-on/process-death readiness
  statuses downgraded to partial and the force-stop manual check replaced.

Verification performed on this branch:

```bash
./gradlew --no-daemon \
  :app:testDebugUnitTest \
  :app:lintDebug \
  :app:assembleDebug \
  :app:externalNativeBuildDebug -Pabis=x86_64
```

Result: **pass**. 110 unit tests in 16 suites, 0 failures (new
`PauseRetryPolicyTest`, a rekey-hint test using the real event payload, and an
inline `<peer-fingerprint>` test); lint 0 errors; debug APK built. The `x86_64`
native target rebuilt the patched header and compiled it; the generated header
contains both the advertisement guard and the server-push rejection. The same
CMake logic applies to every ABI; `arm64-v8a` was verified before this pass.
Device manual checks above remain required because the retry/Always-on
behaviour needs a real device.

## Security/reliability backlog PR (#8–#21): verification status

This section records what changed in the backlog PR and what is actually
verified for it. Device-level leak tests are **not** claimed; the full matrix is
in `docs/security/leak-test-matrix.md`.

**Automated (JVM/CI):**

- New pure-Kotlin policy objects have JVM tests: `DnsLeakPolicy` (IPv4/IPv6
  normalization, fail-closed decisions, fallback validation, address-family
  filtering), `ProfileTrustPolicy`
  (CA/`tls-remote` acceptance, peer-fingerprint reported but rejected as a sole
  anchor, no-trust rejection, CA-change), `MtuPolicy` (fixed-MTU config
  transform), `ProfileSecurityPolicy`
  (AEAD-only `pull-filter` transform, strict-compression filters, fallback
  cipher, filter stripping, idempotence), `SplitTunnelPolicy`
  (zero-app refusal, stale-package filtering, warning text),
  `CaptivePortalPolicy` (capability interpretation, paused-state honesty), and
  the jittered `PauseRetryPolicy`.
- CI (`android.yml`) runs `:app:testDebugUnitTest`, lint, debug/instrumentation
  APK builds, the packaged-APK **16 KB alignment gate**
  (`scripts/check-16kb-alignment.sh`: every `.so` `LOAD` p_align ≥ 0x4000 and
  `zipalign -c -P 16 4`), and SBOM generation/upload. The scheduled
  `security.yml` runs osv-scanner on the SBOM and gitleaks.

**Local merge-candidate verification (Lead, 2026-11-11, x86_64 on this host):**

- `:app:testDebugUnitTest` — **225 tests / 24 suites / 0 failures / 0 errors**
  (baseline `main`: 110/16).
- `:app:lintDebug` — **0 errors, 45 warnings** (warning count unchanged from
  `main`); `abortOnError=true`.
- `:app:assembleDebug -Pabis=x86_64` and `:app:assembleDebugAndroidTest` —
  **BUILD SUCCESSFUL**.
- `:app:connectedDebugAndroidTest -Pabis=x86_64` on emulator `ncvpnverify`
  (API 36.1) — **9 tests started / 9 finished, 0 failures** (instrumentation
  tests were previously only compiled in CI, never executed on a device).
- `:app:externalNativeBuildDebug -Pabis=x86_64` — **BUILD SUCCESSFUL**: the
  generated `proto.hpp` contains all three patches, and `libnativevpn.so` has
  LOAD `p_align=0x4000`, GNU_RELRO + `BIND_NOW`, and stack-canary/FORTIFY
  imports (`__stack_chk_fail`, `__memcpy_chk`, …).
- `scripts/check-16kb-alignment.sh app/build/outputs/apk/debug/app-debug.apk` —
  **PASS** (both packaged `.so` files, every LOAD p_align `0x4000`;
  `zipalign -c -P 16 4` OK).
- `arm64-v8a` is built and gated by CI only: this host has no arm64 native-deps
  tree, so the local native evidence above is x86_64.
- GitHub Actions on PR #22 (head `3b8db92`): **“Build, test, lint” PASS** —
  both-ABI native builds, unit tests, lint, debug + instrumentation APK, the
  packaged-APK 16 KB gate (4 packaged `.so` files across `arm64-v8a` and
  `x86_64`, every LOAD `p_align=0x4000`, `zipalign -P 16` OK), and SBOM
  generation/upload. The release job is skipped for non-tag refs as designed.

**Locally verified for this documentation/CI change (docs-ci):**

- `bash -n` passes for both new scripts.
- `.github/workflows/*.yml` and `.github/dependabot.yml` parse as YAML.
- `scripts/check-16kb-alignment.sh` correctly **passes** the built
  `x86_64/libnativevpn.so` (`LOAD p_align=0x4000`) and correctly **fails** an
  older/stale packaged APK whose `libnativevpn.so` has `p_align=0x1000`; it also
  passes `zipalign -c -P 16 4` on the current APK. The CI-built fresh APK is
  expected to pass both; that run is the authoritative gate.
- `scripts/generate-sbom.sh` produced a valid CycloneDX 1.5 JSON with 181
  components (OpenVPN Core 3.9 `10c6a56`, mbedTLS 3.6.2, asio 1.24.0,
  fmt 10.2.1, jsoncpp 1.9.6, lz4 1.9.4, NDK 27.2.12479018, and the Gradle
  `releaseRuntimeClasspath` Maven coordinates).

**Live tunnel verification (release 1.4.0, Lead, 2026-11-11):**

A real OpenVPN 2.4 server (`kylemanna/openvpn`, UDP 1194, `ovpn-data` volume,
net30 pool) and the debug `x86_64` APK on emulator `ncvpnverify` (API 36.1)
were used. The profile is a CA-based client profile with no client certificate.

- **Baseline full-tunnel connect** — `PROTECTED`, tunnel IP assigned, traffic
  counters moving, `ping 192.168.255.1` through the tunnel **3/3 packets**
  (`~2-5 ms`); server log shows TLSv1.3, negotiated `AES-256-GCM`,
  `topology net30`, `ifconfig 192.168.255.6 192.168.255.5`. This verifies the
  net30 TUN fix end to end.
- **AEAD-only cipher policy** — selected in Settings, reconnected: `PROTECTED`
  again, server log `Data Channel: using negotiated cipher 'AES-256-GCM'`.
  This verifies the **quoted three-token `pull-filter` syntax** is accepted by
  Core (the previous unquoted four-token form was rejected as a malformed
  option).
- **Strict compression refusal** — server configured with
  `comp-lzo adaptive` + `push "comp-lzo adaptive"`, policy Strict, reconnect:
  the app showed a visible `ERROR` with
  “The server pushed an option this app's security policy refuses…” instead of
  negotiating compression or looping restarts. This verifies both the
  app-level `pull-filter` reject lines and the fail-fast `CLIENT_RESTART`
  handling.
- **Compatibility compression still works** — policy Compatibility against the
  same LZO server: `PROTECTED`, `ping 192.168.255.1` **3/3**, download/upload
  counters moving (29 KB / 49 KB), no compression errors in the server log.
  This verifies the ADR-005 LZO-ASYM provider path is not broken by the strict
  mode.
- **DNS fail-closed** — server restarted with the `dhcp-option DNS` pushes
  removed: the app refused the connection with the explicit
  “The VPN server did not provide a usable DNS resolver…” message and never
  reported `PROTECTED`. Restoring the pushes made the next connection succeed.
- **Release build / R8 smoke test** — the **signed, minified `v1.4.0` APK**
  downloaded from the GitHub Release was installed on the emulator (replacing
  the debug build), reported `versionName=1.4.0` / `versionCode=57`, imported
  the same profile, connected to the live server (`PROTECTED`, `ping
  192.168.255.1` **3/3**, server log `AES-256-GCM`), and showed moving traffic
  counters. This verifies that R8 shrinking/obfuscation, the release signing
  config and the native library all work together, not only in the debug build.
- **Supply chain** — `scripts/generate-sbom.sh` (181 components) scanned with
  `ghcr.io/google/osv-scanner:v2.7.1 scan source -L …sbom.cdx.json` →
  **No issues found** (exit 0). Gitleaks v8.28.0 with `.gitleaks.toml` over the
  full git history → **no leaks found**. The published release APK was
  re-downloaded and re-checked locally: certificate SHA-256
  `834d2a58…00c9c` (v1.3.0 key), `versionName=1.4.0`, `versionCode=57`,
  `arm64-v8a` + `x86_64`, not debuggable, 16 KB alignment OK, and both asset
  hashes matched the GitHub release digests.

**16 KB page-size emulator attempt (2026-11-11):** the
`system-images;android-36.1;google_apis_ps16k;x86_64` image was installed and
a dedicated AVD was booted. The guest ran Android 16 / API 36 with
`getconf PAGE_SIZE` = **16384** (16 KB kernel confirmed). However the app could
not be launched: SurfaceFlinger repeatedly aborted with
`Fatal signal 6 (SIGABRT) … RegionSampling`, restarting `system_server`
(SwiftShader/`swiftshader_indirect` and host-GPU modes both affected), so
`MainActivity` never stayed up. The 16 KB **runtime launch of the app therefore
remains unverified on this host**; the packaged APK (debug and signed release)
is gated for 16 KB alignment in CI, and both the emulator image and AVD were
removed after the attempt.

**Not verified for this PR (device/server required):**

- DNS **fallback** routing (unit-tested only; the fail-closed refusal path was
  tested live, the configured-fallback path was not).
- Split-tunnel packet capture, captive-portal pause/resume, Always-on/lockdown,
  process death/reboot (the emulator has no root to kill the foreground
  service), lifecycle backoff on a real network.
- **16 KB device/emulator app launch.** The `ps16k` image boots (PAGE_SIZE
  16384 verified), but the emulator's SurfaceFlinger/SwiftShader stack crashes
  in a loop on this host, so the app could not be smoke-tested there. The APK
  alignment gate passes in CI for both debug and signed release artifacts; a
  physical 16 KB device or a different emulator host is still required.
- Physical-device leak matrix rows; see `docs/security/leak-test-matrix.md`.
- MASVS/ASVS assessment and independent penetration test (not performed).

## Toolchain and dependency upgrade (v1.5.0, 2026-11-11)

The four skipped Dependabot PRs (AGP 9, Gradle wrapper 9, the Kotlin/AndroidX
group, Compose BOM 2026) were one coordinated upgrade: AGP 9 cannot run on
Gradle 8 and requires Kotlin >= 2.2.10, and the new AndroidX/Compose artifacts
require compileSdk 37 and AGP >= 9.1. The CI workflows were switched to the
project Gradle wrapper first (PR #30), then the toolchain was upgraded (PR #31),
and the dependency updates landed on top (#32 grouped updates, #28 Compose BOM);
every PR passed `Build, test, lint` before merge.

Environment: Windows host, JDK 17.0.20.8, Gradle wrapper **9.9.1**, AGP
**9.5.1**, Kotlin **2.4.21** (AGP built-in Kotlin), compileSdk **37** (platform
`android-37.0`), NDK 27.2.12479018, CMake 3.22.1, ABI `x86_64`, Compose BOM
2026.09.00 (Compose 1.12.1 / Material3 1.4.0).

Commands run and results:

```bash
./gradlew --no-daemon :app:testDebugUnitTest :app:lintDebug \
  :app:assembleDebug :app:assembleDebugAndroidTest
./gradlew --no-daemon :app:assembleRelease :app:lintRelease -Pabis=x86_64
```

- Unit tests: **238 tests / 24 suites / 0 failures** (unchanged from v1.4.0).
- Lint: **0 errors, 22 warnings** (was 45; AGP 9 lint plus the updated
  dependency set).
- Debug APK and instrumentation-test APK build; the release path (R8 full mode,
  resource shrinking, `lintRelease`) builds too.
- 16 KB gate on the debug APK and the release APK
  (`scripts/check-16kb-alignment.sh`): `libnativevpn.so` and the new Compose 1.12
  `libandroidx.graphics.path.so` have every `LOAD` segment `p_align=0x4000`,
  `zipalign -c -P 16 4` OK. Local builds are `x86_64`-only; CI gates both ABIs.
- Native build unchanged: the three generated core-header patches compile in;
  the pre-existing OpenVPN 3 warnings are unchanged.
- SBOM: `scripts/generate-sbom.sh` -> valid CycloneDX, 223 components.
- CI: PR #30 (wrapper), #31 (toolchain), #32 (grouped dependency updates) and
  #28 (Compose BOM) were green; `security.yml` is green on `main` after the
  merges.

Notes and residuals:

- `:app:testReleaseUnitTest` no longer exists: AGP 9 enables the unit-test
  component only for the tested build type by default, so the tag build runs
  `:app:assembleRelease :app:lintRelease` instead.
- The wrapper uses Gradle 9.9.1 rather than 9.9.0: 9.9.1 fixes a critical issue
  where version-catalog values could run as code in generated accessors
  (introduced in Gradle 9.3).
- Hosted runners have no IPv6 route while `services.gradle.org` resolves to IPv6
  first; the wrapper's bootstrap HTTPS connection does not fall back to IPv4, so
  both workflows set `JAVA_OPTS=-Djava.net.preferIPv4Stack=true`.
- Kotlin 2.4.21's official compatibility matrix lists Gradle <= 9.7.0 and
  AGP <= 9.3.1, so AGP 9.5.1 + Gradle 9.9.1 is outside the fully-supported
  window. It builds and passes every gate; revisit when Kotlin/AGP publish a
  supported pairing.
- No app behavior, security-policy or profile-format change: the v1.4.0
  live-tunnel/device verification was not re-run for v1.5.0.

## What is verified vs. not verified

| Check | Status |
|---|---|
| Debug APK builds | ✅ verified |
| Both ABI native libraries build | ✅ verified |
| Unit tests (238 on v1.4.0/v1.5.0; 225 on the backlog branch; 110 on PR #5) | ✅ verified |
| Android lint | ✅ verified |
| Signed, minified release APK | ✅ verified |
| R8 keeps JNI callbacks | ✅ verified by dexdump |
| Instrumentation tests compile | ✅ verified |
| Instrumentation tests execute (9) | ✅ verified on API 30 and API 36 x86_64 emulators |
| App launches on device | ✅ verified on API 30 x86_64 emulator |
| Profile import pipeline | ✅ verified on emulator |
| Real OpenVPN TLS handshake | ✅ verified against controlled OpenVPN 2.7 server |
| Provider connect with real credentials (TLS 1.3 + LZO-ASYM) | ✅ verified on API 36 x86_64 emulator (US + DE nodes, egress IP change) |
| TUN establishment (`10.8.0.2`, MTU 1500) | ✅ verified |
| Packets traverse tunnel (ICMP to `10.8.0.1`) | ✅ verified (3/3) |
| Disconnect cleanup (TUN route removed) | ✅ verified |
| Invalid credentials | ❌ not run |
| Invalid server certificate | ❌ not run |
| Physical device (arm64-v8a) | ❌ not run |
| IPv6 / DNS leak behavior | ❌ not run |
| Wi-Fi ↔ mobile transition | ❌ not run |
| VPN revocation / process death | ❌ not run |
| Notification action tap / QS tile | ❌ not run (notification actions rendered) |
| Fingerprint lock on real hardware | ❌ not run |
| TCP profile | ❌ not run |

The table above describes the PR #5 code base. The security/reliability backlog
PR adds new JVM policy tests, the 16 KB CI gate, and SBOM generation; see the
section above and `docs/security/leak-test-matrix.md` for its verification
status. The v1.5.0 toolchain/dependency upgrade changes no app code; its
unit/lint/native/release gates were re-run (see the v1.5.0 section above).

## Emulator/server evidence

- Emulator: Android 11 (API 30), x86_64, Google APIs image.
- App: debug build, package `com.smhasnan.openvpn.debug`.
- Server: OpenVPN 2.7.0, UDP 1194, TLS 1.3, `AES-256-GCM`, `topology subnet`,
  server pushed `10.8.0.2`, MTU 1500.
- Client Core: 3.9, platform log `android x86_64 64-bit`.
- Server status showed `testclient` with virtual address `10.8.0.2` and byte
  counters; emulator `ip route` showed `10.8.0.0/24 dev tun0 src 10.8.0.2`.
- `adb shell ping -c 3 10.8.0.1` returned 3/3 replies.
- After disconnect, the `tun0` route disappeared.
- The Android DocumentsUI picker opened after the fragment fix. Automated
  selection through the system picker was not scripted; the production
  `ConfigImporter` pipeline was exercised by instrumentation with a private
  `file://` URI, covering merge, eval, encrypted persistence, and selection.
## Required device test plan

Record for every run: device model, Android build, app version/ABI, core
revision `10c6a56`, server software/version, server profile, and test date.

### Setup

1. Install a controlled OpenVPN 2.6+ server with easy-rsa, `tls-crypt` or
   `tls-auth`, `data-ciphers AES-256-GCM`, and no compression.
2. Use a client profile with inline CA/cert/key or a self-contained unified
   profile.
3. Install the APK:
   ```bash
   adb install -r app-release.apk
   ```
4. Watch sanitized diagnostics and `adb logcat` for crashes (never paste real
   credentials into logs).

### Functional matrix

- [ ] Import a valid self-contained profile: listed, selectable, survives app
      restart.
- [ ] Import a malformed profile: clear validation error, no partial profile.
- [ ] Import a profile referencing a missing `ca.crt`: clear error, no silent
      omission.
- [ ] Import `.ovpn` + `ca.crt` + `client.key` together: success.
- [ ] Rename profile: display name changes; connection still works.
- [ ] Change emoji: avatar changes and persists.
- [ ] Delete profile: profile and saved credentials gone.
- [ ] Cancel the system VPN consent dialog: state remains disconnected.
- [ ] Connect with valid credentials: engine emits CONNECTED only after tunnel
      setup.
- [ ] Connect with invalid credentials: AUTH_FAILED; no false connected state.
- [ ] Connect to a server with a bad/expired certificate: connection rejected.
- [ ] Repeated rapid Connect taps: only one session.
- [ ] Cancel during CONNECTING: native session and TUN close.
- [ ] Disconnect: foreground notification removed, TUN removed, socket closed.
- [ ] Reconnect from notification and QS tile.
- [ ] Revoke VPN permission in system settings: tunnel closes, error is shown.
- [ ] Force-stop the app: no stale notification/state; next launch is clean.
- [ ] Toggle Wi-Fi ↔ mobile data while connected: observe core reconnection;
      no stale fd.
- [ ] Kill/restart the app process while connected: no stale native pointer.

### Traffic and leak tests

With a controlled server and known destinations:

- [ ] IPv4 public egress IP changes to the server egress (use the in-app IP
      check and `ipleak.net` / `browserleaks.com/ip`).
- [ ] DNS queries resolve through the pushed DNS servers (controlled resolver
      logs), not the ISP resolver.
- [ ] IPv4-only profile on a dual-stack device: IPv6 traffic is blocked by
      Android's default family policy (and logged).
- [ ] IPv6-enabled profile: IPv6 egress follows the tunnel.
- [ ] Split-tunnel profile: only included routes use the VPN; excluded routes
      behave as configured.
- [ ] Turn off "Block untunneled address families" and confirm the documented
      fallback behavior (this can leak by design).
- [ ] Check `VpnService.protect()` by confirming the OpenVPN transport does not
      recurse into its own tunnel (server sees the handshake; local routes do
      not capture it).

### UI / accessibility

- [ ] Light and dark theme.
- [ ] Large font and display scaling; content remains readable and not clipped.
- [ ] TalkBack labels for connect/disconnect, profile actions, IP refresh.
- [ ] Empty states for no profiles, no logs, no search results, IP error.
- [ ] Success/error import report with multiple files.
- [ ] App lock: enable with fingerprint, background >20 s, unlock; cancel does
      not unlock; disabling requires authentication.
- [ ] Notification permission denied: app still starts FGS and Settings offers
      a shortcut to notification settings.

## Known untested risks

- Native Core / mbedTLS behavior on specific vendor Android builds.
- Vendor-specific foreground-service restrictions and battery optimizations.
- IPv6/DNS behavior under real carrier networks.
- App-lock lifecycle behavior on multi-window/foldable devices.
- Proxy profiles (HTTP proxy path only; HTTPS/PAC unsupported).
- Symmetric compression profiles remain unsupported by policy; asymmetric
  server-to-client LZO (as pushed by some providers) is accepted.
