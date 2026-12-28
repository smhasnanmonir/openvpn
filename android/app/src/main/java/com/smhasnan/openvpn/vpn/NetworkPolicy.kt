package com.smhasnan.openvpn.vpn

/** Transport of the underlying (non-VPN) network, reduced to a label. */
enum class UnderlyingTransport { WIFI, CELLULAR, ETHERNET, OTHER }

/**
 * Pure snapshot of the NetworkCapabilities flags the VPN service needs. Kept
 * separate from Android types so the filtering rules are unit-testable on the
 * JVM.
 */
data class UnderlyingNetworkFacts(
    val hasInternet: Boolean,
    val isVpn: Boolean,
    val validated: Boolean = false,
    val notMetered: Boolean = false,
    val transport: UnderlyingTransport = UnderlyingTransport.OTHER,
)

object NetworkCapabilityPolicy {
    /**
     * A network may be used as the VPN's underlying network only when it
     * actually provides Internet access and is not the VPN network itself
     * (following the VPN creates a feedback loop and hides real handovers).
     */
    fun isUsableUnderlying(facts: UnderlyingNetworkFacts): Boolean =
        facts.hasInternet && !facts.isVpn

    fun isOnline(facts: UnderlyingNetworkFacts): Boolean = isUsableUnderlying(facts)

    fun isMetered(facts: UnderlyingNetworkFacts): Boolean = !facts.notMetered

    fun label(facts: UnderlyingNetworkFacts): String = when (facts.transport) {
        UnderlyingTransport.WIFI -> "Wi-Fi"
        UnderlyingTransport.CELLULAR -> "mobile data"
        UnderlyingTransport.ETHERNET -> "Ethernet"
        UnderlyingTransport.OTHER -> "network"
    }

    /**
     * Deterministic choice when several underlying networks match (used on
     * Android versions without registerBestMatchingNetworkCallback). Prefer a
     * validated network, then a faster transport (ETHERNET > WIFI > CELLULAR >
     * OTHER), then the most recently arrived one. The transport rank keeps
     * background cellular kept alive by "Mobile data always active" from
     * beating the default Wi-Fi network.
     */
    fun betterCandidate(
        transportA: UnderlyingTransport,
        validatedA: Boolean,
        arrivalA: Long,
        transportB: UnderlyingTransport,
        validatedB: Boolean,
        arrivalB: Long,
    ): Boolean = when {
        validatedA != validatedB -> validatedA
        transportRank(transportA) != transportRank(transportB) ->
            transportRank(transportA) > transportRank(transportB)
        else -> arrivalA > arrivalB
    }

    private fun transportRank(transport: UnderlyingTransport): Int = when (transport) {
        UnderlyingTransport.ETHERNET -> 3
        UnderlyingTransport.WIFI -> 2
        UnderlyingTransport.CELLULAR -> 1
        UnderlyingTransport.OTHER -> 0
    }
}

object NetworkReconnectPolicy {
    /**
     * Wait this long after the underlying network identity changes before
     * asking OpenVPN Core to reconnect. The debounce coalesces the burst of
     * callbacks Android delivers during a Wi-Fi <-> mobile handover.
     */
    const val DEBOUNCE_MS = 1_500L

    /**
     * Only a change to a different, usable non-VPN network while the session
     * is CONNECTED should schedule a reconnect. Capability updates on the same
     * network, network loss, and other states are left to Core's own reconnect
     * logic.
     */
    fun shouldScheduleReconnect(
        state: VpnState,
        newNetworkId: Long?,
        establishedNetworkId: Long?,
    ): Boolean = state == VpnState.CONNECTED &&
        newNetworkId != null &&
        newNetworkId != establishedNetworkId

    /** Re-check at debounce expiry so a stale timer never reconnects the wrong state/network. */
    fun shouldFire(
        state: VpnState,
        currentNetworkId: Long?,
        scheduledNetworkId: Long,
        establishedNetworkId: Long?,
    ): Boolean = state == VpnState.CONNECTED &&
        currentNetworkId == scheduledNetworkId &&
        scheduledNetworkId != establishedNetworkId
}
