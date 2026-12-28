package com.smhasnan.openvpn.config

/**
 * Pure policy for the OpenVPN Core metadata that drives import decisions.
 *
 * OpenVPN 3 Core reports `externalPki=true` whenever a profile has no client
 * `cert`/`key` option. That also covers legitimate username/password-only
 * profiles, which Core can run without a client certificate once it is told
 * that no certificate is needed. This policy inspects the merged profile text
 * so the importer can tell those apart from profiles that really depend on an
 * external PKI provider.
 */
object ProfileImportPolicy {
    /**
     * Core directive that disables the client-certificate requirement for a
     * certificate-less, username/password profile.
     */
    const val CLIENT_CERT_DISABLED_DIRECTIVE = "setenv CLIENT_CERT 0"

    /**
     * A real (not commented-out) `EXTERNAL_PKI ...` or
     * `setenv opt EXTERNAL_PKI ...` directive line.
     */
    private val EXTERNAL_PKI_DIRECTIVE = Regex(
        pattern = "^(?![ \\t]*[#;])[ \\t]*(?:setenv[ \\t]+opt[ \\t]+)?EXTERNAL_PKI(?:[ \\t]+[^\\r\\n]*)?[ \\t\\r]*$",
        options = setOf(RegexOption.IGNORE_CASE, RegexOption.MULTILINE),
    )

    /**
     * A real `auth-user-pass` directive line, its `<auth-user-pass>` block
     * opener, or the `setenv opt auth-user-pass` form.
     */
    private val USER_PASSWORD_AUTH_DIRECTIVE = Regex(
        pattern = "^(?![ \\t]*[#;])[ \\t]*(?:setenv[ \\t]+opt[ \\t]+)?(?:auth-user-pass|<auth-user-pass>)(?:[ \\t]+[^\\r\\n]*)?[ \\t\\r]*$",
        options = setOf(RegexOption.IGNORE_CASE, RegexOption.MULTILINE),
    )

    /** A real `setenv CLIENT_CERT 0` directive line, comments excluded. */
    private val CLIENT_CERT_DISABLED_DIRECTIVE_LINE = Regex(
        pattern = "^(?![ \\t]*[#;])[ \\t]*setenv[ \\t]+CLIENT_CERT[ \\t]+0(?:[ \\t]+[#;][^\\r\\n]*)?[ \\t\\r]*$",
        options = setOf(RegexOption.IGNORE_CASE, RegexOption.MULTILINE),
    )

    /** True when the profile explicitly asks for an external PKI provider. */
    fun declaresExternalPki(config: String): Boolean = EXTERNAL_PKI_DIRECTIVE.containsMatchIn(config)

    /**
     * Server-certificate usage directives that a profile may carry. They are
     * removed and replaced by the app's canonical `remote-cert-tls server`, so a
     * profile cannot narrow the check to e.g. a custom EKU or a KU bit list.
     */
    private val SERVER_CERTIFICATE_USAGE_DIRECTIVE = Regex(
        pattern = "^(?![ \\t]*[#;])[ \\t]*(?:remote-cert-tls|remote-cert-eku|remote-cert-ku)(?:[ \\t]+[^\\r\\n]*)?[ \\t\\r]*$",
        options = setOf(RegexOption.IGNORE_CASE, RegexOption.MULTILINE),
    )

    /**
     * A real `verify-x509-name` directive (including an empty or malformed one,
     * which [validateServerIdentity] rejects).
     */
    private val VERIFY_X509_NAME_DIRECTIVE = Regex(
        pattern = "^(?![ \\t]*[#;])[ \\t]*verify-x509-name(?:[ \\t]+([^\\r\\n]*))?[ \\t\\r]*$",
        options = setOf(RegexOption.IGNORE_CASE, RegexOption.MULTILINE),
    )

    /** A real `ca` directive or `<ca>` block opener. */
    private val CA_DIRECTIVE = Regex(
        pattern = "^(?![ \\t]*[#;])[ \\t]*(?:ca[ \\t]+[^\\r\\n]+|<ca>)[ \\t\\r]*$",
        options = setOf(RegexOption.IGNORE_CASE, RegexOption.MULTILINE),
    )

    private val SERVER_USAGE_LINE = Regex(
        pattern = "(?m)^[ \\t]*remote-cert-tls[ \\t]+server[ \\t\\r]*$",
        options = setOf(RegexOption.IGNORE_CASE),
    )

