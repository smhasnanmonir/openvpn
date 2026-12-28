package com.smhasnan.openvpn

import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.SystemClock
import android.provider.Settings
import android.view.WindowManager
import android.widget.Toast
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.viewModels
import androidx.biometric.BiometricManager
import androidx.biometric.BiometricPrompt
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.core.content.ContextCompat
import androidx.fragment.app.FragmentActivity
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import com.smhasnan.openvpn.config.IntentImportPolicy
import com.smhasnan.openvpn.ui.AppRoot
import com.smhasnan.openvpn.ui.AppViewModel
import com.smhasnan.openvpn.ui.LockScreen
import com.smhasnan.openvpn.ui.theme.OpenVpnTheme
import java.util.concurrent.Executor

/**
 * Single-activity Compose host. The biometric app lock is a UI gate only; an
 * active VPN service is intentionally not stopped when the UI is locked.
 */
class MainActivity : FragmentActivity() {
    private enum class BiometricAction { UNLOCK, ENABLE_LOCK, DISABLE_LOCK }

    private val viewModel: AppViewModel by viewModels()
    private val executor: Executor by lazy { ContextCompat.getMainExecutor(this) }
    private lateinit var biometricPrompt: BiometricPrompt
    private var pendingAction = BiometricAction.UNLOCK

    private var locked by mutableStateOf(false)
    private var authenticating by mutableStateOf(false)
    private var authError by mutableStateOf<String?>(null)

    /** Set when the Activity was recreated (rotation/index change): never re-lock for that. */
    private var skipRelockOnStart = false

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        skipRelockOnStart = savedInstanceState != null
        enableEdgeToEdge()
        val container = appContainer
        val initialSettings = container.settings.settingsNow()
        // FLAG_SECURE must be in place before the first frame is drawn, not set
        // from a recomposition effect after setContent (which could briefly
        // expose the Recents thumbnail / allow a screenshot).
        if (initialSettings.biometricLock) {
            window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        } else {
            window.clearFlags(WindowManager.LayoutParams.FLAG_SECURE)
        }
        locked = initialSettings.biometricLock && !AppLockState.unlockedThisProcess
        setupBiometricPrompt()

        // A VIEW/SEND intent (e.g. opening a .ovpn from a file manager) is routed
        // to the importer through the ViewModel. Only the initial launch enqueues
        // it: a recreated Activity keeps the ViewModel, and a relaunch from
        // Recents re-delivers the original intent that was already handled.
        if (savedInstanceState == null &&
            (intent.flags and Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY) == 0
        ) {
            viewModel.enqueueImport(importUrisFrom(intent))
        }
        neutralizeImportIntent()

        setContent {
            val settings by container.settings.settings.collectAsStateWithLifecycle()
            // Keep the flag in sync when the app lock is toggled at runtime.
            LaunchedEffect(settings.biometricLock) {
                if (settings.biometricLock) {
                    window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
                } else {
                    window.clearFlags(WindowManager.LayoutParams.FLAG_SECURE)
                }
            }
            OpenVpnTheme(themeMode = settings.themeMode) {
                if (locked) {
                    LaunchedEffect(locked) {
                        if (locked) requestUnlock()
                    }
                    LockScreen(
                        authenticating = authenticating,
                        error = authError,
                        unavailable = !canUseBiometrics(),
                        onUnlock = ::requestUnlock,
                        onOpenSecuritySettings = {
                            runCatching {
                                startActivity(Intent(Settings.ACTION_SECURITY_SETTINGS))
                            }
                        },
                    )
                } else {
                    AppRoot(
                        onBiometricChangeRequest = ::requestBiometricChange,
                        viewModel = viewModel,
                    )
                }
            }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        viewModel.enqueueImport(importUrisFrom(intent))
        neutralizeImportIntent()
    }

