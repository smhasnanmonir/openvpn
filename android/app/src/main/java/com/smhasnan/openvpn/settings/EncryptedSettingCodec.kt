package com.smhasnan.openvpn.settings

import com.smhasnan.openvpn.security.SecretBox
import java.util.Base64

/**
 * Encodes privacy-sensitive setting values (split-tunnel package names,
 * fallback resolvers) as Keystore-encrypted, Base64-wrapped blobs so they do
 * not sit in plaintext SharedPreferences (audit 2026-11-12, finding 4).
 * Decode is fail-soft: corrupt or undecryptable values return null and the
 * caller falls back to the empty default.
 */
object EncryptedSettingCodec {
    fun encode(secretBox: SecretBox, value: String, context: String? = null): String {
        val plaintext = value.toByteArray(Charsets.UTF_8)
        val payload = if (context != null) {
            secretBox.encrypt(plaintext, context.toByteArray(Charsets.UTF_8))
        } else {
            secretBox.encrypt(plaintext)
        }
        return Base64.getEncoder().encodeToString(payload)
    }

    fun decode(secretBox: SecretBox, stored: String?, context: String? = null): String? {
        if (stored.isNullOrBlank()) return null
        return runCatching {
            val payload = Base64.getDecoder().decode(stored)
            val plain = if (context != null) {
                secretBox.decrypt(payload, context.toByteArray(Charsets.UTF_8))
            } else {
                secretBox.decrypt(payload)
            }
            plain.toString(Charsets.UTF_8)
        }.getOrNull()
    }

    /**
     * True when [stored] is a legacy blob written without associated data
     * (SecretBox version 1), so the caller can re-encode it bound to its key.
     * Corrupt/undecodable input returns false.
     */
    fun isLegacy(secretBox: SecretBox, stored: String?): Boolean {
        if (stored.isNullOrBlank()) return false
        return runCatching {
            secretBox.isLegacy(Base64.getDecoder().decode(stored))
        }.getOrDefault(false)
    }
}