    /**
     * Returns [config] with any profile-supplied `remote-cert-tls`,
     * `remote-cert-ku` or `remote-cert-eku` lines removed and a canonical
     * `remote-cert-tls server` appended after the CA-based profile.
     *
     * Without this directive a certificate signed by the configured CA is
     * accepted even if it is a client certificate, which is a known
     * server-impersonation risk. Profile-supplied variants are deliberately not
     * trusted: an author could replace `server` with a client EKU or restrict the
     * check to a key-usage bit that a client certificate also has. Profiles that
     * do not carry a CA are left untouched (the trust policy rejects them).
     */
    fun withServerCertificateUsage(config: String): String {
        if (!CA_DIRECTIVE.containsMatchIn(config)) return config
        val lines = config.trimEnd('\n', '\r').split('\n')
        val kept = lines.filterNot { line ->
            SERVER_CERTIFICATE_USAGE_DIRECTIVE.matches(line.trimEnd('\r'))
        }
        val body = kept.joinToString("\n").trimEnd('\n', '\r')
        val cleaned = SERVER_USAGE_LINE.replace(body, "").trimEnd('\n', '\r')
        return "$cleaned\nremote-cert-tls server\n"
    }

    /**
     * Rejects a `verify-x509-name` directive whose server name is missing or
     * empty (`verify-x509-name`, `verify-x509-name ""`), which would otherwise
     * make Core reject the profile with an opaque parse error. Returns a
     * user-facing message, or `null` when the profile is fine.
     */
    fun validateServerIdentity(config: String): String? {
        for (line in config.lineSequence()) {
            val trimmed = line.trim()
            if (trimmed.isEmpty() || trimmed.startsWith("#") || trimmed.startsWith(";")) continue
            val match = VERIFY_X509_NAME_DIRECTIVE.matchEntire(trimmed) ?: continue
            val rawArgs = match.groupValues.getOrNull(1).orEmpty().trim()
            val tokens = splitArguments(rawArgs)
            val name = tokens.getOrNull(0).orEmpty()
            if (name.isBlank()) {
                return "This profile has a verify-x509-name directive with an empty server name. " +
                    "Ask your VPN provider for a corrected profile, or remove the empty " +
                    "verify-x509-name line, then import it again."
            }
        }
        return null
    }

    private const val BLOCKED_DIRECTIVE_MESSAGE_PREFIX =
        "This profile uses a compatibility option that this app blocks for security: "

    /**
     * Rejects profile directives that weaken or bypass option validation
     * (matching the desktop profile policy):
     *
     *  - `ignore-unknown-option` (can silently swallow security-relevant options);
     *  - `setenv FORWARD_COMPATIBLE ...` (changes option parsing for newer clients);
     *  - `capath ...` (references an external CA directory the importer cannot verify);
     *  - `http-proxy host port <authfile>` (an authfile argument is not supported;
     *    only the plain `http-proxy host port` form is allowed).
     *
     * Comments and inline `<...>` block bodies are ignored. Returns a
     * user-facing message, or `null` when no blocked directive is present.
     */
    fun validateDirectives(config: String): String? {
        var inBlock = false
        for (rawLine in config.lineSequence()) {
            val trimmed = rawLine.trim()
            if (inBlock) {
                if (trimmed.startsWith("</") && trimmed.endsWith(">")) inBlock = false
                continue
            }
            if (trimmed.startsWith("<") && trimmed.endsWith(">")) {
                if (!trimmed.startsWith("</") && !trimmed.startsWith("<!--")) inBlock = true
                continue
            }
            if (trimmed.isEmpty() || trimmed.startsWith("#") || trimmed.startsWith(";")) continue
            val tokens = splitArguments(stripInlineComment(trimmed))
            if (tokens.isEmpty()) continue
            val directive = tokens[0].lowercase()
            val blocked = when (directive) {
                "ignore-unknown-option" -> "ignore-unknown-option"
                "capath" -> "capath"
                "setenv" -> if (tokens.drop(1).take(2).any { it.equals("FORWARD_COMPATIBLE", ignoreCase = true) }) {
                    "setenv FORWARD_COMPATIBLE"
                } else {
                    null
                }
                "http-proxy" -> if (tokens.size >= 4 && tokens[3].isNotBlank()) {
                    return "This profile uses http-proxy with an authfile argument, which this app " +
                        "does not support. Remove the authfile argument (use only \"http-proxy host port\"), " +
                        "then import the profile again."
                } else {
                    null
                }
                else -> null
            }
            if (blocked != null) {
                return BLOCKED_DIRECTIVE_MESSAGE_PREFIX + blocked +
                    ". Ask your VPN provider for a standard profile, or remove that line, then import it again."
            }
        }
        return null
    }

