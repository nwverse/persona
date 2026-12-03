package persona.spacepro.pairing

import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import persona.core.contracts.api.PairingRequest
import persona.core.domain.Pairing
import persona.core.hub.HubPairingClient
import java.net.URI

/** Parsed pairing input accepted from headset QR scanning, deep links, or manual entry. */
data class ParsedPairingInput(
    val url: String,
    val token: String,
    val hubId: String? = null,
    val fingerprint: String? = null,
    val tlsPort: Int? = null,
    val alternates: List<String> = emptyList(),
    val systemOrigins: Set<String> = emptySet(),
)

object PairingInputParser {
    fun parse(rawInput: String, manualToken: String = ""): ParsedPairingInput? {
        val trimmed = rawInput.trim()
        if (trimmed.isEmpty()) return null

        Pairing.parse(trimmed)?.let { parsed ->
            val request = PairingRequest(
                url = parsed.url,
                token = parsed.token,
                hub = parsed.hub,
                fp = parsed.fp,
                tls = parsed.tls,
                alt = parsed.alt,
            )
            val rawAddresses = runCatching { HubPairingClient.addresses(request) }.getOrNull() ?: return null
            val candidates = rawAddresses
                .mapNotNull(::normalizeUrl)
                .distinct()
            val primary = candidates.firstOrNull() ?: return null
            val systemOrigins = setOfNotNull(HubPairingClient.systemTrustedOrigin(request))
            return ParsedPairingInput(
                url = primary,
                token = parsed.token,
                hubId = parsed.hub?.takeIf(String::isNotBlank),
                fingerprint = parsed.fp?.takeIf(String::isNotBlank),
                tlsPort = parsed.tls,
                alternates = candidates.drop(1),
                systemOrigins = systemOrigins,
            )
        }

        val normalizedUrl = normalizeUrl(trimmed) ?: return null
        val token = manualToken.trim()
        if (token.isEmpty()) return null
        return ParsedPairingInput(
            url = normalizedUrl,
            token = token,
        )
    }

    fun normalizeUrl(raw: String): String? {
        val candidate = raw.trim().trimEnd('/')
        if (candidate.isEmpty() || candidate.any(Char::isWhitespace)) return null
        val withScheme = when {
            candidate.startsWith("https://", ignoreCase = true) -> candidate
            candidate.startsWith("http://", ignoreCase = true) -> candidate
            else -> "https://$candidate"
        }
        val uri = runCatching { URI(withScheme) }.getOrNull() ?: return null
        return normalizedHubTransport(uri)
    }

    /** Pairing, restored endpoints and WebViews share Android's loopback-only cleartext policy. */
    internal fun normalizedHubTransport(uri: URI): String? {
        val host = uri.host ?: return null
        if (uri.rawUserInfo != null || '%' in host || hasAmbiguousNumericHost(host)) return null
        val parsed = uri.toString().toHttpUrlOrNull() ?: return null
        if (parsed.isHttps) return uri.toString()

        // Use a spelling present in the OS cleartext allowlist even for expanded or mapped loopback.
        val loopback = when (parsed.host) {
            "localhost", "127.0.0.1" -> parsed.host
            "::1" -> "[::1]"
            "::ffff:7f00:1" -> "127.0.0.1"
            else -> return null
        }
        return uri.toString().replaceFirst(host, loopback)
    }

    private val numericLabel = Regex("(?i)(?:[0-9]+|0x[0-9a-f]+)")

    private fun hasAmbiguousNumericHost(host: String): Boolean {
        val bare = host.removeSurrounding("[", "]").removeSuffix(".")
        if (':' in bare && '.' !in bare) return false
        val parts = bare.substringAfterLast(':').split('.')
        if (parts.any { !numericLabel.matches(it) }) return false
        return parts.size != 4 || parts.any { part ->
            val octet = part.toIntOrNull()
            octet == null || octet !in 0..255 || part != octet.toString()
        }
    }
}
