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
    fun acceptsOneLineInlineAuthBlockAsUsernameOnly() {
        val config = "client\n<auth-user-pass>\nalice\n</auth-user-pass>\n"
        val scan = InlineCredentialPolicy.strip(config)
        assertNull(scan.rejectedReason)
        assertEquals("alice", scan.username)
        assertNull(scan.password)
        assertTrue(scan.hasExtractedCredentials)
        assertEquals("client\nauth-user-pass\n", scan.config)
    }

    @Test
    fun rejectsMalformedInlineAuthBlock() {
        val threeLines = "client\n<auth-user-pass>\nu\np\nextra\n</auth-user-pass>\n"
        assertTrue(InlineCredentialPolicy.strip(threeLines).rejectedReason != null)
    }

    @Test
    fun authNocacheDropsInlinedPasswordButKeepsUsername() {
        val scan = InlineCredentialPolicy.strip(
            "client\n<auth-user-pass>\nalice\ns3cr3t\n</auth-user-pass>\n",
        )
        assertEquals("alice", scan.username)
        assertEquals("s3cr3t", scan.password)

        val blocked = InlineCredentialPolicy.extractCredentials(scan, allowPasswordSave = false)
        assertEquals("alice", blocked.credentials?.username)
        assertNull(blocked.credentials?.password)
        assertTrue(blocked.passwordDropped)

        val allowed = InlineCredentialPolicy.extractCredentials(scan, allowPasswordSave = true)
        assertEquals("alice", allowed.credentials?.username)
        assertEquals("s3cr3t", allowed.credentials?.password)
        assertEquals(false, allowed.passwordDropped)
    }

    @Test
    fun extractCredentialsWithoutInlineUsernameReturnsNull() {
        val scan = InlineCredentialPolicy.strip("client\nauth-user-pass\n")
        val extracted = InlineCredentialPolicy.extractCredentials(scan, allowPasswordSave = true)
        assertNull(extracted.credentials)
        assertEquals(false, extracted.passwordDropped)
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

class ProfileDirectiveValidationTest {
    @Test
    fun rejectsIgnoreUnknownOptionCapathAndForwardCompatible() {
        val cases = listOf(
            "client\nignore-unknown-option comp-lzo\n",
            "client\nIgnore-Unknown-Option foo\n",
            "client\ncapath /sdcard/certs\n",
            "client\nsetenv FORWARD_COMPATIBLE 1\n",
            "client\nsetenv forward_compatible 1\n",
            "client\nsetenv opt FORWARD_COMPATIBLE 1\n",
        )
        cases.forEach { config ->
            val reason = ProfileImportPolicy.validateDirectives(config)
            assertTrue("expected rejection for: $config", reason != null)
            assertTrue(reason!!.isNotBlank())
        }
    }

    @Test
    fun rejectsHttpProxyWithAuthfileAndAllowsPlainHttpProxy() {
        val rejected = ProfileImportPolicy.validateDirectives(
            "client\nhttp-proxy proxy.example 8080 /sdcard/auth.txt\n",
        )
        assertTrue(rejected != null)
        assertTrue(rejected!!.contains("authfile"))

        assertNull(ProfileImportPolicy.validateDirectives("client\nhttp-proxy proxy.example 8080\n"))
        // "auto"/"stdin" and file names are a third argument and are rejected too.
        assertTrue(
            ProfileImportPolicy.validateDirectives("client\nhttp-proxy proxy.example 8080 auto\n") != null,
        )
        assertTrue(
            ProfileImportPolicy.validateDirectives("client\nhttp-proxy proxy.example 8080 stdin\n") != null,
        )
    }

    @Test
    fun ignoresCommentedLinesAndInlineBlockContent() {
        val config = """
            client
            # ignore-unknown-option foo
            ; capath /tmp/ca
            <ca>
            ignore-unknown-option inside-block
            -----BEGIN CERTIFICATE-----
            MIIB
            -----END CERTIFICATE-----
            </ca>
            remote example.com 1194
        """.trimIndent()
        assertNull(ProfileImportPolicy.validateDirectives(config))
    }

    @Test
    fun normalProfilesPass() {
        assertNull(
            ProfileImportPolicy.validateDirectives(
                "client\nremote example.com 1194\nauth-user-pass\n<ca>\nMIIB\n</ca>\n",
            ),
        )
    }
}

class IntentImportPolicyTest {
    @Test
    fun viewAcceptsContentUrisOnly() {
        assertEquals(
            listOf("content://com.example.provider/profile.ovpn"),
            IntentImportPolicy.selectUris(
                action = IntentImportPolicy.ACTION_VIEW,
                dataUri = "content://com.example.provider/profile.ovpn",
                dataScheme = "content",
                streamUri = null,
                streamScheme = null,
            ),
        )
        assertTrue(
            IntentImportPolicy.selectUris(
                action = IntentImportPolicy.ACTION_VIEW,
                dataUri = "file:///data/data/com.smhasnan.openvpn/files/x.ovpn",
                dataScheme = "file",
                streamUri = null,
                streamScheme = null,
            ).isEmpty(),
        )
        assertTrue(
            IntentImportPolicy.selectUris(
                action = IntentImportPolicy.ACTION_VIEW,
                dataUri = null,
                dataScheme = null,
                streamUri = null,
                streamScheme = null,
            ).isEmpty(),
        )
    }

    @Test
    fun sendAcceptsContentStreamOnly() {
        assertEquals(
            listOf("content://com.example.provider/profile.ovpn"),
            IntentImportPolicy.selectUris(
                action = IntentImportPolicy.ACTION_SEND,
                dataUri = null,
                dataScheme = null,
                streamUri = "content://com.example.provider/profile.ovpn",
                streamScheme = "content",
            ),
        )
        assertTrue(
            IntentImportPolicy.selectUris(
                action = IntentImportPolicy.ACTION_SEND,
                dataUri = null,
                dataScheme = null,
                streamUri = "file:///data/data/com.smhasnan.openvpn/files/x.ovpn",
                streamScheme = "file",
            ).isEmpty(),
        )
    }

    @Test
    fun otherActionsAreIgnored() {
        assertTrue(
            IntentImportPolicy.selectUris(
                action = "android.intent.action.MAIN",
                dataUri = "content://com.example.provider/profile.ovpn",
                dataScheme = "content",
                streamUri = "content://com.example.provider/profile.ovpn",
                streamScheme = "content",
            ).isEmpty(),
        )
        assertTrue(
            IntentImportPolicy.selectUris(
                action = null,
                dataUri = "content://com.example.provider/profile.ovpn",
                dataScheme = "content",
                streamUri = null,
                streamScheme = null,
            ).isEmpty(),
        )
    }
}
