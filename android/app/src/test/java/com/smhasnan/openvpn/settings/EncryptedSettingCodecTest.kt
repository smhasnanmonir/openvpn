package com.smhasnan.openvpn.settings

import com.smhasnan.openvpn.security.SecretBox
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class EncryptedSettingCodecTest {
    /** XOR-with-a-fixed-byte "cipher": deterministic, enough to prove the bytes pass through the box. */
    private val fakeBox = object : SecretBox {
        override fun encrypt(plaintext: ByteArray): ByteArray = plaintext.map { (it.toInt() xor 0x5A).toByte() }.toByteArray()

        override fun decrypt(payload: ByteArray): ByteArray {
            require(payload.isNotEmpty()) { "corrupt" }
            return payload.map { (it.toInt() xor 0x5A).toByte() }.toByteArray()
        }
    }

    @Test
    fun roundTripsSensitiveValues() {
        val stored = EncryptedSettingCodec.encode(fakeBox, "1.1.1.1,2606:4700:4700::1111")
        assertEquals("1.1.1.1,2606:4700:4700::1111", EncryptedSettingCodec.decode(fakeBox, stored))
    }

    @Test
    fun encodedValueIsNotPlaintext() {
        val stored = EncryptedSettingCodec.encode(fakeBox, "com.example.app")
        assert(!stored.contains("com.example.app"))
    }

    @Test
    fun decodeIsFailSoftOnCorruptInput() {
        assertNull(EncryptedSettingCodec.decode(fakeBox, "not-base64-!!!"))
        assertNull(EncryptedSettingCodec.decode(fakeBox, null))
        assertNull(EncryptedSettingCodec.decode(fakeBox, " "))
    }

    @Test
    fun contextIsBoundWhenTheSecretBoxSupportsAssociatedData() {
        val aadBox = object : SecretBox {
            override fun encrypt(plaintext: ByteArray): ByteArray = encrypt(plaintext, ByteArray(0))
            override fun decrypt(payload: ByteArray): ByteArray = decrypt(payload, ByteArray(0))

            override fun encrypt(plaintext: ByteArray, associatedData: ByteArray): ByteArray =
                payload(associatedData) + plaintext

            override fun decrypt(payload: ByteArray, associatedData: ByteArray): ByteArray {
                val prefix = payload(associatedData)
                require(payload.size >= prefix.size && payload.copyOfRange(0, prefix.size).contentEquals(prefix)) {
                    "associated data mismatch"
                }
                return payload.copyOfRange(prefix.size, payload.size)
            }

            private fun payload(associatedData: ByteArray): ByteArray =
                byteArrayOf(2, associatedData.size.toByte()) + associatedData
        }

        val stored = EncryptedSettingCodec.encode(aadBox, "com.example.app", "split_tunnel_packages_enc")
        assertEquals(
            "com.example.app",
            EncryptedSettingCodec.decode(aadBox, stored, "split_tunnel_packages_enc"),
        )
        // A blob bound to one preference key cannot be replayed under another.
        assertNull(EncryptedSettingCodec.decode(aadBox, stored, "fallback_dns_servers_enc"))
    }
}
