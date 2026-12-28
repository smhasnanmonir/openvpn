package com.smhasnan.openvpn.ui

import com.smhasnan.openvpn.config.ProfileMetadata
import com.smhasnan.openvpn.config.ProfileSummary
import com.smhasnan.openvpn.vpn.VpnState
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class HomeScreenReconnectTextTest {
    private val profile = ProfileSummary(
        id = "id",
        name = "Work",
        emoji = "🛡️",
        metadata = ProfileMetadata(serverHost = "vpn.example.com", serverPort = "1194"),
        createdAt = 1L,
        updatedAt = 2L,
    )

    @Test
    fun reconnectingSaysTrafficIsBlocked() {
        assertEquals("Reconnecting…", connectionHeadline(VpnState.RECONNECTING, paused = false))
        assertEquals(
            "Internet traffic is blocked until the VPN is back.",
            connectionSupporting(
                state = VpnState.RECONNECTING,
                paused = false,
                profile = profile,
                splitTunnelingActive = false,
            ),
        )
    }

    @Test
    fun reconnectingAddsSplitTunnelCaveatWhenActive() {
        val text = connectionSupporting(
            state = VpnState.RECONNECTING,
            paused = false,
            profile = profile,
            splitTunnelingActive = true,
        )
        assertEquals(
            "Internet traffic is blocked until the VPN is back. " +
                "Apps excluded from the VPN still use your normal connection.",
            text,
        )
    }

    @Test
    fun connectingStaysNeutral() {
        assertEquals("Connecting…", connectionHeadline(VpnState.CONNECTING, paused = false))
        val text = connectionSupporting(
            state = VpnState.CONNECTING,
            paused = false,
            profile = profile,
            splitTunnelingActive = false,
        )
        assertFalse(text.contains("protected", ignoreCase = true))
        assertFalse(text.contains("blocked", ignoreCase = true))
    }

    @Test
    fun portalPauseDoesNotClaimBlockedTraffic() {
        val text = connectionSupporting(
            state = VpnState.DISCONNECTED,
            paused = true,
            profile = profile,
            splitTunnelingActive = true,
        )
        assertTrue(text.contains("NOT protected"))
        assertFalse(text.contains("blocked"))
    }
}
