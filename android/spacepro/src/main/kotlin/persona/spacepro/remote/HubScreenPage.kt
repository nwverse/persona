package persona.spacepro.remote

import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import persona.spacepro.pairing.PairingInputParser
import java.net.URI
import java.net.URLEncoder
import java.nio.charset.StandardCharsets

/** Navigation and origin checks shared by the workspace and its detached remote display. */
object HubScreenPage {
    /** The official screen module gets its session from the local workspace. */
    fun url(
        hubBaseUrl: String,
        machineId: String,
        machineName: String,
        reload: Int = 0,
    ): String {
        val base = hubBaseUrl.trim().trimEnd('/')
        val encodedMachine = encodePathSegment(machineId)
        val query = if (reload > 0) "?reload=$reload" else ""
        return "$base/screen/$encodedMachine$query#embed=1&name=${encodePathSegment(machineName)}"
    }

    /** Formats a URL's `"host:port"` origin key matching `HubPairingClient.systemTrustedOrigin`, canonicalizing IPv6 literals. */
    fun originKey(rawUrl: String): String? {
        val url = rawUrl.trim().toHttpUrlOrNull() ?: return null
        val host = if (':' in url.host) "[${url.host}]" else url.host
        return "$host:${url.port}"
    }

    /**
     * Allows only the hub transports pairing accepts (`PairingInputParser.normalizedHubTransport`), so untrusted cleartext or non-canonical addresses are rejected.
     */
    fun isAllowedHubUrl(rawUrl: String): Boolean {
        val uri = runCatching { URI(rawUrl.trim()) }.getOrNull() ?: return false
        return PairingInputParser.normalizedHubTransport(uri) != null
    }

    /** Restricts WebView navigations strictly to the same scheme + host:port origin as [allowedHubUrl]. */
    fun isSameHubOrigin(candidateUrl: String?, allowedHubUrl: String): Boolean {
        val candidate = candidateUrl?.trim()?.takeIf(String::isNotEmpty) ?: return false
        val candUri = runCatching { URI(candidate) }.getOrNull() ?: return false
        val allowedUri = runCatching { URI(allowedHubUrl.trim()) }.getOrNull() ?: return false
        val candScheme = candUri.scheme?.lowercase() ?: return false
        val allowedScheme = allowedUri.scheme?.lowercase() ?: return false
        if (candScheme != allowedScheme || candUri.rawUserInfo != null || allowedUri.rawUserInfo != null) return false
        val candOrigin = originKey(candidate) ?: return false
        val allowedOrigin = originKey(allowedHubUrl) ?: return false
        return candOrigin == allowedOrigin
    }

    fun isScreenDocument(candidateUrl: String?, screenUrl: String): Boolean =
        isSameHubOrigin(candidateUrl, screenUrl) &&
            candidateUrl?.toHttpUrlOrNull()?.encodedPath == screenUrl.toHttpUrlOrNull()?.encodedPath

    private fun encodePathSegment(segment: String): String =
        URLEncoder.encode(segment, StandardCharsets.UTF_8.name()).replace("+", "%20")
}
