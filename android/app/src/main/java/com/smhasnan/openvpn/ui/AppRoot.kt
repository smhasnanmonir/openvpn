package com.smhasnan.openvpn.ui

import android.Manifest
import android.app.Activity
import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.net.VpnService
import android.provider.Settings
import android.os.Build
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.List
import androidx.compose.material.icons.filled.CheckCircle
import androidx.compose.material.icons.filled.Home
import androidx.compose.material.icons.filled.Person
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material.icons.filled.Warning
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.NavigationBarItemDefaults
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import com.smhasnan.openvpn.appContainer
import com.smhasnan.openvpn.config.ImportOutcome
import com.smhasnan.openvpn.nativevpn.NativeEngine
import com.smhasnan.openvpn.settings.SplitTunnelMode
import com.smhasnan.openvpn.ui.components.ChallengeDialog
import com.smhasnan.openvpn.ui.components.CredentialsDialog
import com.smhasnan.openvpn.ui.components.DividerLine
import com.smhasnan.openvpn.vpn.CredentialHandoff
import com.smhasnan.openvpn.vpn.MyVpnService
import com.smhasnan.openvpn.vpn.VpnState
import com.smhasnan.openvpn.vpn.VpnTileService

private enum class AppTab(val label: String) {
    HOME("Home"),
    PROFILES("Profiles"),
    LOGS("Logs"),
    SETTINGS("Settings"),
}

