package com.smhasnan.openvpn.settings

import android.content.Context
import android.content.SharedPreferences
import androidx.compose.runtime.Immutable
import androidx.core.content.edit
import com.smhasnan.openvpn.security.SecretBox
import com.smhasnan.openvpn.vpn.LogLevel
import com.smhasnan.openvpn.vpn.VpnController
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import java.util.concurrent.ScheduledFuture
import java.util.concurrent.ScheduledThreadPoolExecutor
import java.util.concurrent.TimeUnit

enum class ThemeMode { SYSTEM, LIGHT, DARK }

/**
 * User-chosen TUN MTU. [AUTO] keeps the server-pushed value (the historical
 * behaviour); a fixed value overrides the pushed `tun-mtu` for networks whose
 * path MTU is smaller than the tunnel MTU.
 */
enum class MtuMode(val mtu: Int?) {
    AUTO(null),
    MTU1500(1500),
    MTU1400(1400),
    MTU1280(1280),
    ;

    companion object {
        fun fromMtu(mtu: Int): MtuMode = entries.firstOrNull { it.mtu == mtu } ?: AUTO
    }
}

/** Per-app routing policy applied when the TUN is created. */
enum class SplitTunnelMode {
    /** Every app uses the tunnel (default). */
    OFF,

    /** Only the selected apps use the tunnel; everything else bypasses it. */
    INCLUDE_SELECTED,

    /** The selected apps bypass the tunnel; everything else uses it. */
    EXCLUDE_SELECTED,
    ;

    val usesAppList: Boolean
        get() = this != OFF
}

/** Compression policy. Compatibility keeps the provider-compatible LZO-ASYM mode. */
enum class CompressionPolicy {
    /**
     * Accept server-to-client asymmetric compression (ADR-005). Server-pushed
     * compression is accepted, symmetric compression stays refused.
     */
    COMPATIBILITY,

    /**
     * Refuse any server-pushed compression. A server that requires compression
     * fails the connection with an explicit error instead of silently receiving
     * compressed traffic.
     */
    STRICT,
}

/** Data-channel cipher policy applied to the profile at connect time. */
enum class CipherPolicy {
    /** Use the cipher list/directives from the profile (historical behaviour). */
    PROFILE,

    /**
     * Accept only AEAD data ciphers (AES-GCM / ChaCha20-Poly1305). A profile that
     * pins a legacy cipher, or a server that pushes one, fails visibly instead of
     * negotiating a non-AEAD cipher.
     */
    AEAD_ONLY,
}

@Immutable
data class AppSettings(
    val themeMode: ThemeMode = ThemeMode.SYSTEM,
    val biometricLock: Boolean = false,
    val blockUnusedFamilies: Boolean = true,
    /**
     * Automatically check the public IP after connecting. Off by default: in
     * Include split-tunnel mode the check only goes through the tunnel when the
     * app's own package is allowed, and the check contacts a third party, so it
     * is opt-in. Users can still tap "Check IP address" manually.
     */
    val autoCheckIp: Boolean = false,
    /**
     * Fail closed when the server pushes no usable DNS resolver. While enabled a
     * profile without tunnel DNS (and without a configured fallback) cannot
     * connect, so Android can never silently fall back to the underlying
     * network's resolver.
     */
    val requireTunnelDns: Boolean = true,
    /**
     * Optional user-configured DNS servers used through the tunnel when the
     * server pushes none. Comma/space separated IPv4 or IPv6 addresses; parsed
     * and validated by the DNS leak policy.
     */
    val fallbackDnsServers: String = "",
    /** TUN MTU override; [MtuMode.AUTO] uses the pushed value. */
    val mtuMode: MtuMode = MtuMode.AUTO,
    /** Per-app routing policy applied the next time the TUN is created. */
    val splitTunnelMode: SplitTunnelMode = SplitTunnelMode.OFF,
    /** Package names selected for [splitTunnelMode]. */
    val splitTunnelPackages: Set<String> = emptySet(),
    /** Compression policy; compatibility is the provider-compatible default. */
    val compressionPolicy: CompressionPolicy = CompressionPolicy.COMPATIBILITY,
    /** Data-channel cipher policy. */
    val cipherPolicy: CipherPolicy = CipherPolicy.PROFILE,
)

