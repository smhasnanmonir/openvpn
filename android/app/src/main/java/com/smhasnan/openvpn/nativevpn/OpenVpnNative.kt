package com.smhasnan.openvpn.nativevpn

/**
 * JNI entry points. This is this app's own interface, not a stable OpenVPN 3
 * Core API. The native implementation lives in app/src/main/cpp/native_bridge.cpp.
 *
 * All text crosses the JNI boundary as UTF-8 bytes (`byte[]` / Java byte
 * arrays), never as JNI modified UTF-8 strings: server-supplied text can
 * contain arbitrary Unicode (including supplementary characters), and
 * credentials with non-BMP characters must round-trip byte-exactly.
 * Kotlin decodes with `String(bytes, Charsets.UTF_8)` (replacement-character
 * mode, never throws).
 */
object OpenVpnNative {
    private val loaded: Result<Unit> by lazy {
        runCatching { System.loadLibrary("nativevpn") }
    }

    val isAvailable: Boolean
        get() = loaded.isSuccess

    val loadError: String?
        get() = loaded.exceptionOrNull()?.message

    external fun createSession(callbacks: NativeCallbacks): Long
    external fun destroySession(handle: Long)
    external fun evalConfig(config: ByteArray): ByteArray
    external fun mergeConfig(path: ByteArray): ByteArray
    external fun connect(
        handle: Long,
        config: ByteArray,
        username: ByteArray,
        password: ByteArray,
        response: ByteArray,
        keyPassword: ByteArray,
        blockUnusedFamilies: Boolean,
        /**
         * Refuse every server-pushed compression method instead of the
         * provider-compatible asymmetric LZO mode (ADR-005 / issue #19).
         */
        strictCompression: Boolean,
    ): Boolean
    external fun stop(handle: Long)
    external fun disconnect(handle: Long)
    external fun respondToChallenge(
        handle: Long,
        response: ByteArray,
        username: ByteArray,
        password: ByteArray,
        keyPassword: ByteArray,
    ): Boolean
    external fun reconnect(handle: Long, seconds: Int): Boolean
    external fun resume(handle: Long): Boolean
    external fun getStats(handle: Long): ByteArray
    external fun getConnectionInfo(handle: Long): ByteArray
    external fun isRunning(handle: Long): Boolean
    external fun engineInfo(): ByteArray
    external fun selfTest(): ByteArray
}