    override fun onStart() {
        super.onStart()
        // A recreated Activity is not backgrounding: never re-lock for it.
        if (skipRelockOnStart) {
            skipRelockOnStart = false
            return
        }
        val container = appContainer
        if (!container.settings.settingsNow().biometricLock) return
        if (locked) return
        val lastStoppedAt = AppLockState.lastStoppedAt
        val elapsed = if (lastStoppedAt == 0L) {
            Long.MAX_VALUE
        } else {
            SystemClock.elapsedRealtime() - lastStoppedAt
        }
        if (elapsed > RELOCK_AFTER_MS) {
            locked = true
            AppLockState.unlockedThisProcess = false
            authError = null
        }
    }

    override fun onStop() {
        // Stored process-wide so a recreated Activity sees the real stop time.
        // Configuration changes (rotation, resize, theme) are not backgrounding.
        if (!isChangingConfigurations) {
            AppLockState.lastStoppedAt = SystemClock.elapsedRealtime()
        }
        super.onStop()
    }

    private fun setupBiometricPrompt() {
        biometricPrompt = BiometricPrompt(
            this,
            executor,
            object : BiometricPrompt.AuthenticationCallback() {
                override fun onAuthenticationSucceeded(result: BiometricPrompt.AuthenticationResult) {
                    super.onAuthenticationSucceeded(result)
                    authenticating = false
                    authError = null
                    handleBiometricSuccess()
                }

                override fun onAuthenticationFailed() {
                    super.onAuthenticationFailed()
                    authError = "Biometric not recognized. Try again."
                }

                override fun onAuthenticationError(errorCode: Int, errString: CharSequence) {
                    super.onAuthenticationError(errorCode, errString)
                    authenticating = false
                    when (errorCode) {
                        BiometricPrompt.ERROR_NEGATIVE_BUTTON,
                        BiometricPrompt.ERROR_USER_CANCELED,
                        BiometricPrompt.ERROR_CANCELED -> {
                            authError = if (pendingAction == BiometricAction.UNLOCK) {
                                "Unlock cancelled."
                            } else {
                                null
                            }
                        }
                        BiometricPrompt.ERROR_LOCKOUT -> {
                            authError = "Too many attempts. Use your device unlock, then try again."
                        }
                        BiometricPrompt.ERROR_LOCKOUT_PERMANENT -> {
                            authError = "Biometric authentication is temporarily locked. Unlock the device and try again."
                        }
                        BiometricPrompt.ERROR_NO_BIOMETRICS,
                        BiometricPrompt.ERROR_HW_NOT_PRESENT,
                        BiometricPrompt.ERROR_HW_UNAVAILABLE -> {
                            authError = "Device authentication is unavailable on this device."
                        }
                        else -> {
                            authError = errString.toString().take(160)
                        }
                    }
                }
            },
        )
    }

