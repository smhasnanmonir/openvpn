package com.smhasnan.openvpn.config

import android.content.Context
import android.net.Uri
import android.provider.OpenableColumns
import com.smhasnan.openvpn.nativevpn.NativeEngine
import com.smhasnan.openvpn.util.LogSanitizer
import com.smhasnan.openvpn.vpn.LogLevel
import com.smhasnan.openvpn.vpn.VpnController
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import java.io.File
import java.io.InputStream
import java.security.MessageDigest
import java.util.UUID

private const val CA_CHANGE_WARNING =
    "A profile with this name was imported earlier with a different CA certificate. " +
        "Verify the new CA before trusting this profile."

private const val AUTH_NOCACHE_INLINE_WARNING =
    "This profile disables credential saving; the password from the profile was not stored."

private const val LEGACY_TLS_REMOTE_WARNING =
    "This profile contains a legacy tls-remote line (removed in OpenVPN 2.4). It is not used " +
        "as a trust anchor, but OpenVPN Core still checks it against the server certificate; " +
        "if the connection fails with a tls-remote mismatch, remove that line and re-import."

/**
 * Imports .ovpn documents selected through the Storage Access Framework.
 *
 * The selected files are copied into a private cache directory only long enough
 * for OpenVPN Core to resolve references and merge the profile. The unified
 * profile produced by Core is then encrypted and stored. Nothing is written to
 * shared storage and file contents are never logged.
 */