@Composable
fun AppRoot(
    onBiometricChangeRequest: (Boolean) -> Unit,
    modifier: Modifier = Modifier,
    viewModel: AppViewModel = viewModel(),
) {
    val context = LocalContext.current
    val lifecycleOwner = LocalLifecycleOwner.current
    val profiles by viewModel.profiles.collectAsStateWithLifecycle()
    val selectedId by viewModel.selectedId.collectAsStateWithLifecycle()
    val settings by viewModel.settings.collectAsStateWithLifecycle()
    val snapshot by viewModel.vpn.collectAsStateWithLifecycle()
    val ipState by viewModel.ipState.collectAsStateWithLifecycle()
    val credentialPrompt by viewModel.credentialPrompt.collectAsStateWithLifecycle()
    val importReport by viewModel.importReport.collectAsStateWithLifecycle()
    val importing by viewModel.importing.collectAsStateWithLifecycle()
    val selfTest by viewModel.selfTest.collectAsStateWithLifecycle()
    val portalState by viewModel.portalState.collectAsStateWithLifecycle()
    val alwaysOnState by viewModel.alwaysOnState.collectAsStateWithLifecycle()
    val splitTunnelApps by viewModel.splitTunnelApps.collectAsStateWithLifecycle()
    val splitTunnelAppsLoading by viewModel.splitTunnelAppsLoading.collectAsStateWithLifecycle()
    val pendingImportUris by viewModel.pendingImportUris.collectAsStateWithLifecycle()

    var tab by rememberSaveable { mutableStateOf(AppTab.HOME) }
    // Small in-app navigation state: the split-tunnel editor replaces the tab
    // content, so there is no navigation library dependency.
    var splitTunnelOpen by rememberSaveable { mutableStateOf(false) }
    // Only the profile id is saveable; the credentials stay in the ViewModel so
    // they never enter saved-instance state, and a recreated activity can still
    // resume the pending VPN consent request.
    var pendingConsentProfileId by rememberSaveable { mutableStateOf<String?>(null) }
    var challengeDialogVisible by remember { mutableStateOf(snapshot.state == VpnState.NEEDS_CHALLENGE) }
    val snackbarHostState = remember { SnackbarHostState() }

    val splitTunnelWarning = remember(settings.splitTunnelMode, settings.splitTunnelPackages) {
        splitTunnelLeakWarning(settings)
    }

    val selectedProfile = remember(profiles, selectedId) {
        profiles.firstOrNull { it.id == selectedId } ?: profiles.firstOrNull()
    }

    val notificationPermissionLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) { granted ->
        if (!granted) {
            viewModel.message("Notifications are off. Quick controls will not be visible.", isError = true)
        }
    }

    val importLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenMultipleDocuments(),
    ) { uris ->
        if (uris.isNotEmpty()) viewModel.importProfiles(uris)
    }

    val consentLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.StartActivityForResult(),
    ) { result ->
        val profileId = pendingConsentProfileId
        pendingConsentProfileId = null
        val request = viewModel.takePendingConsent(profileId)
        if (result.resultCode == Activity.RESULT_OK && profileId != null) {
            if (request != null) {
                launchService(context, request, viewModel)
            } else {
                // The process was recreated while the system dialog was open;
                // re-run the connect flow (it re-prompts only if needed).
                viewModel.requestConnect()
            }
        } else {
            viewModel.clearPendingConsent()
            viewModel.onConsentDenied()
        }
    }

    LaunchedEffect(Unit) {
        viewModel.messages.collect { message ->
            snackbarHostState.showSnackbar(message.text, withDismissAction = true)
        }
    }

    LaunchedEffect(Unit) {
        viewModel.connectRequests.collect { request ->
            // A request that sat in the buffer too long (e.g. the UI was in the
            // background or busy) is stale; drop it rather than connecting later.
            if (request.isExpired()) return@collect
            val consent = VpnService.prepare(context)
            if (consent != null) {
                viewModel.holdPendingConsent(request)
                pendingConsentProfileId = request.profileId
                consentLauncher.launch(consent)
            } else {
                launchService(context, request, viewModel)
            }
        }
    }

    LaunchedEffect(snapshot.state) {
        if (snapshot.state == VpnState.NEEDS_CHALLENGE) {
            challengeDialogVisible = true
        }
    }

    LaunchedEffect(Unit) {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
            !notificationsAllowed(context) &&
            !context.appContainer.settings.notificationPermissionRequested()
        ) {
            context.appContainer.settings.markNotificationPermissionRequested()
            notificationPermissionLauncher.launch(Manifest.permission.POST_NOTIFICATIONS)
        }
    }

    // Re-check the notification permission on every resume so returning from
    // system settings updates the Settings screen instead of showing stale state.
    var notificationsGranted by remember { mutableStateOf(notificationsAllowed(context)) }
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                notificationsGranted = notificationsAllowed(context)
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    BackHandler(enabled = splitTunnelOpen) { splitTunnelOpen = false }

    LaunchedEffect(splitTunnelOpen) {
        if (splitTunnelOpen) viewModel.loadInstalledApps()
    }

    Scaffold(
        modifier = modifier.fillMaxSize(),
        containerColor = MaterialTheme.colorScheme.background,
        snackbarHost = { SnackbarHost(snackbarHostState) },
        bottomBar = {
            // The split-tunnel editor is a full-screen destination, so the tab
            // bar is hidden while it is open (back returns to Settings).
            if (!splitTunnelOpen) {
                AppBottomBar(selected = tab, onSelect = { tab = it })
            }
        },
    ) { innerPadding ->
        if (splitTunnelOpen) {
            SplitTunnelScreen(
                settings = settings,
                apps = splitTunnelApps,
                appsLoading = splitTunnelAppsLoading,
                vpnState = snapshot.state,
                onBack = { splitTunnelOpen = false },
                onModeChange = viewModel::updateSplitTunnelMode,
                onPackagesChange = viewModel::updateSplitTunnelPackages,
                onReconnect = viewModel::reconnect,
                modifier = Modifier.padding(innerPadding),
            )
        } else {
            when (tab) {
                AppTab.HOME -> HomeScreen(
                    snapshot = snapshot,
                    profile = selectedProfile,
                    profiles = profiles,
                    ipState = ipState,
                    importing = importing,
                    portalState = portalState,
                    splitTunnelWarning = splitTunnelWarning,
                    splitTunnelingActive = settings.splitTunnelMode != SplitTunnelMode.OFF,
                    everConnected = snapshot.connectedAtMillis != null,
                    onConnect = viewModel::requestConnect,
                    onDisconnect = viewModel::disconnect,
                    onReconnect = viewModel::reconnect,
                    onRefreshIp = viewModel::checkIp,
                    onSelectProfile = viewModel::selectProfile,
                    onImport = { importLauncher.launch(arrayOf("*/*")) },
                    onOpenProfiles = { tab = AppTab.PROFILES },
                    onOpenLogs = { tab = AppTab.LOGS },
                    onRespondChallenge = { challengeDialogVisible = true },
                    onPauseForPortal = viewModel::pauseForPortal,
                    onResumeAfterPortal = viewModel::resumeAfterPortal,
                    onOpenPortalSignIn = viewModel::openPortalSignIn,
                    modifier = Modifier.padding(innerPadding),
                )

                AppTab.PROFILES -> ProfilesScreen(
                    profiles = profiles,
                    selectedId = selectedProfile?.id,
                    importing = importing,
                    onImport = { importLauncher.launch(arrayOf("*/*")) },
                    onSelect = viewModel::selectProfile,
                    onRename = viewModel::renameProfile,
                    onDelete = viewModel::deleteProfile,
                    onSetEmoji = viewModel::setEmoji,
                    modifier = Modifier.padding(innerPadding),
                )

                AppTab.LOGS -> LogsScreen(
                    logs = viewModel.logs,
                    onClear = viewModel::clearLogs,
                    onMessage = { viewModel.message(it) },
                    modifier = Modifier.padding(innerPadding),
                )

                AppTab.SETTINGS -> SettingsScreen(
                    settings = settings,
                    selfTest = selfTest,
                    engineInfo = remember { NativeEngine.engineInfo() },
                    alwaysOnState = alwaysOnState,
                    onThemeChange = viewModel::updateTheme,
                    onBiometricToggle = onBiometricChangeRequest,
                    onBlockUnusedFamiliesToggle = viewModel::updateBlockUnusedFamilies,
                    onAutoCheckIpToggle = viewModel::updateAutoCheckIp,
                    onRequireTunnelDnsToggle = viewModel::updateRequireTunnelDns,
                    onFallbackDnsChange = viewModel::updateFallbackDns,
                    onMtuModeChange = viewModel::updateMtuMode,
                    onCompressionPolicyChange = viewModel::updateCompressionPolicy,
                    onCipherPolicyChange = viewModel::updateCipherPolicy,
                    onOpenSplitTunnel = { splitTunnelOpen = true },
                    onRefreshAlwaysOn = viewModel::refreshAlwaysOnStatus,
                    onRunSelfTest = viewModel::runSelfTest,
                    notificationsGranted = notificationsGranted,
                    onOpenNotificationSettings = {
                        val intent = Intent(Settings.ACTION_APP_NOTIFICATION_SETTINGS)
                            .putExtra(Settings.EXTRA_APP_PACKAGE, context.packageName)
                        runCatching { context.startActivity(intent) }.onFailure {
                            runCatching {
                                context.startActivity(
                                    Intent(
                                        Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
                                        Uri.fromParts("package", context.packageName, null),
                                    ),
                                )
                            }
                        }
                    },
                    modifier = Modifier.padding(innerPadding),
                )
            }
        }
    }

    credentialPrompt?.let { prompt ->
        CredentialsDialog(
            prompt = prompt,
            onDismiss = viewModel::dismissCredentialPrompt,
            onSubmit = viewModel::submitCredentials,
        )
    }

    if (snapshot.state == VpnState.NEEDS_CHALLENGE && snapshot.challenge != null && challengeDialogVisible) {
        ChallengeDialog(
            challenge = snapshot.challenge!!,
            onDismiss = { challengeDialogVisible = false },
            onSubmit = { response ->
                challengeDialogVisible = false
                viewModel.submitChallenge(response)
            },
        )
    }

    importReport?.let { report ->
        ImportReportDialog(report = report, onDismiss = viewModel::dismissImportReport)
    }

    // A profile opened/shared from another app is never imported silently: the
    // user must confirm, and the import is never auto-selected (autoSelect=false)
    // so an attacker-supplied profile cannot become the next Connect target.
    if (pendingImportUris.isNotEmpty()) {
        val importNames = remember(pendingImportUris) {
            pendingImportUris.map { uri ->
                uri.lastPathSegment?.substringAfterLast('/')?.takeIf { it.isNotBlank() }
                    ?: "profile"
            }
        }
        val title = if (importNames.size == 1) {
            "Import profile “${importNames.first()}” opened from another app?"
        } else {
            "Import ${importNames.size} profiles opened from another app?"
        }
        AlertDialog(
            onDismissRequest = viewModel::consumePendingImport,
            title = { Text(title) },
            text = {
                Text(
                    "Files opened from other apps are not selected automatically. " +
                        "Only import a profile from a source you trust: a profile can change " +
                        "which server and certificate authority this device uses.",
                )
            },
            confirmButton = {
                Button(
                    onClick = {
                        // Keyed on `importing` below: if another import is running
                        // the button is disabled and the pending URIs stay queued
                        // until it finishes.
                        if (viewModel.importProfiles(pendingImportUris, autoSelect = false)) {
                            viewModel.consumePendingImport()
                        }
                    },
                    enabled = !importing,
                ) { Text("Import") }
            },
            dismissButton = {
                TextButton(onClick = viewModel::consumePendingImport) { Text("Cancel") }
            },
        )
    }
}

