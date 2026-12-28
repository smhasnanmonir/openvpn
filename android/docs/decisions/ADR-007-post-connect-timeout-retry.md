# ADR-007: Pause and retry post-connect connection timeouts

## Status

Accepted.

## Context

A connected session ended with a fatal banner after the phone was locked and
unlocked:

```text
03:04:11 ERROR Connection timed out before the TLS handshake completed. Check the profile's tls-cipher / tls-version-min options and that the server is reachable.
```

This was not a first connection. The device had been asleep, the network had
likely transitioned, and OpenVPN Core was retrying the connection when its
`connTimeout` expired. Core's behaviour at that point is controlled by
`ClientAPI::OpenVPNClient::pause_on_connection_timeout()`:

- returning `false` makes Core emit `CONNECTION_TIMEOUT` and stop the session;
- returning `true` makes Core enter its `PAUSE` state, keep the blocking
  `connect()` call alive, and emit a `PAUSE` event.

The app previously returned `false` unconditionally. That is correct for a
first connection (the user should see why the profile cannot connect), but it
is wrong for a reconnect after an established tunnel. A transient sleep or
network transition should not turn into a permanent error banner.

## Decision

1. **Track whether this client has ever reached `CONNECTED`.**
   `OvpnClient` sets `reached_connected_` on the `CONNECTED` event and returns it
   from `pause_on_connection_timeout()`. An initial timeout still returns
   `false` and surfaces as `CONNECTION_TIMEOUT`; a post-connect timeout returns
   `true` and enters Core's pause state.
2. **Map `PAUSE` and `RESUME` to `RECONNECTING`.**
   `EngineEventMapper` maps both events to `VpnState.RECONNECTING` and clears any
   previous error. The notification and tile already render that state as
   "Reconnecting" and offer Disconnect.
3. **Resume from the service with a bounded, backed-off retry.** `MyVpnService`
   handles `PAUSE` by starting one retry loop. It waits 5 s before the first
   resume, then backs off exponentially (5, 10, 20, 40, 60 s, capped at 60 s)
   while the state is still `RECONNECTING` and the network is online, and calls
   the new `NativeSession.resume()` JNI entry point (`OpenVPNClient::resume()`).
   `resume()` itself is a `void` Core API and the JNI wrapper cannot report
   whether Core actually left the paused state, so the loop does not trust the
   JNI return value; it keeps retrying until an observed `RESUME`, `CONNECTED`
   or failure event cancels it (see `PauseRetryPolicy`).
   The number of resume attempts is counted per connected session (reset on
   `CONNECTED`). After `PauseRetryPolicy.MAX_ATTEMPTS` (6) failed attempts the
   session is failed visibly with an explicit "traffic is no longer protected"
   error instead of retrying forever. The loop is cancelled on `RESUME`,
   `CONNECTED`, `SESSION_FINISHED`, disconnect and service destruction.
4. **Keep the TUN policy unchanged.** *(Historical; superseded by the
   2026-12-28 addendum below: TUN persistence is now enabled.)* The app used
   `tunPersist = false` and `tun_builder_persist()` returned `false`. Pausing
   tore down the old TUN; resuming created a fresh one through the existing
   `tun_builder_establish` callback.

## Consequences

- Locking the phone or losing the network for longer than `connTimeout` no
  longer leaves the app on a fatal timeout banner after an established
  connection. The UI stays in "Reconnecting" and retries when the network is
  usable.
- A first connection that times out still produces the existing actionable
  error; the change is deliberately scoped to sessions that have already
  reached `CONNECTED`.
- **Historical (superseded by the addendum below): the VPN is down while
  paused, so traffic is not protected during the retry window.** Core's
  `pause()` closed the TUN (the app kept `tunPersist = false`),
  and Android restores the underlying network when the TUN descriptor is closed.
  On devices without Always-on lockdown, traffic can therefore use the
  underlying network while the UI says "Reconnecting". Retries use backoff and
  are capped, after which the app reports an explicit error rather than
  implying the tunnel is coming back. Always-on lockdown keeps its own
  system-level block in this state.
- Retry cadence is driven by Core, not by the service: each resume starts a new
  connection attempt that runs until Core's `connTimeout` (60 s) expires before
  pausing again. The delays in `PauseRetryPolicy` are the waits before asking
  Core to resume, so a dead server is retried roughly once per connection-attempt
  timeout, with growing delays, for at most six attempts.
