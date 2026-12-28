package com.smhasnan.openvpn.config

import com.smhasnan.openvpn.security.SecretBox
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class ProfileStoreTest {
    @get:Rule
    val temporaryFolder = TemporaryFolder()

    private val secretBox = FakeSecretBox()

    @Test
    fun savesLoadsAndDeletesProfiles() {
        val store = ProfileStore(temporaryFolder.newFolder("profiles"), secretBox)
        val profile = sampleProfile("id-one", "Work")

        store.save(profile)
        val loaded = store.loadAll()

        assertTrue(loaded.errors.isEmpty())
        assertEquals(1, loaded.profiles.size)
        assertEquals("Work", loaded.profiles.first().summary.name)
        assertEquals("client.ovpn-content", loaded.profiles.first().config)

        store.delete("id-one")
        assertTrue(store.loadAll().profiles.isEmpty())
    }

    @Test
    fun corruptBlobIsReportedWithoutDroppingOtherProfiles() {
        val directory = temporaryFolder.newFolder("profiles-corrupt")
        val store = ProfileStore(directory, secretBox)
        store.save(sampleProfile("good", "Good"))
        directory.resolve("broken.profile").writeText("not ciphertext")

        val loaded = store.loadAll()

        assertEquals(1, loaded.profiles.size)
        assertEquals(1, loaded.errors.size)
    }

    @Test
    fun credentialsNeverPersistChallengeResponse() {
        val directory = temporaryFolder.newFolder("credentials")
        val store = CredentialStore(directory, secretBox)
        store.save(
            "id",
            ProfileCredentials(
                username = "user",
                password = "secret",
                privateKeyPassword = "keypass",
                response = "one-time-code",
            ),
        )

        val loaded = store.load("id")

        assertNotNull(loaded)
        assertEquals("user", loaded!!.username)
        assertEquals("secret", loaded.password)
        assertEquals("keypass", loaded.privateKeyPassword)
        assertNull(loaded.response)

        store.delete("id")
        assertNull(store.load("id"))
    }

    @Test
    fun emptyCredentialsDeleteOnSaveThroughRepositoryContract() {
        val directory = temporaryFolder.newFolder("credentials-empty")
        val store = CredentialStore(directory, secretBox)
        store.save("id", ProfileCredentials())
        assertFalse(store.load("id")?.isEmpty == false)
    }

    @Test
    fun profileAndCredentialBlobsAreBoundToTheirStoreAndId() {
        val aadBox = AssociatedDataRecordingBox()
        val profileDir = temporaryFolder.newFolder("profiles-aad")
        val credentialDir = temporaryFolder.newFolder("credentials-aad")
        val profiles = ProfileStore(profileDir, aadBox)
        val credentials = CredentialStore(credentialDir, aadBox)
        val profile = sampleProfile("profile-id", "Work")

        profiles.save(profile)
        credentials.save("profile-id", ProfileCredentials(username = "u", password = "p"))

        assertTrue(aadBox.seen.contains("profile:profile-id"))
        assertTrue(aadBox.seen.contains("credential:profile-id"))

        aadBox.seen.clear()
        assertEquals("Work", profiles.load("profile-id")?.summary?.name)
        assertNotNull(credentials.load("profile-id"))
        assertEquals(2, aadBox.seen.size)
        assertTrue(aadBox.seen.any { it == "profile:profile-id" })
        assertTrue(aadBox.seen.any { it == "credential:profile-id" })
    }

    @Test
    fun credentialSweepRemovesOrphansAndKeepsValidBlobs() {
        val directory = temporaryFolder.newFolder("credentials-sweep")
        val store = CredentialStore(directory, secretBox)
        store.save("keep", ProfileCredentials(username = "u", password = "p"))
        store.save("orphan", ProfileCredentials(username = "u", password = "p"))

        store.sweepOrphans(setOf("keep"))

        assertNotNull(store.load("keep"))
        assertNull(store.load("orphan"))
    }

    @Test
    fun storedIdsIncludesProfilesThatCannotBeDecryptedAndIgnoresTempFiles() {
        val profileDir = temporaryFolder.newFolder("profiles-ids")
        val profiles = ProfileStore(profileDir, secretBox)
        profiles.save(sampleProfile("good", "Good"))
        profileDir.resolve("broken.profile").writeText("not ciphertext")
        profileDir.resolve("leftover.profile.tmp").writeText("tmp")

        val ids = profiles.storedIds()
        assertEquals(setOf("good", "broken"), ids)

        val credentialDir = temporaryFolder.newFolder("credentials-ids")
        val credentials = CredentialStore(credentialDir, secretBox)
        credentials.save("good", ProfileCredentials(username = "u", password = "p"))
        credentials.save("broken", ProfileCredentials(username = "u", password = "p"))
        credentials.save("gone", ProfileCredentials(username = "u", password = "p"))

        // A profile whose decrypt currently fails ("broken") keeps its credentials.
        credentials.sweepOrphans(profiles.storedIds())
        assertNotNull(credentials.load("good"))
        assertNotNull(credentials.load("broken"))
        assertNull(credentials.load("gone"))
    }

    @Test
    fun legacyProfileBlobIsReEncryptedOnLoad() {
        val directory = temporaryFolder.newFolder("profiles-legacy")
        val box = VersionedSecretBox()
        val store = ProfileStore(directory, box)
        store.save(sampleProfile("legacy-id", "Legacy"))
        val file = directory.resolve("legacy-id.profile")
        val bytes = file.readBytes()
        bytes[0] = VersionedSecretBox.VERSION_LEGACY
        file.writeBytes(bytes)
        assertEquals(VersionedSecretBox.VERSION_LEGACY, file.readBytes()[0])

        val loaded = store.load("legacy-id")
        assertEquals("Legacy", loaded?.summary?.name)
        assertEquals(VersionedSecretBox.VERSION_CURRENT, file.readBytes()[0])
        assertFalse(box.isLegacy(file.readBytes()))
    }

    @Test
    fun legacyProfileBlobIsReEncryptedDuringLoadAll() {
        val directory = temporaryFolder.newFolder("profiles-legacy-all")
        val box = VersionedSecretBox()
        val store = ProfileStore(directory, box)
        store.save(sampleProfile("legacy-all", "LegacyAll"))
        val file = directory.resolve("legacy-all.profile")
        val bytes = file.readBytes()
        bytes[0] = VersionedSecretBox.VERSION_LEGACY
        file.writeBytes(bytes)

        val loaded = store.loadAll()
        assertEquals(1, loaded.profiles.size)
        assertTrue(loaded.errors.isEmpty())
        assertEquals(VersionedSecretBox.VERSION_CURRENT, file.readBytes()[0])
    }

    @Test
    fun credentialPayloadRecordsProfileIdAndRejectsCopiedBlobs() {
        val directory = temporaryFolder.newFolder("credentials-bound")
        val store = CredentialStore(directory, secretBox)
        store.save("alpha", ProfileCredentials(username = "u", password = "p"))
        directory.resolve("beta.credentials").writeBytes(directory.resolve("alpha.credentials").readBytes())

        assertNull(store.load("beta"))
        assertNotNull(store.load("alpha"))
    }

    @Test
    fun legacyCredentialPayloadWithoutProfileIdIsMigrated() {
        val directory = temporaryFolder.newFolder("credentials-legacy")
        val box = VersionedSecretBox()
        val store = CredentialStore(directory, box)
        val legacyJson = JSONObject()
            .put("version", 1)
            .put("username", "u")
            .put("password", "p")
            .toString()
        val file = directory.resolve("legacy-id.credentials")
        file.writeBytes(byteArrayOf(VersionedSecretBox.VERSION_LEGACY) + legacyJson.toByteArray(Charsets.UTF_8))

        val loaded = store.load("legacy-id")
        assertEquals("u", loaded?.username)
        assertEquals("p", loaded?.password)

        val rewritten = file.readBytes()
        assertEquals(VersionedSecretBox.VERSION_CURRENT, rewritten[0])
        val rewrittenJson = JSONObject(String(rewritten, 1, rewritten.size - 1, Charsets.UTF_8))
        assertEquals("legacy-id", rewrittenJson.getString("profileId"))
        // The migrated blob is bound to its id and cannot be copied elsewhere.
        directory.resolve("other.credentials").writeBytes(rewritten)
        assertNull(store.load("other"))
    }

    /** Verifies ProfileStore/CredentialStore pass "kind:id" associated data. */
    private class AssociatedDataRecordingBox : SecretBox {
        val seen = mutableListOf<String>()

        override fun encrypt(plaintext: ByteArray): ByteArray = encrypt(plaintext, ByteArray(0))
        override fun decrypt(payload: ByteArray): ByteArray = decrypt(payload, ByteArray(0))

        override fun encrypt(plaintext: ByteArray, associatedData: ByteArray): ByteArray {
            if (associatedData.isNotEmpty()) seen += associatedData.toString(Charsets.UTF_8)
            return byteArrayOf(7) + plaintext
        }

        override fun decrypt(payload: ByteArray, associatedData: ByteArray): ByteArray {
            if (associatedData.isNotEmpty()) seen += associatedData.toString(Charsets.UTF_8)
            require(payload.firstOrNull() == 7.toByte()) { "bad envelope" }
            return payload.copyOfRange(1, payload.size)
        }
    }

    private fun sampleProfile(id: String, name: String) = StoredProfile(
        summary = ProfileSummary(
            id = id,
            name = name,
            emoji = "🛡️",
            metadata = ProfileMetadata(
                serverHost = "vpn.example.com",
                serverPort = "1194",
                protocol = "udp",
                autologin = false,
            ),
            createdAt = 1L,
            updatedAt = 2L,
            contentHash = "abc",
        ),
        config = "client.ovpn-content",
    )

    private class FakeSecretBox : SecretBox {
        override fun encrypt(plaintext: ByteArray): ByteArray = byteArrayOf(7) + plaintext
        override fun decrypt(payload: ByteArray): ByteArray {
            require(payload.firstOrNull() == 7.toByte()) { "bad envelope" }
            return payload.copyOfRange(1, payload.size)
        }
    }

    /** Envelope with a version byte so legacy (v1) payload re-encryption can be observed. */
    private class VersionedSecretBox : SecretBox {
        override fun encrypt(plaintext: ByteArray): ByteArray =
            byteArrayOf(VERSION_LEGACY) + plaintext

        override fun encrypt(plaintext: ByteArray, associatedData: ByteArray): ByteArray =
            byteArrayOf(VERSION_CURRENT) + plaintext

        override fun decrypt(payload: ByteArray): ByteArray {
            require(payload.isNotEmpty() && (payload[0] == VERSION_LEGACY || payload[0] == VERSION_CURRENT)) {
                "bad version"
            }
            return payload.copyOfRange(1, payload.size)
        }

        override fun decrypt(payload: ByteArray, associatedData: ByteArray): ByteArray =
            decrypt(payload)

        override fun isLegacy(payload: ByteArray): Boolean =
            payload.isNotEmpty() && payload[0] == VERSION_LEGACY

        companion object {
            const val VERSION_LEGACY: Byte = 1
            const val VERSION_CURRENT: Byte = 2
        }
    }
}