private val AppTab.icon: ImageVector
    get() = when (this) {
        AppTab.HOME -> Icons.Filled.Home
        AppTab.PROFILES -> Icons.Filled.Person
        AppTab.LOGS -> Icons.AutoMirrored.Filled.List
        AppTab.SETTINGS -> Icons.Filled.Settings
    }

/**
 * Standard Material navigation bar sitting on the surface colour with a
 * hairline top border. The stock component already handles insets, ripples,
 * accessibility and the selected indicator, so it feels native on every OEM.
 */
@Composable
private fun AppBottomBar(selected: AppTab, onSelect: (AppTab) -> Unit) {
    val scheme = MaterialTheme.colorScheme
    Column {
        DividerLine()
        NavigationBar(
            containerColor = scheme.surface,
            tonalElevation = 0.dp,
        ) {
            AppTab.entries.forEach { item ->
                NavigationBarItem(
                    selected = selected == item,
                    onClick = { onSelect(item) },
                    icon = {
                        // The label below is the accessible name; a description
                        // on the icon would make TalkBack read the tab twice.
                        Icon(
                            imageVector = item.icon,
                            contentDescription = null,
                            modifier = Modifier.size(22.dp),
                        )
                    },
                    label = {
                        Text(
                            text = item.label,
                            style = MaterialTheme.typography.labelMedium,
                            maxLines = 1,
                        )
                    },
                    colors = NavigationBarItemDefaults.colors(
                        selectedIconColor = scheme.primary,
                        selectedTextColor = scheme.primary,
                        indicatorColor = scheme.primaryContainer,
                        unselectedIconColor = scheme.onSurfaceVariant,
                        unselectedTextColor = scheme.onSurfaceVariant,
                    ),
                )
            }
        }
    }
}

