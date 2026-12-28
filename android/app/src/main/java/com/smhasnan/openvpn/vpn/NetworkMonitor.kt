package com.smhasnan.openvpn.vpn

import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.os.Build
import android.os.Handler
import android.os.Looper
import androidx.annotation.ChecksSdkIntAtLeast
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * Observes Android's non-VPN underlying networks. The VPN service uses this to
 * keep VpnService's underlying network current, to detect real handovers, and
 * to record network transitions. Reconnect logic for the transport itself
 * belongs to OpenVPN Core; [MyVpnService] only nudges Core after a debounced
 * underlying-network identity change.
 *
 * A default-network callback follows the app's own VPN once it is connected,
 * which would make the VPN its own underlying network and hide every physical
 * handover. The request therefore asks for INTERNET + NOT_VPN networks, and
 * VPN transports are ignored defensively. On Android 12+ the best-matching
 * callback tracks the single best non-VPN network; older releases track the
 * matching callbacks and deterministically prefer a validated network, then a
 * faster transport (Ethernet > Wi-Fi > cellular > other), then the most recent
 * arrival.
 */
class NetworkMonitor(context: Context) {
    private val connectivityManager =
        context.getSystemService(Context.CONNECTIVITY_SERVICE) as ConnectivityManager

    private val callbackHandler = Handler(Looper.getMainLooper())
    private val selectionLock = Any()
    private val matching = LinkedHashMap<Network, NetworkCapabilities?>()
    private val arrivalOrder = HashMap<Network, Long>()
    private var arrivalCounter = 0L
    private var bestMatchingNetwork: Network? = null
    private var registered = false
    private var lastPublished: NetworkChange? = null

    private val _currentNetwork = MutableStateFlow<Network?>(null)
    val currentNetwork: StateFlow<Network?> = _currentNetwork.asStateFlow()

    private val _online = MutableStateFlow(false)
    val online: StateFlow<Boolean> = _online.asStateFlow()

    @Volatile
    private var currentCapabilities: NetworkCapabilities? = null

    private val _lastChange = MutableStateFlow<NetworkChange?>(null)
    val lastChange: StateFlow<NetworkChange?> = _lastChange.asStateFlow()

    @ChecksSdkIntAtLeast(api = Build.VERSION_CODES.S)
    private fun usesBestMatchingCallback(): Boolean =
        Build.VERSION.SDK_INT >= Build.VERSION_CODES.S

    private val callback = object : ConnectivityManager.NetworkCallback() {
        override fun onAvailable(network: Network) {
            val capabilities = capabilitiesOf(network)
            synchronized(selectionLock) {
                if (capabilities != null && isVpn(capabilities)) {
                    matching.remove(network)
                    arrivalOrder.remove(network)
                    if (bestMatchingNetwork == network) bestMatchingNetwork = null
                } else {
                    arrivalCounter += 1
                    arrivalOrder[network] = arrivalCounter
                    matching[network] = capabilities
                    if (usesBestMatchingCallback()) bestMatchingNetwork = network
                }
                refreshSelectionLocked()
            }
        }

        override fun onLost(network: Network) {
            synchronized(selectionLock) {
                matching.remove(network)
                arrivalOrder.remove(network)
                if (bestMatchingNetwork == network) bestMatchingNetwork = null
                refreshSelectionLocked()
            }
        }

        override fun onCapabilitiesChanged(network: Network, capabilities: NetworkCapabilities) {
            synchronized(selectionLock) {
                if (isVpn(capabilities)) {
                    matching.remove(network)
                    arrivalOrder.remove(network)
                    if (bestMatchingNetwork == network) bestMatchingNetwork = null
                } else {
                    if (!matching.containsKey(network)) {
                        arrivalCounter += 1
                        arrivalOrder[network] = arrivalCounter
                    }
                    matching[network] = capabilities
                    if (usesBestMatchingCallback()) bestMatchingNetwork = network
                }
                refreshSelectionLocked()
            }
        }
    }