/**
 * The split-tunnel package list and the fallback resolvers are privacy-sensitive
 * metadata; they are stored as [EncryptedSettingCodec] blobs instead of
 * plaintext preferences. Values written by older builds migrate on first read.
 *
 * Persistence is incremental and off the main thread: [update] publishes the new
 * in-memory snapshot immediately and hands the changed keys only to a single
 * background writer thread, so Keystore encryption never runs on the caller's
 * (UI) thread and unrelated sensitive values are not re-encrypted. Fallback DNS
 * edits are coalesced for [DNS_DEBOUNCE_MS] while the user types; the final
 * value is still written even though every keystroke updates in-memory state.
 */
class SettingsRepository(
    context: Context,
    private val secretBox: SecretBox,
) {
    private val prefs: SharedPreferences =
        context.getSharedPreferences("settings", Context.MODE_PRIVATE)

    private val _settings = MutableStateFlow(readSettings())
    val settings: StateFlow<AppSettings> = _settings.asStateFlow()

    private val _selectedProfileId = MutableStateFlow(prefs.getString(KEY_SELECTED_PROFILE, null))
    val selectedProfileId: StateFlow<String?> = _selectedProfileId.asStateFlow()

    private val _desiredConnectedProfileId =
        MutableStateFlow(prefs.getString(KEY_DESIRED_CONNECTED, null))
    /** Profile the user last asked to connect. Survives process death; drives the sticky-service restore. */
    val desiredConnectedProfileId: StateFlow<String?> = _desiredConnectedProfileId.asStateFlow()

    /** Single background writer: Keystore work and disk writes stay off the main thread. */
    private val writer = ScheduledThreadPoolExecutor(1) { runnable ->
        Thread(runnable, "settings-writer").apply { isDaemon = true }
    }.apply { removeOnCancelPolicy = true }

    private val dnsWriteLock = Any()
    private var pendingDnsWrite: ScheduledFuture<*>? = null

    fun update(transform: (AppSettings) -> AppSettings) {
        // Serialise read-modify-write of the snapshot and the scheduling of
        // persistence tasks so concurrent callers cannot persist stale values.
        synchronized(this) {
            val previous = _settings.value
            val updated = transform(previous)
            if (updated == previous) return
            _settings.value = updated
            val changed = SettingsDiff.changed(previous, updated)
            if (changed.isEmpty()) return
            if (SettingField.FALLBACK_DNS in changed) {
                scheduleDnsWrite(updated.fallbackDnsServers)
            }
            val immediate = changed - SettingField.FALLBACK_DNS
            if (immediate.isNotEmpty()) {
                writer.execute { persist(immediate, updated) }
            }
        }
    }

    private fun persist(fields: Set<SettingField>, updated: AppSettings) {
        val editor = prefs.edit()
        if (SettingField.THEME in fields) editor.putString(KEY_THEME, updated.themeMode.name)
        if (SettingField.BIOMETRIC in fields) editor.putBoolean(KEY_BIOMETRIC, updated.biometricLock)
        if (SettingField.BLOCK_FAMILIES in fields) {
            editor.putBoolean(KEY_BLOCK_FAMILIES, updated.blockUnusedFamilies)
        }
        if (SettingField.AUTO_CHECK_IP in fields) editor.putBoolean(KEY_AUTO_IP, updated.autoCheckIp)
        if (SettingField.REQUIRE_TUNNEL_DNS in fields) {
            editor.putBoolean(KEY_REQUIRE_TUNNEL_DNS, updated.requireTunnelDns)
        }
        if (SettingField.MTU_MODE in fields) editor.putString(KEY_MTU_MODE, updated.mtuMode.name)
        if (SettingField.SPLIT_TUNNEL_MODE in fields) {
            editor.putString(KEY_SPLIT_TUNNEL_MODE, updated.splitTunnelMode.name)
        }
        if (SettingField.SPLIT_TUNNEL_PACKAGES in fields) {
            encryptSensitive {
                putSensitive(
                    editor,
                    KEY_SPLIT_TUNNEL_PACKAGES,
                    KEY_SPLIT_TUNNEL_PACKAGES_ENC,
                    updated.splitTunnelPackages.joinToString("\n"),
                )
            }
        }
        if (SettingField.COMPRESSION_POLICY in fields) {
            editor.putString(KEY_COMPRESSION_POLICY, updated.compressionPolicy.name)
        }
        if (SettingField.CIPHER_POLICY in fields) {
            editor.putString(KEY_CIPHER_POLICY, updated.cipherPolicy.name)
        }
        if (SettingField.FALLBACK_DNS in fields) {
            encryptSensitive {
                putSensitive(editor, KEY_FALLBACK_DNS, KEY_FALLBACK_DNS_ENC, updated.fallbackDnsServers)
            }
        }
        editor.apply()
    }

    /**
     * Runs a Keystore encryption step for one sensitive value; a failure is
     * logged (without values) and leaves that one key unsaved, while the rest of
     * the batch is still applied.
     */
    private fun encryptSensitive(block: () -> Unit) {
        runCatching(block).onFailure {
            VpnController.appendLog(
                LogLevel.WARN,
                "Could not encrypt a sensitive setting; it was not saved.",
            )
        }
    }

    private fun scheduleDnsWrite(value: String) {
        synchronized(dnsWriteLock) {
            pendingDnsWrite?.cancel(false)
            pendingDnsWrite = writer.schedule(
                {
                    runCatching {
                        val editor = prefs.edit()
                        encryptSensitive {
                            putSensitive(editor, KEY_FALLBACK_DNS, KEY_FALLBACK_DNS_ENC, value)
                        }
                        editor.apply()
                    }.onFailure {
                        VpnController.appendLog(
                            LogLevel.WARN,
                            "Could not save the fallback DNS setting.",
                        )
                    }
                },
                DNS_DEBOUNCE_MS,
                TimeUnit.MILLISECONDS,
            )
        }
    }

    fun setSelectedProfile(id: String?) {
        prefs.edit().apply {
            if (id == null) remove(KEY_SELECTED_PROFILE) else putString(KEY_SELECTED_PROFILE, id)
        }.apply()
        _selectedProfileId.value = id
    }

    fun selectedProfileIdNow(): String? = _selectedProfileId.value

    /**
     * Records (or clears) the user's connect intent. This is deliberately
     * separate from the native session: a process death must never restore a
     * pointer, only the intent to be connected.
     */
    fun setDesiredConnectedProfile(id: String?) {
        prefs.edit().apply {
            if (id == null) remove(KEY_DESIRED_CONNECTED) else putString(KEY_DESIRED_CONNECTED, id)
        }.apply()
        _desiredConnectedProfileId.value = id
    }

    fun desiredConnectedProfileIdNow(): String? = _desiredConnectedProfileId.value

    fun notificationPermissionRequested(): Boolean = prefs.getBoolean(KEY_NOTIFICATION_PROMPTED, false)

    fun markNotificationPermissionRequested() {
        prefs.edit().putBoolean(KEY_NOTIFICATION_PROMPTED, true).apply()
    }

    fun settingsNow(): AppSettings = _settings.value

    private fun readSettings(): AppSettings = AppSettings(
        themeMode = enumOrDefault(prefs.getString(KEY_THEME, null), ThemeMode.SYSTEM),
        biometricLock = prefs.getBoolean(KEY_BIOMETRIC, false),
        blockUnusedFamilies = prefs.getBoolean(KEY_BLOCK_FAMILIES, true),
        // New installs default off (opt-in); an explicit saved choice is kept.
        autoCheckIp = prefs.getBoolean(KEY_AUTO_IP, false),
        requireTunnelDns = prefs.getBoolean(KEY_REQUIRE_TUNNEL_DNS, true),
        fallbackDnsServers = readSensitive(KEY_FALLBACK_DNS, KEY_FALLBACK_DNS_ENC).orEmpty(),
        mtuMode = enumOrDefault(prefs.getString(KEY_MTU_MODE, null), MtuMode.AUTO),
        splitTunnelMode = enumOrDefault(
            prefs.getString(KEY_SPLIT_TUNNEL_MODE, null),
            SplitTunnelMode.OFF,
        ),
        splitTunnelPackages = readSensitive(KEY_SPLIT_TUNNEL_PACKAGES, KEY_SPLIT_TUNNEL_PACKAGES_ENC)
            ?.split('\n')
            ?.filter(String::isNotBlank)
            ?.toSet()
            .orEmpty(),
        compressionPolicy = enumOrDefault(
            prefs.getString(KEY_COMPRESSION_POLICY, null),
            CompressionPolicy.COMPATIBILITY,
        ),
        cipherPolicy = enumOrDefault(
            prefs.getString(KEY_CIPHER_POLICY, null),
            CipherPolicy.PROFILE,
        ),
    )

    /**
     * Reads a privacy-sensitive value from its encrypted key. A value written
     * by an older build under the plaintext key migrates in place on first
     * read. Corrupt/undecryptable values fall back to the empty default.
     */
    private fun readSensitive(legacyKey: String, encKey: String): String? {
        val stored = prefs.getString(encKey, null)
        EncryptedSettingCodec.decode(secretBox, stored, encKey)?.let { value ->
            if (stored != null && EncryptedSettingCodec.isLegacy(secretBox, stored)) {
                // Upgrade a legacy v1 (no-AAD) blob to the current format bound
                // to this preference key. Best-effort: a transient Keystore
                // failure leaves the old blob readable for the next read.
                runCatching {
                    val upgraded = EncryptedSettingCodec.encode(secretBox, value, encKey)
                    prefs.edit { putString(encKey, upgraded) }
                }
            }
            return value
        }
        val legacy = prefs.getString(legacyKey, null) ?: return null
        if (legacy.isNotBlank()) {
            // Best-effort migration: a transient Keystore failure must not
            // crash startup; the value stays plaintext until the next update.
            runCatching {
                prefs.edit {
                    putString(encKey, EncryptedSettingCodec.encode(secretBox, legacy, encKey))
                    remove(legacyKey)
                }
            }
        }
        return legacy.ifBlank { null }
    }

    /** Writes a sensitive value encrypted (bound to [encKey]) and removes any legacy plaintext copy. */
    private fun putSensitive(
        editor: SharedPreferences.Editor,
        legacyKey: String,
        encKey: String,
        value: String,
    ) {
        editor.remove(legacyKey)
        if (value.isBlank()) {
            editor.remove(encKey)
        } else {
            editor.putString(encKey, EncryptedSettingCodec.encode(secretBox, value, encKey))
        }
    }

    private inline fun <reified T : Enum<T>> enumOrDefault(raw: String?, fallback: T): T =
        raw?.let { runCatching { enumValueOf<T>(it) }.getOrNull() } ?: fallback

    private companion object {
        const val DNS_DEBOUNCE_MS = 300L
        const val KEY_THEME = "theme_mode"
        const val KEY_BIOMETRIC = "biometric_lock"
        const val KEY_BLOCK_FAMILIES = "block_unused_families"
        const val KEY_AUTO_IP = "auto_check_ip"
        const val KEY_REQUIRE_TUNNEL_DNS = "require_tunnel_dns"
        // Legacy plaintext keys: kept only so readSensitive() can migrate them.
        const val KEY_FALLBACK_DNS = "fallback_dns_servers"
        const val KEY_SPLIT_TUNNEL_PACKAGES = "split_tunnel_packages"
        const val KEY_FALLBACK_DNS_ENC = "fallback_dns_servers_enc"
        const val KEY_SPLIT_TUNNEL_PACKAGES_ENC = "split_tunnel_packages_enc"
        const val KEY_MTU_MODE = "mtu_mode"
        const val KEY_SPLIT_TUNNEL_MODE = "split_tunnel_mode"
        const val KEY_COMPRESSION_POLICY = "compression_policy"
        const val KEY_CIPHER_POLICY = "cipher_policy"
        const val KEY_SELECTED_PROFILE = "selected_profile"
        const val KEY_DESIRED_CONNECTED = "desired_connected_profile"
        const val KEY_NOTIFICATION_PROMPTED = "notification_permission_requested"
    }
}
