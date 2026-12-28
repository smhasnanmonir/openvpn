package com.smhasnan.openvpn.settings

/** Persisted preference fields of [AppSettings]. */
enum class SettingField {
    THEME,
    BIOMETRIC,
    BLOCK_FAMILIES,
    AUTO_CHECK_IP,
    REQUIRE_TUNNEL_DNS,
    FALLBACK_DNS,
    MTU_MODE,
    SPLIT_TUNNEL_MODE,
    SPLIT_TUNNEL_PACKAGES,
    COMPRESSION_POLICY,
    CIPHER_POLICY,
}

/**
 * Pure diff between two [AppSettings] snapshots. [SettingsRepository] uses it to
 * write only the preference keys that actually changed, so updating one toggle
 * never re-runs Keystore encryption for unrelated sensitive values (e.g. the
 * split-tunnel app list or the fallback DNS text).
 */
object SettingsDiff {
    fun changed(previous: AppSettings, updated: AppSettings): Set<SettingField> {
        val changed = LinkedHashSet<SettingField>()
        if (updated.themeMode != previous.themeMode) changed += SettingField.THEME
        if (updated.biometricLock != previous.biometricLock) changed += SettingField.BIOMETRIC
        if (updated.blockUnusedFamilies != previous.blockUnusedFamilies) changed += SettingField.BLOCK_FAMILIES
        if (updated.autoCheckIp != previous.autoCheckIp) changed += SettingField.AUTO_CHECK_IP
        if (updated.requireTunnelDns != previous.requireTunnelDns) changed += SettingField.REQUIRE_TUNNEL_DNS
        if (updated.fallbackDnsServers != previous.fallbackDnsServers) changed += SettingField.FALLBACK_DNS
        if (updated.mtuMode != previous.mtuMode) changed += SettingField.MTU_MODE
        if (updated.splitTunnelMode != previous.splitTunnelMode) changed += SettingField.SPLIT_TUNNEL_MODE
        if (updated.splitTunnelPackages != previous.splitTunnelPackages) changed += SettingField.SPLIT_TUNNEL_PACKAGES
        if (updated.compressionPolicy != previous.compressionPolicy) changed += SettingField.COMPRESSION_POLICY
        if (updated.cipherPolicy != previous.cipherPolicy) changed += SettingField.CIPHER_POLICY
        return changed
    }
}
