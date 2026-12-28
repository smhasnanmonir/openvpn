package com.smhasnan.openvpn.nativevpn

/**
 * Callback surface consumed by the native bridge. Method names, parameter
 * types and JNI descriptors are part of the JNI contract and are kept by R8
 * (see proguard-rules.pro).
 *
 * Text is passed as UTF-8 bytes and decoded leniently on the Kotlin side, so
 * arbitrary server-supplied Unicode never goes through JNI's modified UTF-8
 * string functions.
 */
interface NativeCallbacks {
    fun onEngineEvent(name: ByteArray, info: ByteArray, error: Boolean, fatal: Boolean)
    fun onEngineLog(line: ByteArray)
    fun onTunEstablish(configJson: ByteArray): Int
    fun onProtectSocket(fd: Int): Boolean
    fun onChallenge(challenge: ByteArray, echo: Boolean, responseRequired: Boolean, stateId: ByteArray)
}

class NativeEngineUnavailableException(message: String) : IllegalStateException(message)
