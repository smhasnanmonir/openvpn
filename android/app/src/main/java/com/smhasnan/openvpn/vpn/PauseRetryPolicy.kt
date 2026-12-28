package com.smhasnan.openvpn.vpn

import kotlin.random.Random

/**
 * Bounded retry policy for a session that OpenVPN Core put in its `PAUSE` state
 * after a post-connect connection timeout.
 *
 * With TUN persistence enabled the Android VpnService interface stays up while
 * Core is paused, so routed traffic is captured by the dead tunnel and blocked
 * rather than leaking to the underlying network. Core emits `RESUME` and
 * starts a fresh connection attempt when it is asked to; if that attempt keeps
 * timing out, retrying forever would leave the UI claiming "Reconnecting"
 * indefinitely (and a final teardown would remove the interface), so retries
 * use exponential backoff and are capped: after [MAX_ATTEMPTS] the service
 * surfaces an explicit error instead of pretending the tunnel is coming back.
 *
 * The attempt counter is reset whenever the session reaches `CONNECTED`, so a
 * later outage gets its own retry budget.
 */
object PauseRetryPolicy {
    /** First wait before asking Core to resume. */
    const val INITIAL_DELAY_MS = 5_000L

    /** Upper bound for the exponential backoff. */
    const val MAX_DELAY_MS = 60_000L

    /** Resume attempts allowed after a successful connection before giving up. */
    const val MAX_ATTEMPTS = 6

    /**
     * Delay before resume attempt [attempt] (1-based). Doubles from
     * [INITIAL_DELAY_MS] and never exceeds [MAX_DELAY_MS].
     */
    fun delayMsForAttempt(attempt: Int): Long {
        var delay = INITIAL_DELAY_MS
        var doublings = attempt.coerceAtLeast(1) - 1
        while (doublings-- > 0 && delay < MAX_DELAY_MS) {
            delay = (delay * 2).coerceAtMost(MAX_DELAY_MS)
        }
        return delay
    }

    /**
     * Delay before resume attempt [attempt] with full jitter: a uniformly random
     * value in `[base / 2, base]`, where `base = delayMsForAttempt(attempt)`.
     *
     * The deterministic backoff alone makes several devices/processes retry in
     * lockstep after a shared outage. Jitter spreads reconnects while keeping a
     * lower bound, so a device that has just woken up does not thundering-herd
     * the server. The bound also keeps the retry budget within the same
     * order-of-magnitude window as the deterministic policy.
     */
    fun delayMsWithJitter(attempt: Int, random: Random = Random.Default): Long {
        val base = delayMsForAttempt(attempt)
        val lower = base / 2
        val spread = base - lower
        return if (spread <= 0L) base else lower + random.nextLong(spread + 1)
    }

    /** True once the retry budget is exhausted and the session must fail visibly. */
    fun shouldGiveUp(attempts: Int): Boolean = attempts >= MAX_ATTEMPTS
}
