package com.smhasnan.openvpn.config

/**
 * Result of removing credential blocks that OpenVPN Core inlined while merging
 * a profile with companion files.
 *
 * Core's `mergeConfig` reads an `auth-user-pass <file>` (or the proxy
 * equivalent) and writes the username/password into the unified profile as an
 * inline `<auth-user-pass>` block. Persisting that merged profile would store
 * the password inside the profile blob; [InlineCredentialPolicy] strips the
 * block, keeps a bare `auth-user-pass` directive so Core still asks for
 * credentials, and returns the extracted values so the importer can store them
 * in the encrypted credential store instead.
 */
data class InlineCredentialScan(
    val config: String,
    val username: String? = null,
    val password: String? = null,
    val rejectedReason: String? = null,
) {
    val hasExtractedCredentials: Boolean
        get() = username != null
}

/** Credentials extracted from a scan, applying the profile's auth-nocache policy. */
data class ExtractedCredentials(
    val credentials: ProfileCredentials?,
    /** True when the profile supplied a password that must not be persisted. */
    val passwordDropped: Boolean,
)

object InlineCredentialPolicy {
    private const val OPEN_AUTH = "<auth-user-pass>"
    private const val CLOSE_AUTH = "</auth-user-pass>"
    private const val OPEN_PROXY = "<http-proxy-user-pass>"
    private const val CLOSE_PROXY = "</http-proxy-user-pass>"

    private const val INLINE_AUTH_MESSAGE =
        "This profile contains an inline <auth-user-pass> block that is not a username and " +
            "optional password. Remove the inline credentials from the profile and import it again."

    private const val UNCLOSED_AUTH_MESSAGE =
        "This profile contains an unclosed <auth-user-pass> block. Fix the profile and import it again."

    private const val INLINE_PROXY_MESSAGE =
        "This profile contains inline HTTP proxy credentials (<http-proxy-user-pass>), which this " +
            "app cannot store separately from the profile. Remove the proxy credentials from the " +
            "profile and import it again."

    /**
     * Strips inline `<auth-user-pass>` blocks (moving their body into the
     * result) and rejects inline `<http-proxy-user-pass>` blocks, which have no
     * separate encrypted store in this app.
     *
     * The body may be one line (username only, `password = null`) or two lines
     * (username and password).
     */
    fun strip(config: String): InlineCredentialScan {
        val lines = config.split("\n").map { it.trimEnd('\r') }
        val output = ArrayList<String>(lines.size)
        var username: String? = null
        var password: String? = null
        var index = 0
        while (index < lines.size) {
            val trimmed = lines[index].trim()
            when (trimmed) {
                OPEN_AUTH -> {
                    val body = ArrayList<String>()
                    index++
                    var closed = false
                    while (index < lines.size) {
                        val contentLine = lines[index]
                        val contentTrimmed = contentLine.trim()
                        if (contentTrimmed == CLOSE_AUTH) {
                            closed = true
                            index++
                            break
                        }
                        if (contentTrimmed == OPEN_PROXY || contentTrimmed == CLOSE_PROXY) {
                            return InlineCredentialScan(config, rejectedReason = INLINE_AUTH_MESSAGE)
                        }
                        body.add(contentLine)
                        index++
                    }
                    if (!closed) {
                        return InlineCredentialScan(config, rejectedReason = UNCLOSED_AUTH_MESSAGE)
                    }
                    while (body.isNotEmpty() && body.last().isBlank()) body.removeAt(body.size - 1)
                    if (body.isEmpty()) {
                        // Core left an empty block (no credentials were inlined).
                        output.add("auth-user-pass")
                        continue
                    }
                    if (body.size !in 1..2 || body[0].isBlank()) {
                        return InlineCredentialScan(config, rejectedReason = INLINE_AUTH_MESSAGE)
                    }
                    if (username == null) {
                        username = body[0]
                        password = body.getOrNull(1)
                    }
                    output.add("auth-user-pass")
                }

                OPEN_PROXY -> {
                    return InlineCredentialScan(config, rejectedReason = INLINE_PROXY_MESSAGE)
                }

                else -> {
                    output.add(lines[index])
                    index++
                }
            }
        }
        return InlineCredentialScan(
            config = output.joinToString("\n"),
            username = username,
            password = password,
        )
    }

    /**
     * Turns a scan into the credential record to persist. When the profile sets
     * `auth-nocache` ([ProfileMetadata.allowPasswordSave] is false) only the
     * username is kept and [ExtractedCredentials.passwordDropped] reports that
     * the password was deliberately not stored.
     */
    fun extractCredentials(
        scan: InlineCredentialScan,
        allowPasswordSave: Boolean,
    ): ExtractedCredentials {
        val username = scan.username ?: return ExtractedCredentials(null, false)
        val password = scan.password
        val dropped = password != null && !allowPasswordSave
        return ExtractedCredentials(
            credentials = ProfileCredentials(
                username = username,
                password = password.takeIf { allowPasswordSave },
            ),
            passwordDropped = dropped,
        )
    }
}