    fun start() {
        if (registered) return
        synchronized(selectionLock) {
            seedInitialNetworkLocked()
            refreshSelectionLocked()
        }
        runCatching {
            val requestBuilder = NetworkRequest.Builder()
                .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                // Exclude background networks kept up by "Mobile data always
                // active" from matching; the default Wi-Fi network is
                // foreground.
                requestBuilder.addCapability(NetworkCapabilities.NET_CAPABILITY_FOREGROUND)
            }
            val request = requestBuilder.build()
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                connectivityManager.registerBestMatchingNetworkCallback(
                    request,
                    callback,
                    callbackHandler,
                )
            } else {
                connectivityManager.registerNetworkCallback(request, callback, callbackHandler)
            }
            registered = true
        }
    }

    fun stop() {
        if (!registered) return
        runCatching { connectivityManager.unregisterNetworkCallback(callback) }
        registered = false
        synchronized(selectionLock) {
            matching.clear()
            arrivalOrder.clear()
            bestMatchingNetwork = null
        }
    }

    fun describe(): String {
        val capabilities = currentCapabilities ?: return "offline"
        return NetworkCapabilityPolicy.label(factsOf(capabilities))
    }

    fun isOnline(): Boolean = _online.value

    /** Meteredness of the selected underlying network, from its own capabilities. */
    fun isMetered(): Boolean {
        val capabilities = currentCapabilities ?: return false
        return NetworkCapabilityPolicy.isMetered(factsOf(capabilities))
    }

    /** Reads the current non-VPN network and capabilities without following the VPN. */
    private fun seedInitialNetworkLocked() {
        val networks = runCatching { connectivityManager.allNetworks }.getOrNull() ?: return
        var order = arrivalCounter
        for (network in networks) {
            val capabilities = capabilitiesOf(network) ?: continue
            val facts = factsOf(capabilities)
            if (!NetworkCapabilityPolicy.isUsableUnderlying(facts)) continue
            order += 1
            matching[network] = capabilities
            arrivalOrder[network] = order
        }
        if (order != arrivalCounter) arrivalCounter = order
        if (usesBestMatchingCallback()) {
            bestMatchingNetwork = rankedBestLocked()
        }
    }

    private fun rankedBestLocked(): Network? {
        var bestNetwork: Network? = null
        var bestTransport = UnderlyingTransport.OTHER
        var bestValidated = false
        var bestArrival = Long.MIN_VALUE
        for ((network, storedCapabilities) in matching) {
            val capabilities = storedCapabilities ?: continue
            val facts = factsOf(capabilities)
            if (!NetworkCapabilityPolicy.isUsableUnderlying(facts)) continue
            val arrival = arrivalOrder[network] ?: 0L
            if (bestNetwork == null || NetworkCapabilityPolicy.betterCandidate(
                    facts.transport,
                    facts.validated,
                    arrival,
                    bestTransport,
                    bestValidated,
                    bestArrival,
                )
            ) {
                bestNetwork = network
                bestTransport = facts.transport
                bestValidated = facts.validated
                bestArrival = arrival
            }
        }
        return bestNetwork
    }

    private fun refreshSelectionLocked() {
        val selectedNetwork: Network?
        if (usesBestMatchingCallback()) {
            val best = bestMatchingNetwork
            val bestCapabilities = best?.let { matching[it] }
            selectedNetwork = if (best != null &&
                bestCapabilities != null &&
                NetworkCapabilityPolicy.isUsableUnderlying(factsOf(bestCapabilities))
            ) {
                best
            } else {
                null
            }
        } else {
            selectedNetwork = rankedBestLocked()
        }
        publishSelectionLocked(selectedNetwork, selectedNetwork?.let { matching[it] })
    }

    private fun publishSelectionLocked(network: Network?, capabilities: NetworkCapabilities?) {
        _currentNetwork.value = network
        currentCapabilities = capabilities
        val facts = capabilities?.let(::factsOf)
        val online = facts != null && NetworkCapabilityPolicy.isOnline(facts)
        _online.value = online
        val label = when {
            network == null || facts == null -> "disconnected"
            else -> NetworkCapabilityPolicy.label(facts)
        }
        // Do not publish a synthetic "disconnected" event at startup before any
        // network was ever seen; onLost will publish it after a real network.
        if (network == null && lastPublished == null) return
        val change = NetworkChange(network, online, label)
        val previous = lastPublished
        if (previous != null &&
            previous.network == change.network &&
            previous.online == change.online &&
            previous.label == change.label
        ) {
            return
        }
        lastPublished = change
        _lastChange.value = change
    }

    private fun capabilitiesOf(network: Network): NetworkCapabilities? =
        runCatching { connectivityManager.getNetworkCapabilities(network) }.getOrNull()

    private fun isVpn(capabilities: NetworkCapabilities): Boolean =
        capabilities.hasTransport(NetworkCapabilities.TRANSPORT_VPN)

    private fun factsOf(capabilities: NetworkCapabilities): UnderlyingNetworkFacts {
        val transport = when {
            capabilities.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) -> UnderlyingTransport.WIFI
            capabilities.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR) -> UnderlyingTransport.CELLULAR
            capabilities.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET) -> UnderlyingTransport.ETHERNET
            else -> UnderlyingTransport.OTHER
        }
        return UnderlyingNetworkFacts(
            hasInternet = capabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET),
            isVpn = capabilities.hasTransport(NetworkCapabilities.TRANSPORT_VPN),
            validated = capabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED),
            notMetered = capabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_METERED),
            transport = transport,
        )
    }

    data class NetworkChange(
        val network: Network?,
        val online: Boolean,
        val label: String,
        val timestampMillis: Long = System.currentTimeMillis(),
    )
}
