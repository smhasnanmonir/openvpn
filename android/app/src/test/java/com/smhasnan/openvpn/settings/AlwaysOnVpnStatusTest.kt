package com.smhasnan.openvpn.settings

import com.smhasnan.openvpn.config.AlwaysOnVpnPolicy
import com.smhasnan.openvpn.config.SystemVpnState
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class AlwaysOnVpnStatusTest {
    private val app = "com.smhasnan.openvpn"

    @Test
    fun emptyAlwaysOnSettingIsOffNotNull() {
        val reading = AlwaysOnVpnStatus.parseReading("", 0)
        assertEquals("", reading.alwaysOnPackage)
        assertEquals(false, reading.lockdownEnabled)
        assertEquals(
            SystemVpnState.OFF,
            AlwaysOnVpnPolicy.classify(app, reading.alwaysOnPackage, reading.lockdownEnabled),
        )
    }

    @Test
    fun blankAlwaysOnSettingIsTrimmedForOffClassification() {
        val reading = AlwaysOnVpnStatus.parseReading("   ", 1)
        assertEquals("", reading.alwaysOnPackage)
        assertEquals(true, reading.lockdownEnabled)
        // A blank package is OFF even if the lockdown flag bit is stale.
        assertEquals(
            SystemVpnState.OFF,
            AlwaysOnVpnPolicy.classify(app, reading.alwaysOnPackage, reading.lockdownEnabled),
        )
    }

    @Test
    fun unreadableSettingStaysNullAsUnknown() {
        val reading = AlwaysOnVpnStatus.parseReading(null, null)
        assertNull(reading.alwaysOnPackage)
        assertNull(reading.lockdownEnabled)
        assertEquals(
            SystemVpnState.UNKNOWN,
            AlwaysOnVpnPolicy.classify(app, reading.alwaysOnPackage, reading.lockdownEnabled),
        )
    }

    @Test
    fun successfulNullReadIsOffNotUnknown() {
        // Settings.Secure.getString returns null (without throwing) when no
        // Always-on VPN has ever been configured; that must map to "" (OFF).
        val normalized = AlwaysOnVpnStatus.normalizeSecurePackage(null)
        assertEquals("", normalized)
        val reading = AlwaysOnVpnStatus.parseReading(normalized, 0)
        assertEquals("", reading.alwaysOnPackage)
        assertEquals(
            SystemVpnState.OFF,
            AlwaysOnVpnPolicy.classify(app, reading.alwaysOnPackage, reading.lockdownEnabled),
        )
        assertEquals("com.example.vpn", AlwaysOnVpnStatus.normalizeSecurePackage(" com.example.vpn "))
    }

    @Test
    fun lockdownIntIsParsed() {
        assertEquals(true, AlwaysOnVpnStatus.parseReading(app, 1).lockdownEnabled)
        assertEquals(false, AlwaysOnVpnStatus.parseReading(app, 0).lockdownEnabled)
        assertEquals(null, AlwaysOnVpnStatus.parseReading(app, null).lockdownEnabled)
    }

    @Test
    fun servicePublishedValuesWinOverHiddenSettings() {
        val merged = AlwaysOnVpnStatus.merge(
            appPackage = app,
            securePackage = "",
            secureLockdown = false,
            serviceAlwaysOn = true,
            serviceLockdown = true,
        )
        assertEquals(app, merged.alwaysOnPackage)
        assertEquals(true, merged.lockdownEnabled)
        assertEquals(
            SystemVpnState.ALWAYS_ON_LOCKDOWN,
            AlwaysOnVpnPolicy.classify(app, merged.alwaysOnPackage, merged.lockdownEnabled),
        )
    }

    @Test
    fun serviceSayingNotAlwaysOnDropsOurStalePackage() {
        val merged = AlwaysOnVpnStatus.merge(
            appPackage = app,
            securePackage = app,
            secureLockdown = true,
            serviceAlwaysOn = false,
            serviceLockdown = false,
        )
        assertEquals("", merged.alwaysOnPackage)
        assertEquals(false, merged.lockdownEnabled)
        assertEquals(
            SystemVpnState.OFF,
            AlwaysOnVpnPolicy.classify(app, merged.alwaysOnPackage, merged.lockdownEnabled),
        )
    }

    @Test
    fun serviceSayingNotAlwaysOnKeepsAnotherConfiguredApp() {
        val merged = AlwaysOnVpnStatus.merge(
            appPackage = app,
            securePackage = "com.example.other",
            secureLockdown = true,
            serviceAlwaysOn = false,
            serviceLockdown = false,
        )
        assertEquals("com.example.other", merged.alwaysOnPackage)
        assertEquals(
            SystemVpnState.OTHER_APP,
            AlwaysOnVpnPolicy.classify(app, merged.alwaysOnPackage, merged.lockdownEnabled),
        )
    }

    @Test
    fun absentServiceValuesFallBackToSecureReading() {
        val merged = AlwaysOnVpnStatus.merge(
            appPackage = app,
            securePackage = app,
            secureLockdown = true,
            serviceAlwaysOn = null,
            serviceLockdown = null,
        )
        assertEquals(app, merged.alwaysOnPackage)
        assertEquals(true, merged.lockdownEnabled)
    }

    @Test
    fun serviceLockdownWinsWhenOnlyLockdownIsPublished() {
        val merged = AlwaysOnVpnStatus.merge(
            appPackage = app,
            securePackage = app,
            secureLockdown = false,
            serviceAlwaysOn = null,
            serviceLockdown = true,
        )
        assertEquals(app, merged.alwaysOnPackage)
        assertEquals(true, merged.lockdownEnabled)
    }
}