- A genuinely unreachable server after a successful connection (including one
  selected through the notification's manual Reconnect action) now ends with an
  explicit "could not reconnect / not protected" error after the bounded retry
  budget, instead of an endless Reconnecting state. The foreground notification
  and tile expose Disconnect throughout.
- Between Core tearing down the paused TUN and the resumed client establishing a
  new one there is a real unprotected interval; it lasts until a reconnect
  succeeds, not merely 5 s. This is the same class of gap the app already had
  when a session stopped, but it is longer here and is called out explicitly.
- The new JNI `resume` method is additive; `reconnect` remains unchanged for the
  notification and tile actions.

## Addendum (2026-12-28): TUN persistence (A1)

The android-native branch enabled OpenVPN Core's persistent TUN
(`cfg.tunPersist = true` and `tun_builder_persist()` returns true). This
**supersedes decision item 4** above ("Keep the TUN policy unchanged") and the
consequences that described a torn-down TUN and an unprotected retry window.
The retry policy (bounded backoff + jitter + explicit give-up error) is
unchanged.

**When the TUN fd is kept.** Core keeps and reuses the same TUN fd across
in-session reconnects:

- `PAUSE` → `RESUME` after a post-connect connection timeout;
- `reconnect(0)` after a network change (Wi-Fi ↔ cellular handover);
- automatic restarts after transport errors, ping timeouts, or a server
  `RESTART`.

If the TunBuilder options change, Core builds a new interface and switches to it
with no gap rather than reusing mismatched options.

**When the fd is closed.** The persistent fd is closed on:

- final disconnect (user Disconnect, notification/tile action, service stop);
- captive-portal pause ("Pause VPN to sign in" deliberately tears the tunnel
  down so the portal is reachable);
- a fatal error or the bounded retry give-up;
- a dynamic-challenge restart;
- `onRevoke` (VPN permission revoked or another VPN takes over).

The fd is never persisted across process death or a fresh service start (see
ADR-013): a restarted service creates a fresh native session and a fresh TUN.

**Traffic exposure during reconnect.** While the persistent TUN is up and the
VPN transport is reconnecting, Android keeps routing ordinary internet traffic
into the TUN and Core drops it; it is **blocked**, not leaked. Home shows
"Reconnecting…" with "Internet traffic is blocked until the VPN is back." When
per-app split tunneling is active, apps excluded from the VPN still use the
underlying connection and the screen adds that caveat. A captive-portal pause or
a retry give-up closes the TUN, after which traffic is no longer protected (and
the give-up error says so); Always-on lockdown keeps its own system-level
block. The app still makes no guaranteed-kill-switch claim.

**Known risk — hostname `remote` resuming after `PAUSE`.** Core's `resume()`
clears the cached server address, so a profile whose `remote` is a hostname may
re-resolve DNS while the persistent TUN is blocking the network; the resumed
connection can then fail or time out. This needs device testing (leak-test
matrix L-51) and is flagged here rather than treated as verified. IP-literal
`remote` profiles are unaffected.

**Related changes landed with the same branch:**

- **TLS 1.2 floor:** the native config sets `tlsVersionMinOverride = "tls_1_2"`
  (Core keyword `tls_1_2`), refusing TLS < 1.2 regardless of profile options;
  TLS 1.3 is still negotiated when the server offers it.
- **JNI text encoding:** error/server text crosses JNI as UTF-8 byte arrays
  (decoded leniently in Kotlin) and credentials are passed as UTF-8 bytes,
  rather than modified UTF-8 strings.
- **A13 quiet stop on Android 12+:** a background sticky restart without
  Always-on hits `ForegroundServiceStartNotAllowedException`; the service now
  stops quietly, clears the persisted desired-connected choice, and does not
  show a scary ERROR state.
- **Underlying network selection:** a `NOT_VPN` callback (INTERNET + NOT_VPN,
  validated) selects the underlying network instead of the default-network
  callback that follows the VPN itself.
- **Always-on/lockdown publication:** the service publishes `VpnService.isAlwaysOn()`
  / `isLockdownEnabled()` (API 29+) in `VpnSnapshot.alwaysOn`/`.lockdown`.
- **Unwiped Core copies:** the config and credentials copies inside Core
  (`ovpncli.cpp`) and `JniSession::config_` in `native_bridge.cpp` are not wiped;
  `JniSession::config_` is retained so a dynamic challenge can restart the
  session. They remain process-memory only and are documented in
  `docs/security.md`.

## References

- Issue: [#4](https://github.com/smhasnanmonir/openvpn/issues/4)
- `third_party/openvpn3/openvpn/transport/reconnect_notify.hpp`
- `third_party/openvpn3/openvpn/client/cliconnect.hpp`
  (`conn_timer_callback`, `pause`, `resume`)
- `app/src/main/cpp/engine_adapter/ovpn_client.cpp`
  (`pause_on_connection_timeout`)
- `app/src/main/cpp/engine_adapter/ovpn_client.cpp`
  (`tun_builder_persist`, `tunPersist`)
- `app/src/main/cpp/native_bridge.cpp` (`JniSession::config_`)
- `app/src/main/java/com/smhasnan/openvpn/vpn/MyVpnService.kt`
  (`onPaused`, resume loop, TUN establish)
- `app/src/main/java/com/smhasnan/openvpn/vpn/EngineEventMapper.kt`
