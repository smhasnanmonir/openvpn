package com.smhasnan.openvpn.config

/**
 * Pure policy for `.ovpn` URIs delivered through `ACTION_VIEW` / `ACTION_SEND`
 * intents. Only `content://` URIs are accepted: a `file://` URI could point the
 * importer at the app's own private files, and third-party apps cannot share
 * `file://` URIs on Android 7+ anyway.
 */
object IntentImportPolicy {
    const val ACTION_VIEW = "android.intent.action.VIEW"
    const val ACTION_SEND = "android.intent.action.SEND"
    const val SCHEME_CONTENT = "content"

    /**
     * Returns the URI(s) an incoming intent is allowed to hand to the importer.
     * VIEW uses the intent data URI, SEND uses the EXTRA_STREAM URI.
     */
    fun selectUris(
        action: String?,
        dataUri: String?,
        dataScheme: String?,
        streamUri: String?,
        streamScheme: String?,
    ): List<String> {
        val uri: String?
        val scheme: String?
        when (action) {
            ACTION_VIEW -> {
                uri = dataUri
                scheme = dataScheme
            }
            ACTION_SEND -> {
                uri = streamUri
                scheme = streamScheme
            }
            else -> return emptyList()
        }
        if (uri.isNullOrBlank() || scheme != SCHEME_CONTENT) return emptyList()
        return listOf(uri)
    }
}
