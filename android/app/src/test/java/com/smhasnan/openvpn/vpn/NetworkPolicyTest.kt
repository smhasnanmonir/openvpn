package com.smhasnan.openvpn.vpn

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class NetworkPolicyTest {
    @Test
    fun vpnTransportIsNeverAcceptedAsTheUnderlyingNetwork() {
        val vpn = UnderlyingNetworkFacts(hasInternet = true, isVpn = true)
        assertFalse(NetworkCapabilityPolicy.isUsableUnderlying(vpn))
        assertFalse(NetworkCapabilityPolicy.isOnline(vpn))
    }

    @Test
    fun underlyingNetworkRequiresInternetCapability() {
        val noInternet = UnderlyingNetworkFacts(hasInternet = false, isVpn = false)
        assertFalse(NetworkCapabilityPolicy.isUsableUnderlying(noInternet))

        val wifi = UnderlyingNetworkFacts(
            hasInternet = true,
            isVpn = false,
            notMetered = true,
            transport = UnderlyingTransport.WIFI,
        )
        assertTrue(NetworkCapabilityPolicy.isUsableUnderlying(wifi))
        assertTrue(NetworkCapabilityPolicy.isOnline(wifi))
        assertFalse(NetworkCapabilityPolicy.isMetered(wifi))
        assertEquals("Wi-Fi", NetworkCapabilityPolicy.label(wifi))
    }

    @Test
    fun meteredComesFromTheUnderlyingNetworksCapabilities() {
        val cellular = UnderlyingNetworkFacts(
            hasInternet = true,
            isVpn = false,
            notMetered = false,
            transport = UnderlyingTransport.CELLULAR,
        )
        assertTrue(NetworkCapabilityPolicy.isMetered(cellular))
        assertEquals("mobile data", NetworkCapabilityPolicy.label(cellular))
    }

    @Test
    fun candidateChoicePrefersValidatedThenMostRecentNetwork() {
        assertTrue(NetworkCapabilityPolicy.betterCandidate(true, 1L, false, 9L))
        assertFalse(NetworkCapabilityPolicy.betterCandidate(false, 9L, true, 1L))
        assertTrue(NetworkCapabilityPolicy.betterCandidate(true, 2L, true, 1L))
        assertFalse(NetworkCapabilityPolicy.betterCandidate(true, 1L, true, 2L))
    }

    @Test
    fun reconnectSchedulesOnlyForANewUsableNetworkWhileConnected() {
        assertTrue(
            NetworkReconnectPolicy.shouldScheduleReconnect(
                VpnState.CONNECTED,
                newNetworkId = 20L,
                establishedNetworkId = 10L,
            ),
        )
        assertFalse(
            "capability update on the same network must not reconnect",
            NetworkReconnectPolicy.shouldScheduleReconnect(
                VpnState.CONNECTED,
                newNetworkId = 10L,
                establishedNetworkId = 10L,
            ),
        )
        assertFalse(
            "network loss is handled by Core, not by a reconnect nudge",
            NetworkReconnectPolicy.shouldScheduleReconnect(VpnState.CONNECTED, null, 10L),
        )
        assertFalse(
            NetworkReconnectPolicy.shouldScheduleReconnect(
                VpnState.RECONNECTING,
                newNetworkId = 20L,
                establishedNetworkId = 10L,
            ),
        )
        assertFalse(
            NetworkReconnectPolicy.shouldScheduleReconnect(
                VpnState.DISCONNECTED,
                newNetworkId = 20L,
                establishedNetworkId = 10L,
            ),
        )
    }

    @Test
    fun debouncedReconnectOnlyFiresForTheSameStillConnectedNetwork() {
        assertTrue(
            NetworkReconnectPolicy.shouldFire(
                VpnState.CONNECTED,
                currentNetworkId = 20L,
                scheduledNetworkId = 20L,
                establishedNetworkId = 10L,
            ),
        )
        assertFalse(
            "state changed while waiting",
            NetworkReconnectPolicy.shouldFire(
                VpnState.RECONNECTING,
                currentNetworkId = 20L,
                scheduledNetworkId = 20L,
                establishedNetworkId = 10L,
            ),
        )
        assertFalse(
            "network changed again while waiting",
            NetworkReconnectPolicy.shouldFire(
                VpnState.CONNECTED,
                currentNetworkId = 30L,
                scheduledNetworkId = 20L,
                establishedNetworkId = 10L,
            ),
        )
        assertFalse(
            "the session already reconnected on that network",
            NetworkReconnectPolicy.shouldFire(
                VpnState.CONNECTED,
                currentNetworkId = 20L,
                scheduledNetworkId = 20L,
                establishedNetworkId = 20L,
            ),
        )
        assertEquals(1_500L, NetworkReconnectPolicy.DEBOUNCE_MS)
    }
}
