package com.smhasnan.openvpn.config

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class InlineCredentialPolicyTest {
    @Test
    fun stripsInlineAuthUserPassAndReturnsCredentials() {
        val config = """
            client
            remote example.com 1194
            <auth-user-pass>
            alice
            s3cr3t pass
            </auth-user-pass>
            <ca>
            MIIB
            </ca>
        """.trimIndent() + "\n"

        val scan = InlineCredentialPolicy.strip(config)

        assertNull(scan.rejectedReason)
        assertEquals("alice", scan.username)
        assertEquals("s3cr3t pass", scan.password)
        assertTrue(scan.hasExtractedCredentials)
        assertFalse(scan.config.contains("<auth-user-pass>"))
        assertFalse(scan.config.contains("s3cr3t"))
        assertEquals(1, scan.config.lines().count { it.trim() == "auth-user-pass" })
        // Remaining profile text is preserved.
        assertTrue(scan.config.contains("<ca>"))
        assertTrue(scan.config.contains("remote example.com 1194"))
    }

    @Test
    fun leavesBareAuthUserPassUntouched() {
        val config = "client\nauth-user-pass\nremote example.com 1194\n"
        val scan = InlineCredentialPolicy.strip(config)
        assertNull(scan.rejectedReason)
        assertNull(scan.username)
        assertEquals(config, scan.config)
    }

    @Test
    fun stripsEmptyInlineBlockWithoutCredentials() {
        val config = "client\n<auth-user-pass>\n</auth-user-pass>\n"
        val scan = InlineCredentialPolicy.strip(config)
        assertNull(scan.rejectedReason)
        assertNull(scan.username)
        assertEquals("client\nauth-user-pass\n", scan.config)
    }

    @Test
    fun rejectsInlineProxyCredentials() {
        val config = """
            client
            <http-proxy-user-pass>
            proxyuser
            proxypass
            </http-proxy-user-pass>
        """.trimIndent() + "\n"
        val scan = InlineCredentialPolicy.strip(config)
        assertNull(scan.username)
        assertTrue(scan.rejectedReason != null)
        assertTrue(scan.rejectedReason!!.contains("proxy", ignoreCase = true))
        // The rejected result never echoes the credential values.
        assertFalse(scan.rejectedReason!!.contains("proxypass"))
    }

    @Test
    fun rejectsMalformedInlineAuthBlock() {
        val oneLine = "client\n<auth-user-pass>\nonly-user\n</auth-user-pass>\n"
        val oneScan = InlineCredentialPolicy.strip(oneLine)
        assertTrue(oneScan.rejectedReason != null)
        assertNull(oneScan.username)

        val threeLines = "client\n<auth-user-pass>\nu\np\nextra\n</auth-user-pass>\n"
        assertTrue(InlineCredentialPolicy.strip(threeLines).rejectedReason != null)
    }

    @Test
    fun rejectsUnclosedInlineAuthBlock() {
        val config = "client\n<auth-user-pass>\nalice\nsecret\n"
        val scan = InlineCredentialPolicy.strip(config)
        assertNull(scan.username)
        assertTrue(scan.rejectedReason != null)
        assertTrue(scan.rejectedReason!!.contains("unclosed", ignoreCase = true))
    }
}

class ImportFilePolicyReferencesTest {
    @Test
    fun extractsReferencedCompanionNames() {
        val profile = """
            client
            remote example.com 1194
            ca ca.crt
            cert "client cert.pem"
            key 'client key.pem'
            tls-auth ta.key 1
            tls-crypt-v2 v2.key
            setenv opt auth-user-pass creds.txt
            # ca commented.crt
            ; cert also-commented.pem
            <ca>
            MIIB
            </ca>
            <tls-crypt>
            not-a-file
            </tls-crypt>
        """.trimIndent()

        val names = ImportFilePolicy.referencedCompanionNames(profile)

        assertEquals(
            setOf("ca.crt", "client cert.pem", "client key.pem", "ta.key", "v2.key", "creds.txt"),
            names,
        )
    }

    @Test
    fun ignoresNonReferenceDirectivesAndBareDirectives() {
        val profile = "client\nauth-user-pass\nremote example.com 1194\nverbb 3\n"
        assertTrue(ImportFilePolicy.referencedCompanionNames(profile).isEmpty())
    }

    @Test
    fun stripsDirectoryPrefixesFromReferences() {
        val names = ImportFilePolicy.referencedCompanionNames("client\nca ./certs/ca.crt\n")
        assertEquals(setOf("ca.crt"), names)
    }

    @Test
    fun enforcesCompanionAndTotalSizeCaps() {
        assertEquals(32, ImportFilePolicy.MAX_COMPANIONS)
        assertEquals(16L * 1024 * 1024, ImportFilePolicy.MAX_TOTAL_BYTES)
    }

    @Test
    fun safeCompanionNameStillRejectsUnsafeNames() {
        assertNull(ImportFilePolicy.safeCompanionName("../ca.crt"))
        assertEquals("ca.crt", ImportFilePolicy.safeCompanionName("ca.crt"))
    }
}
