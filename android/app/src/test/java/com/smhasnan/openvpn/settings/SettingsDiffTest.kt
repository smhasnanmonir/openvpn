package com.smhasnan.openvpn.settings

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class SettingsDiffTest {
    @Test
    fun identicalSnapshotsHaveNoChanges() {
        val base = AppSettings()
        assertTrue(SettingsDiff.changed(base, base.copy()).isEmpty())
    }

    @Test
    fun onlyTheChangedFieldIsReported() {
        val base = AppSettings()
        assertEquals(
            setOf(SettingField.THEME),
            SettingsDiff.changed(base, base.copy(themeMode = ThemeMode.DARK)),
        )
        assertEquals(
            setOf(SettingField.FALLBACK_DNS),
            SettingsDiff.changed(base, base.copy(fallbackDnsServers = "1.1.1.1")),
        )
        assertEquals(
            setOf(SettingField.SPLIT_TUNNEL_PACKAGES),
            SettingsDiff.changed(base, base.copy(splitTunnelPackages = setOf("com.example.app"))),
        )
        assertEquals(
            setOf(SettingField.AUTO_CHECK_IP),
            SettingsDiff.changed(base, base.copy(autoCheckIp = true)),
        )
    }

    @Test
    fun multipleChangesAreAllReported() {
        val base = AppSettings()
        val updated = base.copy(
            biometricLock = true,
            mtuMode = MtuMode.MTU1400,
            compressionPolicy = CompressionPolicy.STRICT,
            cipherPolicy = CipherPolicy.AEAD_ONLY,
        )
        assertEquals(
            setOf(
                SettingField.BIOMETRIC,
                SettingField.MTU_MODE,
                SettingField.COMPRESSION_POLICY,
                SettingField.CIPHER_POLICY,
            ),
            SettingsDiff.changed(base, updated),
        )
    }

    @Test
    fun autoCheckIpDefaultsOffForNewInstalls() {
        assertEquals(false, AppSettings().autoCheckIp)
    }
}
