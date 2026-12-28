package com.smhasnan.openvpn.nativevpn

import java.util.concurrent.atomic.AtomicLong

/**
 * Owns one native OpenVPN 3 Core session. All methods are safe to call from a
 * background thread; native code serializes start/stop and joins the engine
 * worker before the session is destroyed.
 *
 * Locking:
 * - [lifecycleLock] serializes operations that may join the native engine
 *   worker or destroy the session ([connect], [respondToChallenge],
 *   [disconnect], [close]).
 * - [handleLock] only protects the handle value and short JNI calls that never
 *   wait for the engine thread. Long joins are intentionally performed without
 *   holding [handleLock], so an engine callback that reads stats/info can never
 *   deadlock against a disconnect that is waiting for that same engine thread.
 */
class NativeSession(private val callbacks: NativeCallbacks) : AutoCloseable {
    private val handle = AtomicLong(0L)
    private val closed = AtomicLong(0L)
    private val handleLock = Any()
    private val lifecycleLock = Any()

    init {
        if (!OpenVpnNative.isAvailable) {
            throw NativeEngineUnavailableException(
                OpenVpnNative.loadError ?: "Native OpenVPN engine is unavailable for this device ABI.",
            )
        }
        val created = OpenVpnNative.createSession(callbacks)
        if (created == 0L) {
            throw NativeEngineUnavailableException("Native engine could not create a session.")
        }
        handle.set(created)
    }

    fun connect(
        config: String,
        username: String?,
        password: String?,
        response: String?,
        keyPassword: String?,
        blockUnusedFamilies: Boolean,
        strictCompression: Boolean = false,
    ): Boolean {
        val configBytes = config.toByteArray(Charsets.UTF_8)
        val userBytes = username.orEmpty().toByteArray(Charsets.UTF_8)
        val passwordBytes = password.orEmpty().toByteArray(Charsets.UTF_8)
        val responseBytes = response.orEmpty().toByteArray(Charsets.UTF_8)
        val keyPasswordBytes = keyPassword.orEmpty().toByteArray(Charsets.UTF_8)
        return try {
            synchronized(lifecycleLock) {
                val current = synchronized(handleLock) { handle.get() }
                if (current == 0L) {
                    false
                } else {
                    OpenVpnNative.connect(
                        current,
                        configBytes,
                        userBytes,
                        passwordBytes,
                        responseBytes,
                        keyPasswordBytes,
                        blockUnusedFamilies,
                        strictCompression,
                    )
                }
            }
        } finally {
            configBytes.fill(0.toByte())
            userBytes.fill(0.toByte())
            passwordBytes.fill(0.toByte())
            responseBytes.fill(0.toByte())
            keyPasswordBytes.fill(0.toByte())
        }
    }

    fun respondToChallenge(
        response: String,
        username: String?,
        password: String?,
        keyPassword: String?,
    ): Boolean {
        val responseBytes = response.toByteArray(Charsets.UTF_8)
        val userBytes = username.orEmpty().toByteArray(Charsets.UTF_8)
        val passwordBytes = password.orEmpty().toByteArray(Charsets.UTF_8)
        val keyPasswordBytes = keyPassword.orEmpty().toByteArray(Charsets.UTF_8)
        return try {
            synchronized(lifecycleLock) {
                val current = synchronized(handleLock) { handle.get() }
                current != 0L && OpenVpnNative.respondToChallenge(
                    current,
                    responseBytes,
                    userBytes,
                    passwordBytes,
                    keyPasswordBytes,
                )
            }
        } finally {
            responseBytes.fill(0.toByte())
            userBytes.fill(0.toByte())
            passwordBytes.fill(0.toByte())
            keyPasswordBytes.fill(0.toByte())
        }
    }

    fun reconnect(seconds: Int = 0): Boolean = synchronized(handleLock) {
        val current = handle.get()
        current != 0L && OpenVpnNative.reconnect(current, seconds)
    }

    fun resume(): Boolean = synchronized(handleLock) {
        val current = handle.get()
        current != 0L && OpenVpnNative.resume(current)
    }

    /**
     * Signals the native worker to stop without waiting for it to finish.
     * Safe to call from the main thread during service destruction; the actual
     * join happens later in [disconnect]/[close] on a background thread.
     */
    fun requestStop() {
        synchronized(handleLock) {
            val current = handle.get()
            if (current != 0L) {
                runCatching { OpenVpnNative.stop(current) }
            }
        }
    }

    fun disconnect() {
        synchronized(lifecycleLock) {
            val current = synchronized(handleLock) { handle.get() }
            if (current != 0L) {
                runCatching { OpenVpnNative.disconnect(current) }
            }
        }
    }

    fun statsJson(): String? = synchronized(handleLock) {
        val current = handle.get()
        if (current == 0L) {
            null
        } else {
            runCatching {
                String(OpenVpnNative.getStats(current), Charsets.UTF_8)
            }.getOrNull()
        }
    }

    fun connectionInfoJson(): String? = synchronized(handleLock) {
        val current = handle.get()
        if (current == 0L) {
            null
        } else {
            runCatching {
                String(OpenVpnNative.getConnectionInfo(current), Charsets.UTF_8)
            }.getOrNull()
        }
    }

    fun isRunning(): Boolean = synchronized(handleLock) {
        val current = handle.get()
        current != 0L && runCatching { OpenVpnNative.isRunning(current) }.getOrDefault(false)
    }

    override fun close() {
        if (closed.compareAndSet(0L, 1L)) {
            synchronized(lifecycleLock) {
                val current = synchronized(handleLock) { handle.getAndSet(0L) }
                if (current != 0L) OpenVpnNative.destroySession(current)
            }
        }
    }
}
