package com.smhasnan.openvpn.settings

import android.content.Context
import android.provider.Settings

/**
 * Best-effort reader for Android's hidden system "always-on VPN" settings, with
 * a preference for the authoritative values published by the running
 * [android.net.VpnService] (`VpnService.isAlwaysOn()` / `isLockdownEnabled()`,
 * API 29+) when available.
 *
 * There is no public Android API that reports whether another app is configured
 * as the always-on VPN, and the platform stores the settings in
 * [Settings.Secure] under keys that are not part of the public SDK surface, so
 * this reader is deliberately defensive:
 *
 *  - every read is wrapped and a failed read returns `null` instead of throwing
 *    (including a `SecurityException` from a restricted OEM build);
 *  - `always_on_vpn_app` is `null` only when the value could not be read
 *    (UNKNOWN, e.g. SecurityException); a successful read that returns null or a
 *    blank string means no app is configured (OFF, represented as ""); a package
 *    name otherwise;
 *  - `always_on_vpn_lockdown` is an `Int` (`0`/`1`) on stock Android but may be
 *    absent (or stored differently) on OEM builds — `null` means "unknown";
 *  - callers must treat unknown values as unknown and must never turn them into
 *    a promise of protection.
 *
 * This class only detects configuration. The app navigates the user to the
 * system VPN screen; it cannot enable, verify, or guarantee a kill switch. Even
 * with lockdown enabled, the system owns enforcement, so UI text must not claim
 * a guaranteed kill switch in any state.
 */
object AlwaysOnVpnStatus {
    /** Raw platform values. `null` means the value could not be read. */
    data class Reading(
        val alwaysOnPackage: String?,
        val lockdownEnabled: Boolean?,
    )

    /**
     * Reads the current Always-on reading, preferring [serviceAlwaysOn] and
     * [serviceLockdown] (published by the running service from
     * `VpnService.isAlwaysOn()`/`isLockdownEnabled()`) whenever they are not
     * `null`, and falling back to the hidden [Settings.Secure] keys otherwise.
     */
    fun read(
        context: Context,
        serviceAlwaysOn: Boolean? = null,
        serviceLockdown: Boolean? = null,
    ): Reading {
        val secure = readSecure(context)
        return merge(
            appPackage = context.packageName,
            securePackage = secure.alwaysOnPackage,
            secureLockdown = secure.lockdownEnabled,
            serviceAlwaysOn = serviceAlwaysOn,
            serviceLockdown = serviceLockdown,
        )
    }

    /** Raw read of the hidden `Settings.Secure` keys only. */
    fun readSecure(context: Context): Reading {
        val resolver = context.applicationContext.contentResolver
        val alwaysOnRaw = try {
            // A successful read that returns null normally means no Always-on
            // VPN is configured (the row is absent), so it maps to "" (OFF).
            // Only an exception below means the value is unreadable (UNKNOWN).
            normalizeSecurePackage(Settings.Secure.getString(resolver, SETTING_ALWAYS_ON_VPN_APP))
        } catch (security: SecurityException) {
            null
        } catch (runtime: RuntimeException) {
            null
        }
        val lockdownRaw = try {
            Settings.Secure.getInt(resolver, SETTING_ALWAYS_ON_VPN_LOCKDOWN, 0)
        } catch (security: SecurityException) {
            null
        } catch (runtime: RuntimeException) {
            null
        }
        return parseReading(alwaysOnRaw, lockdownRaw)
    }

    /**
     * Maps the result of a successful `always_on_vpn_app` read to the package
     * value: `null` from Settings.Secure means the row is absent, i.e. no
     * Always-on VPN is configured (OFF), never "unknown".
     */
    internal fun normalizeSecurePackage(raw: String?): String = raw.orEmpty().trim()

    /**
     * Normalises raw platform values. A blank `alwaysOnRaw` is preserved as an
     * empty string so [AlwaysOnVpnPolicy] classifies it as OFF, while `null`
     * means the value could not be read (UNKNOWN).
     */
    internal fun parseReading(alwaysOnRaw: String?, lockdownRaw: Int?): Reading = Reading(
        alwaysOnPackage = alwaysOnRaw?.trim(),
        lockdownEnabled = lockdownRaw?.let { it != 0 },
    )

    /**
     * Combines the service-published values with the hidden-setting fallback.
     * Non-null service values win: the running `VpnService` reports its own
     * Always-on/lockdown state authoritatively on API 29+.
     */
    internal fun merge(
        appPackage: String,
        securePackage: String?,
        secureLockdown: Boolean?,
        serviceAlwaysOn: Boolean?,
        serviceLockdown: Boolean?,
    ): Reading {
        val lockdown = serviceLockdown ?: secureLockdown
        return when (serviceAlwaysOn) {
            true -> Reading(alwaysOnPackage = appPackage, lockdownEnabled = lockdown)
            false -> {
                // The service says this app is not the Always-on VPN. Keep a
                // different configured package if the hidden setting reports
                // one; never keep our own package (that would contradict the
                // authoritative service value).
                val other = securePackage?.takeIf { it.trim() != appPackage && it.isNotBlank() }
                    ?: if (securePackage != null) "" else null
                Reading(alwaysOnPackage = other, lockdownEnabled = lockdown)
            }
            null -> Reading(alwaysOnPackage = securePackage, lockdownEnabled = lockdown)
        }
    }

    /**
     * Hidden platform setting: package name of the configured always-on VPN.
     * Not public API; may be missing or unreadable on some OEM builds.
     */
    private const val SETTING_ALWAYS_ON_VPN_APP = "always_on_vpn_app"

    /**
     * Hidden platform setting: whether lockdown ("Block connections without
     * VPN") is enabled for the always-on VPN.
     */
    private const val SETTING_ALWAYS_ON_VPN_LOCKDOWN = "always_on_vpn_lockdown"
}