private fun notificationsAllowed(context: Context): Boolean =
    Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU ||
        ContextCompat.checkSelfPermission(context, Manifest.permission.POST_NOTIFICATIONS) ==
        PackageManager.PERMISSION_GRANTED

private fun launchService(
    context: Context,
    request: ConnectRequest,
    viewModel: AppViewModel,
) {
    CredentialHandoff.put(request.profileId, request.credentials)
    runCatching {
        MyVpnService.connect(context, request.profileId)
        VpnTileService.requestRefresh(context)
    }.onFailure {
        viewModel.onConnectionStartFailed(
            "Could not start the VPN service: ${it.javaClass.simpleName}",
        )
    }
}

@Composable
private fun ImportReportDialog(report: ImportReport, onDismiss: () -> Unit) {
    val successes = report.results.filterIsInstance<ImportOutcome.Success>()
    val failures = report.results.filterIsInstance<ImportOutcome.Failure>()
    AlertDialog(
        onDismissRequest = onDismiss,
        title = {
            Text(
                when {
                    failures.isEmpty() -> "${successes.size} profile${if (successes.size == 1) "" else "s"} imported"
                    successes.isEmpty() -> "Import failed"
                    else -> "Import finished with issues"
                },
            )
        },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(10.dp)) {
                report.results.forEach { result ->
                    Row(verticalAlignment = Alignment.Top) {
                        Icon(
                            imageVector = if (result is ImportOutcome.Success) {
                                Icons.Filled.CheckCircle
                            } else {
                                Icons.Filled.Warning
                            },
                            contentDescription = null,
                            tint = if (result is ImportOutcome.Success) {
                                MaterialTheme.colorScheme.primary
                            } else {
                                MaterialTheme.colorScheme.error
                            },
                            modifier = Modifier.size(18.dp),
                        )
                        Spacer(Modifier.width(8.dp))
                        Column(modifier = Modifier.weight(1f)) {
                            Text(
                                result.fileName,
                                style = MaterialTheme.typography.bodyMedium,
                                color = MaterialTheme.colorScheme.onSurface,
                            )
                            Text(
                                when (result) {
                                    is ImportOutcome.Success -> if (result.alreadyImported) {
                                        "Already imported. Selected the existing profile."
                                    } else {
                                        "Imported successfully."
                                    }
                                    is ImportOutcome.Failure -> result.message
                                },
                                style = MaterialTheme.typography.bodySmall,
                                color = if (result is ImportOutcome.Success) {
                                    MaterialTheme.colorScheme.onSurfaceVariant
                                } else {
                                    MaterialTheme.colorScheme.error
                                },
                            )
                            // Import-side policy findings (legacy cipher pins,
                            // CA changes) are advisory: the profile still
                            // imported, but the user must see the warning.
                            val warning = (result as? ImportOutcome.Success)?.warning
                            if (!warning.isNullOrBlank()) {
                                Spacer(Modifier.height(4.dp))
                                Row(verticalAlignment = Alignment.Top) {
                                    Icon(
                                        imageVector = Icons.Filled.Warning,
                                        contentDescription = null,
                                        tint = MaterialTheme.colorScheme.error,
                                        modifier = Modifier
                                            .padding(top = 1.dp)
                                            .size(14.dp),
                                    )
                                    Spacer(Modifier.width(6.dp))
                                    Text(
                                        text = warning,
                                        style = MaterialTheme.typography.bodySmall,
                                        color = MaterialTheme.colorScheme.error,
                                    )
                                }
                            }
                        }
                    }
                }
                if (failures.isNotEmpty()) {
                    Text(
                        "Profiles with missing external files are rejected rather than silently imported. Select companion files together with the .ovpn file.",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
        },
        confirmButton = {
            Button(onClick = onDismiss) { Text("Done") }
        },
    )
}