class ConfigImporter(
    private val context: Context,
    private val repository: ProfileRepository,
) {
    suspend fun import(uris: List<Uri>, autoSelect: Boolean = true): List<ImportOutcome> = withContext(Dispatchers.IO) {
        if (uris.isEmpty()) {
            return@withContext listOf(
                ImportOutcome.Failure("Selection", "Select at least one .ovpn profile."),
            )
        }
        val documents = uris.mapNotNull { uri ->
            val name = displayName(uri)
                ?: uri.lastPathSegment?.substringAfterLast('/')?.takeIf { it.isNotBlank() }
                ?: "profile.ovpn"
            PickedDocument(uri, name)
        }
        val profiles = documents.filter { ImportFilePolicy.isProfileFile(it.name) }
        if (profiles.isEmpty()) {
            return@withContext listOf(
                ImportOutcome.Failure(
                    documents.firstOrNull()?.name ?: "Selection",
                    "No .ovpn file was selected. Pick a profile ending in .ovpn.",
                ),
            )
        }

        val companionDocuments = documents.filterNot { ImportFilePolicy.isProfileFile(it.name) }
        profiles.map { document -> importOne(document, companionDocuments, autoSelect) }
    }

    private suspend fun importOne(
        document: PickedDocument,
        companions: List<PickedDocument>,
        autoSelect: Boolean,
    ): ImportOutcome {
        val tempDir = File(context.cacheDir, "import-${UUID.randomUUID()}")
        if (!tempDir.mkdirs()) {
            return ImportOutcome.Failure(document.name, "Could not create a private import directory.")
        }
        return try {
            val mainFile = File(tempDir, "profile.ovpn")
            var copiedTotal = copyBounded(document.uri, mainFile, ImportFilePolicy.MAX_TOTAL_BYTES)

            // Only companions the profile actually references are read. A user
            // may have selected unrelated files alongside the .ovpn; they must
            // not be copied into the directory Core resolves references from.
            val referenced = runCatching { mainFile.readText(Charsets.UTF_8) }
                .getOrDefault("")
                .let(ImportFilePolicy::referencedCompanionNames)
            val relevantCompanions = companions.filter { companion ->
                companion.name in referenced
            }
            if (relevantCompanions.size > ImportFilePolicy.MAX_COMPANIONS) {
                return ImportOutcome.Failure(
                    document.name,
                    "This profile references more than ${ImportFilePolicy.MAX_COMPANIONS} companion files, " +
                        "which exceeds the import limit.",
                )
            }

            val writtenNames = mutableSetOf<String>()
            for (companion in relevantCompanions) {
                val safeName = ImportFilePolicy.safeCompanionName(companion.name)
                    ?: return ImportOutcome.Failure(
                        document.name,
                        "Referenced file “${companion.name}” has an unsupported name.",
                    )
                if (!writtenNames.add(safeName)) {
                    return ImportOutcome.Failure(
                        document.name,
                        "Two selected files have the same name: $safeName.",
                    )
                }
                copiedTotal += copyBounded(
                    companion.uri,
                    File(tempDir, safeName),
                    ImportFilePolicy.MAX_TOTAL_BYTES - copiedTotal,
                )
            }

            val merged = NativeEngine.mergeConfig(mainFile.absolutePath)
            if (!merged.success || merged.content.isNullOrBlank()) {
                val detail = (merged.message ?: "The profile could not be parsed.")
                    .replace(tempDir.absolutePath, "")
                    .replace(tempDir.path, "")
                    .trim()
                return ImportOutcome.Failure(
                    document.name,
                    LogSanitizer.sanitize(detail).ifBlank { "The profile could not be parsed." },
                )
            }

            // Core inlines `auth-user-pass <file>` (and proxy credentials) into
            // the merged profile. Strip those blocks before anything is stored;
            // the extracted username/password go to the encrypted credential
            // store instead of the profile blob. Inline proxy credentials have
            // no separate store here and are rejected.
            val credentialScan = InlineCredentialPolicy.strip(merged.content)
            credentialScan.rejectedReason?.let { reason ->
                return ImportOutcome.Failure(document.name, reason)
            }
            var content = credentialScan.config

            ProfileImportPolicy.validateServerIdentity(content)?.let { reason ->
                return ImportOutcome.Failure(document.name, reason)
            }
            ProfileImportPolicy.validateDirectives(content)?.let { reason ->
                return ImportOutcome.Failure(document.name, reason)
            }

            val eval = NativeEngine.evalConfig(content)
            if (eval.error) {
                return ImportOutcome.Failure(
                    document.name,
                    LogSanitizer.sanitize(eval.message).ifBlank { "OpenVPN Core rejected this profile." },
                )
            }
            var metadata = eval.metadata
            if (eval.metadata.externalPki) {
                if (ProfileImportPolicy.declaresExternalPki(content)) {
                    return ImportOutcome.Failure(
                        document.name,
                        "This profile requires an external PKI certificate and key provider, which this app does not have. Import a profile that contains its certificate and key.",
                    )
                }
                if (!ProfileImportPolicy.declaresUserPasswordAuth(content)) {
                    return ImportOutcome.Failure(
                        document.name,
                        "This profile has no client certificate or key and no sign-in credentials. Import a profile that contains its certificate and key or a username/password sign-in.",
                    )
                }
                // Core treats a profile without a client cert/key as external PKI,
                // but username/password-only profiles are fully supported once Core
                // is told that no client certificate is required.
                val adapted = ProfileImportPolicy.withoutClientCertificate(content)
                val reEval = NativeEngine.evalConfig(adapted)
                if (reEval.error || reEval.metadata.externalPki) {
                    return ImportOutcome.Failure(
                        document.name,
                        "This profile could not be adapted for sign-in without a client certificate. Import a profile that contains its certificate and key.",
                    )
                }
                content = adapted
                metadata = reEval.metadata.copy(clientCertNotRequired = true)
            }

            // Provider exports often pin legacy TLS 1.2 cipher suites that no
            // longer match providers serving TLS 1.3 only; the handshake then
            // stalls until the connection timeout with no authentication error.
            // Drop such a pin and re-validate the profile.
            val negotiable = ProfileImportPolicy.withNegotiableTlsCiphers(content)
            if (negotiable != content) {
                val tlsEval = NativeEngine.evalConfig(negotiable)
                if (tlsEval.error) {
                    return ImportOutcome.Failure(
                        document.name,
                        "This profile could not be prepared for modern TLS negotiation. Import a profile that contains its certificate and key or a username/password sign-in.",
                    )
                }
                VpnController.appendLog(
                    LogLevel.INFO,
                    "Profile import: removed a legacy-only tls-cipher pin so the server can negotiate TLS 1.3.",
                )
                content = negotiable
                metadata = tlsEval.metadata.copy(clientCertNotRequired = metadata.clientCertNotRequired)
            }

            // Always enforce server-certificate usage: replace any profile
            // remote-cert-tls/ku/eku variant with the canonical
            // `remote-cert-tls server`. Without it, any certificate signed by
            // the CA (including a client certificate) could be accepted as the
            // server.
            val contentBeforeServerUsage = content
            val serverUsage = ProfileImportPolicy.withServerCertificateUsage(content)
            if (serverUsage != content) {
                val certEval = NativeEngine.evalConfig(serverUsage)
                if (certEval.error) {
                    val detail = LogSanitizer.sanitize(certEval.message)
                    return ImportOutcome.Failure(
                        document.name,
                        detail.ifBlank {
                            "This profile could not be prepared with server-certificate verification. Import a profile that contains its certificate and key or a username/password sign-in."
                        },
                    )
                }
                VpnController.appendLog(
                    LogLevel.INFO,
                    "Profile import: enforced remote-cert-tls server to require a server certificate.",
                )
                content = serverUsage
                metadata = certEval.metadata.copy(clientCertNotRequired = metadata.clientCertNotRequired)
            }

            // Fail closed when the profile carries no server trust anchor (a CA
            // certificate or inline <ca> block). A peer-fingerprint pin alone is
            // not accepted because the pinned mbedTLS backend ignores it, and the
            // removed legacy tls-remote option is rejected explicitly.
            when (val trust = ProfileTrustPolicy.validateForImport(content)) {
                is ImportDecision.Rejected ->
                    return ImportOutcome.Failure(document.name, trust.message)
                ImportDecision.Allowed -> Unit
            }

            // Respect auth-nocache: when the profile disables credential saving,
            // the username may be kept but the inlined password must not be
            // persisted. The user is told in the import report.
            val extracted = InlineCredentialPolicy.extractCredentials(
                credentialScan,
                metadata.allowPasswordSave,
            )
            val extractedCredentials = extracted.credentials
            val credentialWarnings = mutableListOf<String>()
            if (extracted.passwordDropped) credentialWarnings += AUTH_NOCACHE_INLINE_WARNING

            val hash = sha256(content)
            // Profiles imported by older builds were hashed before
            // `remote-cert-tls server` was appended. Check both hashes so an
            // upgrade re-import is still recognised instead of duplicated.
            val previousHash =
                if (serverUsage != contentBeforeServerUsage) sha256(contentBeforeServerUsage) else null
            val existing = repository.findByHash(hash)
                ?: if (previousHash != null) repository.findByHash(previousHash) else null
            existing?.let { already ->
                // Intent imports (autoSelect=false) must not change the user's
                // selected profile, even when the re-imported profile already exists.
                if (autoSelect) repository.select(already.id)
                val notes = credentialWarnings.toMutableList()
                if (extractedCredentials != null) {
                    saveExtractedCredentials(already.id, extractedCredentials)?.let { notes += it }
                }
                return ImportOutcome.Success(
                    document.name,
                    already.id,
                    alreadyImported = true,
                    warning = notes.takeIf { it.isNotEmpty() }?.joinToString("\n"),
                )
            }

            val suggested = ImportFilePolicy.suggestedDisplayName(document.name).ifBlank {
                metadata.friendlyName ?: metadata.profileName ?: "Imported profile"
            }.take(ProfileNameValidator.MAX_LENGTH)
            val name = ProfileNameValidator.validate(suggested).getOrElse { "Imported profile" }

            // Non-fatal security notes shown with the success result. The profile
            // is usable, but the user should know about weak ciphers or a changed
            // CA before trusting a same-named profile.
            val warnings = mutableListOf<String>()
            warnings += credentialWarnings
            val trustMaterial = ProfileTrustPolicy.trustMaterial(content)
            if (trustMaterial.hasCa && trustMaterial.hasTlsRemote) {
                warnings += LEGACY_TLS_REMOTE_WARNING
            }
            val legacyCiphers = ProfileSecurityPolicy.legacyCipherFindings(content)
                .map { it.value.uppercase() }
                .distinct()
            if (legacyCiphers.isNotEmpty()) {
                warnings += "This profile allows non-AEAD data ciphers " +
                    "(${legacyCiphers.joinToString(", ")}). Switch the cipher policy to the " +
                    "AEAD-only mode to refuse them."
            }
            if (ProfileTrustPolicy.hasIgnoredPeerFingerprint(content)) {
                warnings += "This profile contains a peer-fingerprint pin, but the VPN engine " +
                    "in this build cannot verify certificate fingerprints, so that pin is " +
                    "ignored. Server identity is verified through the profile's CA."
            }
            val newCaFingerprint = ProfileTrustPolicy.caFingerprint(content)
            if (newCaFingerprint != null) {
                val sameNamed = repository.profiles.value.filter { it.name == name }
                for (existingProfile in sameNamed) {
                    val stored = repository.get(existingProfile.id) ?: continue
                    val previousFingerprint = ProfileTrustPolicy.caFingerprint(stored.config) ?: continue
                    if (previousFingerprint != newCaFingerprint) {
                        warnings += CA_CHANGE_WARNING
                        break
                    }
                }
            }

            val now = System.currentTimeMillis()
            val summary = ProfileSummary(
                id = UUID.randomUUID().toString(),
                name = name,
                emoji = EmojiCatalog.defaultFor(repository.profiles.value.size),
                metadata = metadata,
                createdAt = now,
                updatedAt = now,
                contentHash = hash,
            )
            val stored = StoredProfile(summary = summary, config = content)
            repository.add(stored).getOrElse {
                return ImportOutcome.Failure(document.name, "Could not save the profile securely.")
            }
            if (extractedCredentials != null) {
                saveExtractedCredentials(summary.id, extractedCredentials)?.let { warnings += it }
            }
            ImportOutcome.Success(
                document.name,
                summary.id,
                alreadyImported = false,
                warning = warnings.takeIf { it.isNotEmpty() }?.joinToString("\n"),
            )
        } catch (security: SecurityException) {
            ImportOutcome.Failure(document.name, "Access to the selected file was denied.")
        } catch (io: java.io.IOException) {
            ImportOutcome.Failure(document.name, "The selected file could not be read.")
        } catch (e: Exception) {
            ImportOutcome.Failure(
                document.name,
                LogSanitizer.sanitize(e.message ?: "Import failed."),
            )
        } finally {
            tempDir.deleteRecursively()
        }
    }

    /**
     * Stores credentials extracted from an inlined `<auth-user-pass>` block in
     * the encrypted credential store. Returns a warning when saving failed, or
     * `null` on success. Never logs the credential values.
     */
    private suspend fun saveExtractedCredentials(
        profileId: String,
        credentials: ProfileCredentials,
    ): String? {
        val saved = repository.saveCredentials(profileId, credentials)
        return if (saved.isSuccess) {
            null
        } else {
            "Credentials from the profile could not be saved securely. Enter them when connecting."
        }
    }

    private fun copyBounded(uri: Uri, destination: File, remainingTotalBytes: Long): Long {
        if (remainingTotalBytes <= 0L) {
            error("Selected files exceed the ${ImportFilePolicy.MAX_TOTAL_BYTES / (1024 * 1024)} MiB import size limit.")
        }
        val perFileLimit = minOf(ImportFilePolicy.MAX_FILE_BYTES, remainingTotalBytes)
        val input: InputStream = context.contentResolver.openInputStream(uri)
            ?: error("The selected file could not be opened.")
        input.use { source ->
            destination.outputStream().use { output ->
                val buffer = ByteArray(64 * 1024)
                var total = 0L
                while (true) {
                    val read = source.read(buffer)
                    if (read < 0) break
                    total += read
                    if (total > perFileLimit) {
                        if (perFileLimit < ImportFilePolicy.MAX_FILE_BYTES) {
                            error("Selected files exceed the ${ImportFilePolicy.MAX_TOTAL_BYTES / (1024 * 1024)} MiB import size limit.")
                        }
                        error("One of the selected files is too large.")
                    }
                    output.write(buffer, 0, read)
                }
                return total
            }
        }
    }

    private fun displayName(uri: Uri): String? {
        return runCatching {
            context.contentResolver.query(uri, arrayOf(OpenableColumns.DISPLAY_NAME), null, null, null)
                ?.use { cursor ->
                    if (cursor.moveToFirst()) {
                        cursor.getString(cursor.getColumnIndexOrThrow(OpenableColumns.DISPLAY_NAME))
                    } else {
                        null
                    }
                }
        }.getOrNull()
    }

    private fun sha256(value: String): String {
        val digest = MessageDigest.getInstance("SHA-256").digest(value.toByteArray(Charsets.UTF_8))
        return digest.joinToString("") { byte -> "%02x".format(byte) }
    }

    private data class PickedDocument(val uri: Uri, val name: String)
}