    /**
     * API 30+ allows strong biometrics **or** the device credential (PIN,
     * pattern, password), so the lock still works on devices without a usable
     * fingerprint or when biometrics are temporarily locked. Older releases only
     * support strong biometrics.
     */
    private fun allowedAuthenticators(): Int =
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            BiometricManager.Authenticators.BIOMETRIC_STRONG or
                BiometricManager.Authenticators.DEVICE_CREDENTIAL
        } else {
            BiometricManager.Authenticators.BIOMETRIC_STRONG
        }

    private fun requestUnlock() {
        if (!canUseBiometrics()) {
            authError = "Set up a screen lock (PIN, pattern, or password) or a strong biometric, then try again."
            return
        }
        if (authenticating) return
        pendingAction = BiometricAction.UNLOCK
        authenticate(title = "Unlock OpenVPN Client", subtitle = "Confirm it's you to manage profiles")
    }

    private fun requestBiometricChange(enable: Boolean) {
        val settings = appContainer.settings
        if (settings.settingsNow().biometricLock == enable) return
        if (enable && !canUseBiometrics()) {
            Toast.makeText(
                this,
                "Set up a screen lock or strong biometric in system settings first.",
                Toast.LENGTH_LONG,
            ).show()
            return
        }
        if (authenticating) return
        pendingAction = if (enable) BiometricAction.ENABLE_LOCK else BiometricAction.DISABLE_LOCK
        authenticate(
            title = if (enable) "Enable app lock" else "Disable app lock",
            subtitle = "Authenticate to change the security setting",
        )
    }

    private fun authenticate(title: String, subtitle: String) {
        authenticating = true
        authError = null
        val builder = BiometricPrompt.PromptInfo.Builder()
            .setTitle(title)
            .setSubtitle(subtitle)
            .setAllowedAuthenticators(allowedAuthenticators())
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R) {
            // DEVICE_CREDENTIAL on API 30+ supplies its own cancel affordance and
            // rejects a negative button; the older biometric-only prompt needs one.
            builder.setNegativeButtonText("Cancel")
            builder.setConfirmationRequired(true)
        }
        val promptInfo = builder.build()
        try {
            biometricPrompt.authenticate(promptInfo)
        } catch (e: Exception) {
            authenticating = false
            authError = "Authentication prompt could not be shown: ${e.javaClass.simpleName}"
        }
    }

    private fun handleBiometricSuccess() {
        val settings = appContainer.settings
        when (pendingAction) {
            BiometricAction.UNLOCK -> {
                locked = false
                AppLockState.unlockedThisProcess = true
            }
            BiometricAction.ENABLE_LOCK -> {
                settings.update { it.copy(biometricLock = true) }
                Toast.makeText(this, "App lock enabled", Toast.LENGTH_SHORT).show()
            }
            BiometricAction.DISABLE_LOCK -> {
                settings.update { it.copy(biometricLock = false) }
                locked = false
                AppLockState.unlockedThisProcess = true
                Toast.makeText(this, "App lock disabled", Toast.LENGTH_SHORT).show()
            }
        }
    }

    private fun canUseBiometrics(): Boolean {
        val result = BiometricManager.from(this).canAuthenticate(allowedAuthenticators())
        return result == BiometricManager.BIOMETRIC_SUCCESS
    }

    /**
     * Extracts a profile URI from an incoming VIEW/SEND intent. Only
     * `content://` URIs are accepted ([IntentImportPolicy]); the importer
     * validates the file name and contents. The profile is confirmed by the
     * user and never auto-selected (see AppRoot).
     */
    private fun importUrisFrom(intent: Intent?): List<Uri> {
        if (intent == null) return emptyList()
        val data = intent.data
        val stream = sharedStreamUri(intent)
        return IntentImportPolicy.selectUris(
            action = intent.action,
            dataUri = data?.toString(),
            dataScheme = data?.scheme,
            streamUri = stream?.toString(),
            streamScheme = stream?.scheme,
        ).map { Uri.parse(it) }
    }

    private fun sharedStreamUri(intent: Intent): Uri? =
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            intent.getParcelableExtra(Intent.EXTRA_STREAM, Uri::class.java)
        } else {
            @Suppress("DEPRECATION")
            intent.getParcelableExtra<Uri>(Intent.EXTRA_STREAM)
        }

    /**
     * Clears the import action/data/stream from the Activity's intent after it
     * has been queued, so a later recreation/re-delivery cannot import again.
     */
    private fun neutralizeImportIntent() {
        val current = intent ?: return
        if (current.action != Intent.ACTION_VIEW && current.action != Intent.ACTION_SEND) return
        val neutralized = Intent(current)
            .setAction(null)
            .setDataAndType(null, null)
        neutralized.removeExtra(Intent.EXTRA_STREAM)
        setIntent(neutralized)
    }

    private companion object {
        const val RELOCK_AFTER_MS = 20_000L
    }
}

/** Survives activity recreation but not process death. */
private object AppLockState {
    @Volatile
    var unlockedThisProcess: Boolean = false

    /** Elapsed-realtime clock of the last time the UI went to the background. */
    @Volatile
    var lastStoppedAt: Long = 0L
}
