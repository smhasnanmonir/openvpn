package com.smhasnan.openvpn.security

import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyProperties
import java.nio.ByteBuffer
import java.security.KeyStore
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/**
 * AES-256-GCM encryption with a non-exportable key held by Android Keystore.
 *
 * Payload format: `version || ivLength || iv || ciphertext+tag`.
 * Version 2 binds the ciphertext to an associated-data string (store + record
 * id) passed by the caller; version 1 payloads written by older builds were
 * encrypted without AAD and are still decrypted (the version byte disambiguates,
 * so no fallback oracle is introduced). Failed authenticated decryption throws
 * and callers fail closed.
 *
 * The key is a normal AndroidKeyStore AES key: it is **not** StrongBox-backed
 * and does not require the device to be unlocked (`setUserAuthenticationRequired`
 * is off). That is deliberate: the Always-on VPN service must be able to read the
 * profile and credentials after a reboot/while the screen is locked. See
 * `docs/security.md` and ADR-003.
 *
 * Threat model: this protects profile/credential files at rest against another
 * app or an offline filesystem copy. It is not a defense against a rooted
 * device, a compromised OS, or an attacker with the unlocked app process.
 */
class KeystoreSecretBox(private val alias: String) : SecretBox {
    private companion object {
        const val KEYSTORE = "AndroidKeyStore"
        const val TRANSFORMATION = "AES/GCM/NoPadding"
        const val VERSION_LEGACY: Byte = 1
        const val VERSION_AAD: Byte = 2
        const val IV_LENGTH = 12
        const val TAG_BITS = 128
    }

    private val keyStore: KeyStore = KeyStore.getInstance(KEYSTORE).apply { load(null) }

    @Synchronized
    private fun key(): SecretKey {
        val existing = keyStore.getKey(alias, null)
        if (existing is SecretKey) return existing
        val generator = KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, KEYSTORE)
        generator.init(
            KeyGenParameterSpec.Builder(
                alias,
                KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT,
            )
                .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
                .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
                .setKeySize(256)
                .setRandomizedEncryptionRequired(true)
                .build(),
        )
        return generator.generateKey()
    }

    override fun encrypt(plaintext: ByteArray): ByteArray = encrypt(plaintext, ByteArray(0))

    override fun encrypt(plaintext: ByteArray, associatedData: ByteArray): ByteArray {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, key())
        if (associatedData.isNotEmpty()) cipher.updateAAD(associatedData)
        val iv = cipher.iv
        val ciphertext = cipher.doFinal(plaintext)
        return ByteBuffer.allocate(2 + iv.size + ciphertext.size)
            .put(VERSION_AAD)
            .put(iv.size.toByte())
            .put(iv)
            .put(ciphertext)
            .array()
    }

    override fun decrypt(payload: ByteArray): ByteArray = decrypt(payload, ByteArray(0))

    override fun decrypt(payload: ByteArray, associatedData: ByteArray): ByteArray {
        require(payload.size > 2) { "Encrypted payload is too short" }
        val buffer = ByteBuffer.wrap(payload)
        val version = buffer.get()
        require(version == VERSION_LEGACY || version == VERSION_AAD) {
            "Unsupported encrypted payload version"
        }
        val ivLength = buffer.get().toInt() and 0xFF
        require(ivLength in 12..16 && buffer.remaining() > ivLength) { "Invalid encrypted payload" }
        val iv = ByteArray(ivLength).also(buffer::get)
        val ciphertext = ByteArray(buffer.remaining()).also(buffer::get)
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.DECRYPT_MODE, key(), GCMParameterSpec(TAG_BITS, iv))
        // Legacy payloads were written before AAD binding existed; only
        // version 2 or later requires the associated data.
        if (version == VERSION_AAD && associatedData.isNotEmpty()) {
            cipher.updateAAD(associatedData)
        }
        return cipher.doFinal(ciphertext)
    }
}
