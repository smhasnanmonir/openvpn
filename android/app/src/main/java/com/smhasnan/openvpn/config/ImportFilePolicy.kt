package com.smhasnan.openvpn.config

/**
 * Pure, testable file-name policy for SAF imports. OpenVPN profiles may
 * reference companion files by name, so companion names are preserved exactly
 * while path separators, control characters, and traversal names are rejected.
 */
object ImportFilePolicy {
    const val MAX_FILE_BYTES = 4L * 1024 * 1024

    /** Maximum number of companion files copied for a single profile import. */
    const val MAX_COMPANIONS = 32

    /** Maximum total bytes (profile + companions) copied for one import. */
    const val MAX_TOTAL_BYTES = 16L * 1024 * 1024

    const val MAX_NAME_LENGTH = 128

    /** Directives whose first argument names a file relative to the profile. */
    private val FILE_REFERENCE_DIRECTIVES = setOf(
        "ca",
        "cert",
        "key",
        "extra-certs",
        "dh",
        "crl-verify",
        "pkcs12",
        "tls-auth",
        "tls-crypt",
        "tls-crypt-v2",
        "secret",
        "auth-user-pass",
        "http-proxy-user-pass",
        "askpass",
        "peer-fingerprint",
    )

    fun isProfileFile(name: String): Boolean = name.endsWith(".ovpn", ignoreCase = true)

    fun safeCompanionName(raw: String): String? {
        if (raw.isBlank() || raw.length > MAX_NAME_LENGTH) return null
        if (raw == "." || raw == ".." || raw.contains('/') || raw.contains('\\')) return null
        if (raw.any { it.isISOControl() }) return null
        return raw
    }

    fun suggestedDisplayName(fileName: String): String {
        val stripped = fileName.substringBeforeLast('.', fileName).trim()
        return if (stripped.isBlank()) "Imported profile" else stripped.take(ProfileNameValidator.MAX_LENGTH)
    }

    /**
     * File names referenced by a profile text via `ca file`, `cert file`,
     * `tls-auth file`, `auth-user-pass file`, etc. Only these companions are
     * copied into the private import directory; arbitrary other selected files
     * are ignored instead of being read and handed to Core.
     */
    fun referencedCompanionNames(profileText: String): Set<String> {
        val names = LinkedHashSet<String>()
        var inBlock = false
        for (rawLine in profileText.lineSequence()) {
            val trimmed = rawLine.trim()
            if (inBlock) {
                // Inline <ca>/<cert>/<key>/<tls-auth> blocks end at the matching tag.
                if (trimmed.startsWith("</") && trimmed.endsWith(">")) inBlock = false
                continue
            }
            if (trimmed.startsWith("<") && trimmed.endsWith(">")) {
                if (!trimmed.startsWith("</") && !trimmed.startsWith("<!--")) inBlock = true
                continue
            }
            if (trimmed.isEmpty() || trimmed.startsWith("#") || trimmed.startsWith(";")) continue
            val tokens = tokenize(stripInlineComment(trimmed))
            if (tokens.isEmpty()) continue
            var directiveIndex = 0
            if (tokens[0].equals("setenv", ignoreCase = true) &&
                tokens.getOrNull(1).equals("opt", ignoreCase = true) &&
                tokens.size >= 4
            ) {
                directiveIndex = 2
            }
            val directive = tokens.getOrNull(directiveIndex)?.lowercase() ?: continue
            if (directive !in FILE_REFERENCE_DIRECTIVES) continue
            val referenced = tokens.getOrNull(directiveIndex + 1)?.trim().orEmpty()
            if (referenced.isBlank()) continue
            val base = referenced.substringAfterLast('/').substringAfterLast('\\')
            if (base.isNotEmpty() && base != "." && base != "..") names.add(base)
        }
        return names
    }

    private fun stripInlineComment(line: String): String {
        var quote: Char? = null
        for (index in line.indices) {
            val char = line[index]
            if (char == '"' || char == '\'') {
                quote = if (quote == char) null else if (quote == null) char else quote
                continue
            }
            if (quote == null && (char == '#' || char == ';') &&
                (index == 0 || line[index - 1].isWhitespace())
            ) {
                return line.substring(0, index)
            }
        }
        return line
    }

    private fun tokenize(line: String): List<String> {
        val tokens = ArrayList<String>()
        val current = StringBuilder()
        var quote: Char? = null
        var tokenStarted = false
        var escaped = false
        for (ch in line) {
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
        if (tokenStarted) tokens.add(current.toString())
        return tokens
    }
}