    /** Removes a trailing quote-aware `#`/`;` comment outside quotes. */
    private fun stripInlineComment(line: String): String {
        var quote: Char? = null
        var escaped = false
        for (index in line.indices) {
            val char = line[index]
            when {
                escaped -> escaped = false
                char == '\\' && quote != '\'' -> escaped = true
                quote != null -> if (char == quote) quote = null
                char == '"' || char == '\'' -> quote = char
                (char == '#' || char == ';') && (index == 0 || line[index - 1].isWhitespace()) ->
                    return line.substring(0, index)
            }
        }
        return line
    }

    /** True when the profile declares username/password authentication. */
    fun declaresUserPasswordAuth(config: String): Boolean =
        USER_PASSWORD_AUTH_DIRECTIVE.containsMatchIn(config)

    /**
     * Returns [config] with Core's [CLIENT_CERT_DISABLED_DIRECTIVE] appended, or
     * unchanged when that directive is already present. The original directive
     * text is preserved; only trailing newlines are normalized before the
     * directive is appended.
     */
    fun withoutClientCertificate(config: String): String {
        if (CLIENT_CERT_DISABLED_DIRECTIVE_LINE.containsMatchIn(config)) return config
        val body = config.trimEnd('\n', '\r')
        return "$body\n$CLIENT_CERT_DISABLED_DIRECTIVE\n"
    }

    /**
     * A real (not commented-out) `tls-cipher ...` directive line.
     */
    private val TLS_CIPHER_DIRECTIVE = Regex(
        pattern = "^(?![ \\t]*[#;])[ \\t]*tls-cipher[ \\t]+([^\\r\\n]+)[ \\t\\r]*$",
        options = setOf(RegexOption.IGNORE_CASE, RegexOption.MULTILINE),
    )

    /**
     * Removes `tls-cipher` pins that list only legacy TLS 1.2 suites (RSA/DHE,
     * without any ECDHE suite).
     *
     * Many provider exports pin e.g.
     * `TLS-DHE-RSA-WITH-AES-256-CBC-SHA:TLS-DHE-DSS-...:TLS-RSA-...`, which
     * excludes every ECDHE suite. When such a server now answers with TLS 1.3
     * only, the pinned list makes the handshake stall until the connection
     * timeout, with no authentication error. Dropping the pin lets the TLS
     * library negotiate its own safe defaults (TLS 1.3 suites are not selected
     * by `tls-cipher` anyway). Pins that still contain an ECDHE suite are kept
     * untouched, and commented-out lines are never modified.
     */
    fun withNegotiableTlsCiphers(config: String): String {
        if (!TLS_CIPHER_DIRECTIVE.containsMatchIn(config)) return config
        val lines = config.split('\n')
        val result = lines.filterNot { line ->
            val match = TLS_CIPHER_DIRECTIVE.matchEntire(line) ?: return@filterNot false
            val suites = match.groupValues[1]
                .split(':', ' ', '\t')
                .filter { it.isNotBlank() }
            suites.isNotEmpty() && suites.none { it.contains("ECDHE", ignoreCase = true) }
        }
        return if (result.size == lines.size) config else result.joinToString("\n")
    }
}

/** Quote-aware whitespace split for directive arguments (OpenVPN parse_line subset). */
private fun splitArguments(value: String): List<String> {
    val tokens = ArrayList<String>()
    val current = StringBuilder()
    var quote: Char? = null
    var tokenStarted = false
    var escaped = false
    for (ch in value) {
        when {
            escaped -> {
                current.append(ch)
                escaped = false
            }
            ch == '\\' && quote != '\'' -> {
                escaped = true
                tokenStarted = true
            }
            quote != null -> {
                if (ch == quote) quote = null else current.append(ch)
            }
            ch == '"' || ch == '\'' -> {
                quote = ch
                tokenStarted = true
            }
            ch.isWhitespace() -> {
                if (tokenStarted) {
                    tokens.add(current.toString())
                    current.setLength(0)
                    tokenStarted = false
                }
            }
            else -> {
                current.append(ch)
                tokenStarted = true
            }
        }
    }
    if (escaped) current.append('\\')
    if (tokenStarted) tokens.add(current.toString())
    return tokens
}
