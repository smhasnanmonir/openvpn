package com.smhasnan.openvpn.security

/** Abstraction so storage logic can be tested without Android Keystore. */
interface SecretBox {
    fun encrypt(plaintext: ByteArray): ByteArray
    fun decrypt(payload: ByteArray): ByteArray

    /**
     * Encrypts [plaintext] with [associatedData] authenticated alongside the
     * ciphertext (e.g. store name + record id), so a blob cannot be swapped
     * between records. Implementations without AAD support may ignore it.
     */
    fun encrypt(plaintext: ByteArray, associatedData: ByteArray): ByteArray = encrypt(plaintext)

    /**
     * Decrypts [payload] expecting [associatedData]. Implementations must stay
     * backward compatible with legacy payloads that were written without AAD.
     */
    fun decrypt(payload: ByteArray, associatedData: ByteArray): ByteArray = decrypt(payload)

    /**
     * True when [payload] was written in the legacy format without associated
     * data. Callers use this to re-encrypt upgraded records atomically.
     */
    fun isLegacy(payload: ByteArray): Boolean = false
}
