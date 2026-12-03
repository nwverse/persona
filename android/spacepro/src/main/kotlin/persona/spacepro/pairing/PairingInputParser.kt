package persona.spacepro.pairing

import persona.core.contracts.api.PairingRequest
import persona.core.domain.Pairing
import persona.core.hub.HubPairingClient
import java.net.URI
import java.net.URLDecoder
import java.net.URLEncoder
import java.nio.charset.StandardCharsets

/** Parsed pairing input accepted from headset QR scanning, deep links, auto-pair provisioning, or manual entry. */
data class ParsedPairingInput(
    val url: String,
    val token: String,
    val hubId: String? = null,
    val fingerprint: String? = null,
    val tlsPort: Int? = null,
    val alternates: List<String> = emptyList(),
    val systemOrigins: Set<String> = emptySet(),
    val deviceId: String? = null,
) {
    override fun toString(): String =
        "ParsedPairingInput(url=$url, hubId=$hubId, tlsPort=$tlsPort, alternates=${alternates.size}, token=<redacted>)"
}

object PairingInputParser {
    const val DEFAULT_LOCAL_HTTP_PORT = 18660
    const val DEFAULT_LOCAL_TLS_PORT = 18662
    val AUTO_PAIR_LOOPBACK_PORTS: Set<Int> = setOf(DEFAULT_LOCAL_HTTP_PORT, DEFAULT_LOCAL_TLS_PORT)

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

    /**
     * Returns true when a parsed pairing link targets local loopback (`127.0.0.1`, `localhost`, or `[::1]`)
     * on the local Persona Hub ports (`18660` / `18662`), enabling zero-friction silent auto-pair over adb reverse.
     */
    fun isLoopbackPairing(parsed: ParsedPairingInput): Boolean {
        val uri = runCatching { URI(parsed.url) }.getOrNull() ?: return false
        val host = uri.host?.takeIf(String::isNotBlank) ?: return false
        if (!isLoopbackHost(host)) return false
        val port = uri.port
        return port in AUTO_PAIR_LOOPBACK_PORTS
    }

    /** True when [rawUrl] is an HTTP(S) URL targeting strict local loopback (`127.0.0.1`, `localhost`, `[::1]`). */
    fun isLoopbackUrl(rawUrl: String): Boolean {
        val normalized = normalizeUrl(rawUrl) ?: return false
        val uri = runCatching { URI(normalized) }.getOrNull() ?: return false
        val host = uri.host?.takeIf(String::isNotBlank) ?: return false
        return isLoopbackHost(host)
    }

    /**
     * Authoritative guard for silent auto-pairing without user confirmation:
     * only strict local loopback targets may ever bypass replacement confirmation (ports 18660/18662 by default,
     * or any loopback port when an explicit ADB provisioning extra is present). Remote URLs always require confirmation.
     */
    fun isSilentAutoPairAllowed(parsed: ParsedPairingInput, explicitAutoPair: Boolean): Boolean =
        isLoopbackPairing(parsed) || (explicitAutoPair && isLoopbackUrl(parsed.url))

    /** Strict loopback check (`127.0.0.1`, `localhost`, `::1`, or `::ffff:127.0.0.1`), rejecting octal/spoofed hosts. */
    internal fun isLoopbackHost(host: String): Boolean {
        val lower = host.trim().lowercase().trim('[', ']')
        if (lower.isEmpty()) return false
        if (lower == "localhost") return true
        parseIpv4Bytes(lower)?.let { bytes ->
            return (bytes[0].toInt() and 0xFF) == 127 &&
                (bytes[1].toInt() and 0xFF) == 0 &&
                (bytes[2].toInt() and 0xFF) == 0 &&
                (bytes[3].toInt() and 0xFF) == 1
        }
        parseIpv6Bytes(lower)?.let { bytes ->
            val isV6Loopback = (0 until 15).all { bytes[it] == 0.toByte() } && bytes[15] == 1.toByte()
            if (isV6Loopback) return true
            val isV4Mapped = (0 until 10).all { bytes[it] == 0.toByte() } &&
                bytes[10] == 0xFF.toByte() &&
                bytes[11] == 0xFF.toByte()
            if (isV4Mapped) {
                return (bytes[12].toInt() and 0xFF) == 127 &&
                    (bytes[13].toInt() and 0xFF) == 0 &&
                    (bytes[14].toInt() and 0xFF) == 0 &&
                    (bytes[15].toInt() and 0xFF) == 1
            }
        }
        return false
    }

    /**
     * Rewrites a `persona://pair?...` URI produced by `persona-hub pair` so its primary `url` points to
     * `http://127.0.0.1:<httpPort>` (with `tls=<tlsPort>` when pinned) while retaining safe non-loopback `alt`s.
     */
    fun rewriteToLoopback(
        rawPairUri: String,
        httpPort: Int = DEFAULT_LOCAL_HTTP_PORT,
        tlsPort: Int = DEFAULT_LOCAL_TLS_PORT,
    ): String? {
        if (httpPort !in 1..65535 || tlsPort !in 1..65535) return null
        val trimmed = rawPairUri.trim()
        val uri = runCatching { URI(trimmed) }.getOrNull() ?: return null
        if (!uri.scheme.equals("persona", ignoreCase = true) || !uri.host.equals("pair", ignoreCase = true)) {
            return null
        }
        val query = uri.rawQuery?.takeIf(String::isNotBlank) ?: return null
        val params = mutableListOf<Pair<String, String>>()
        for (pair in query.split('&')) {
            if (pair.isEmpty()) continue
            val eq = pair.indexOf('=')
            val key = decodeQuery(if (eq >= 0) pair.substring(0, eq) else pair)
            val value = if (eq >= 0) decodeQuery(pair.substring(eq + 1)) else ""
            params += key to value
        }
        val token = params.firstOrNull { it.first == "token" }?.second?.takeIf(String::isNotBlank) ?: return null
        val originalUrl = params.firstOrNull { it.first == "url" }?.second?.let(::normalizeUrl)
        val hub = params.firstOrNull { it.first == "hub" }?.second?.takeIf(String::isNotBlank)
        val fp = params.firstOrNull { it.first == "fp" }?.second?.takeIf(String::isNotBlank)
        val origAlts = params.filter { it.first == "alt" }.mapNotNull { normalizeUrl(it.second) }

        val loopbackHttp = "http://127.0.0.1:$httpPort"
        val outParams = mutableListOf<Pair<String, String>>()
        outParams += "url" to loopbackHttp
        outParams += "token" to token
        hub?.let { outParams += "hub" to it }
        fp?.let {
            outParams += "fp" to it
            outParams += "tls" to tlsPort.toString()
        }
        val preservedAlts = buildList {
            if (originalUrl != null && !isLoopbackUrl(originalUrl)) add(originalUrl)
            origAlts.filterNot(::isLoopbackUrl).forEach(::add)
        }.distinct()
        preservedAlts.forEach { outParams += "alt" to it }

        val encodedQuery = outParams.joinToString("&") { (k, v) -> "${encodeQuery(k)}=${encodeQuery(v)}" }
        return "persona://pair?$encodedQuery"
    }

    private fun decodeQuery(raw: String): String =
        URLDecoder.decode(raw, StandardCharsets.UTF_8.name())

    private fun encodeQuery(raw: String): String =
        URLEncoder.encode(raw, StandardCharsets.UTF_8.name())

    fun normalizeUrl(raw: String): String? {
        val candidate = raw.trim().trimEnd('/')
        if (candidate.isEmpty() || candidate.any(Char::isWhitespace)) return null
        val withScheme = when {
            candidate.startsWith("https://", ignoreCase = true) -> candidate
            candidate.startsWith("http://", ignoreCase = true) -> candidate
            else -> "https://$candidate"
        }
        val uri = runCatching { URI(withScheme) }.getOrNull() ?: return null
        val scheme = uri.scheme?.lowercase() ?: return null
        if (scheme != "https" && scheme != "http") return null
        val host = uri.host?.takeIf(String::isNotBlank) ?: return null
        if (!isSafeHostLiteralOrName(host)) return null
        if (scheme == "http" && !isPrivateOrLoopbackHost(host)) return null
        return withScheme
    }

    /** Rejects malformed IPv6 literals and non-canonical numeric/octal/hex IPv4 literals on any scheme. */
    internal fun isSafeHostLiteralOrName(host: String): Boolean {
        val bare = host.trim().lowercase().trim('[', ']')
        if (bare.isEmpty()) return false
        if (':' in bare) {
            return parseIpv6Bytes(bare) != null
        }
        val stripped = bare.removeSuffix(".")
        if (stripped.isEmpty()) return false
        val labels = stripped.split('.')
        val allNumeric = labels.all { label ->
            label.isNotEmpty() && (
                label.all { ch -> ch in '0'..'9' } ||
                    (label.startsWith("0x") && label.length > 2 && label.drop(2).all { ch -> ch in '0'..'9' || ch in 'a'..'f' })
                )
        }
        if (allNumeric) {
            return parseIpv4Bytes(stripped) != null
        }
        return true
    }

    internal fun isPrivateOrLoopbackHost(host: String): Boolean {
        val lower = host.trim().lowercase().trim('[', ']')
        if (lower.isEmpty()) return false
        if (lower == "localhost" || lower.endsWith(".local")) return true

        parseIpv4Bytes(lower)?.let { return isPrivateOrLoopbackIpv4(it) }
        parseIpv6Bytes(lower)?.let { return isPrivateOrLoopbackIpv6(it) }
        return false
    }

    /** Four decimal octets 0..255 without leading zeros (`010.0.0.1` is octal in Chromium/WHATWG URL). */
    internal fun parseIpv4Bytes(raw: String): ByteArray? {
        val labels = raw.split('.')
        if (
            labels.size != 4 ||
            labels.any { label ->
                label.isEmpty() ||
                    label.length > 3 ||
                    (label.length > 1 && label[0] == '0') ||
                    !label.all { ch -> ch in '0'..'9' }
            }
        ) {
            return null
        }
        val out = ByteArray(4)
        for (i in 0 until 4) {
            val v = labels[i].toIntOrNull() ?: return null
            if (v !in 0..255) return null
            out[i] = v.toByte()
        }
        return out
    }

    private fun isPrivateOrLoopbackIpv4(bytes: ByteArray): Boolean {
        val a = bytes[0].toInt() and 0xFF
        val b = bytes[1].toInt() and 0xFF
        return a == 127 ||
            a == 10 ||
            (a == 172 && b in 16..31) ||
            (a == 192 && b == 168) ||
            (a == 100 && b in 64..127)
    }

    /** Parses a literal IPv6 address (with optional `::` and IPv4 tail) to 16 raw bytes with zero DNS lookups. */
    internal fun parseIpv6Bytes(raw: String): ByteArray? {
        val bare = raw.trim().lowercase().trim('[', ']')
        if (bare.isEmpty() || !bare.contains(':') || bare.contains('%')) return null
        val doubleColonIdx = bare.indexOf("::")
        if (doubleColonIdx >= 0 && bare.indexOf("::", doubleColonIdx + 2) >= 0) return null

        val leftStr = if (doubleColonIdx >= 0) bare.substring(0, doubleColonIdx) else bare
        val rightStr = if (doubleColonIdx >= 0) bare.substring(doubleColonIdx + 2) else ""

        fun parseSegmentGroup(part: String, allowIpv4Tail: Boolean): List<Int>? {
            if (part.isEmpty()) return emptyList()
            val tokens = part.split(':')
            val hextets = mutableListOf<Int>()
            for ((idx, tok) in tokens.withIndex()) {
                if (tok.isEmpty()) return null
                if (tok.contains('.')) {
                    if (!allowIpv4Tail || idx != tokens.lastIndex) return null
                    val v4 = parseIpv4Bytes(tok) ?: return null
                    hextets += ((v4[0].toInt() and 0xFF) shl 8) or (v4[1].toInt() and 0xFF)
                    hextets += ((v4[2].toInt() and 0xFF) shl 8) or (v4[3].toInt() and 0xFF)
                } else {
                    if (tok.length > 4 || !tok.all { it in '0'..'9' || it in 'a'..'f' }) return null
                    hextets += tok.toInt(16)
                }
            }
            return hextets
        }

        val left = parseSegmentGroup(leftStr, allowIpv4Tail = doubleColonIdx < 0) ?: return null
        val right = if (doubleColonIdx >= 0) parseSegmentGroup(rightStr, allowIpv4Tail = true) ?: return null else emptyList()

        val total = left.size + right.size
        val hextets = if (doubleColonIdx >= 0) {
            if (total >= 8) return null
            left + List(8 - total) { 0 } + right
        } else {
            if (total != 8) return null
            left
        }

        val out = ByteArray(16)
        for (i in 0 until 8) {
            out[i * 2] = ((hextets[i] ushr 8) and 0xFF).toByte()
            out[i * 2 + 1] = (hextets[i] and 0xFF).toByte()
        }
        return out
    }

    /** Formats a 16-byte IPv6 address into RFC 5952 canonical compressed lowercase hex form. */
    internal fun canonicalizeIpv6(bytes: ByteArray): String {
        val hextets = IntArray(8) { i ->
            ((bytes[i * 2].toInt() and 0xFF) shl 8) or (bytes[i * 2 + 1].toInt() and 0xFF)
        }
        var bestStart = -1
        var bestLen = 0
        var runStart = -1
        var runLen = 0
        for (i in 0 until 8) {
            if (hextets[i] == 0) {
                if (runStart < 0) runStart = i
                runLen++
                if (runLen > bestLen) {
                    bestStart = runStart
                    bestLen = runLen
                }
            } else {
                runStart = -1
                runLen = 0
            }
        }
        if (bestLen < 2) {
            return hextets.joinToString(":") { it.toString(16) }
        }
        val sb = StringBuilder()
        var i = 0
        while (i < 8) {
            if (i == bestStart) {
                sb.append("::")
                i += bestLen
            } else {
                if (sb.isNotEmpty() && !sb.endsWith(":")) sb.append(':')
                sb.append(hextets[i].toString(16))
                i++
            }
        }
        return sb.toString()
    }

    private fun isPrivateOrLoopbackIpv6(bytes: ByteArray): Boolean {
        // Loopback ::1
        val isLoopback = (0 until 15).all { bytes[it] == 0.toByte() } && bytes[15] == 1.toByte()
        if (isLoopback) return true
        // Unique Local Address (ULA) fc00::/7
        val b0 = bytes[0].toInt() and 0xFF
        val b1 = bytes[1].toInt() and 0xFF
        if ((b0 and 0xFE) == 0xFC) return true
        // Link-local fe80::/10
        if (b0 == 0xFE && (b1 and 0xC0) == 0x80) return true
        // IPv4-mapped ::ffff:a.b.c.d
        val isV4Mapped = (0 until 10).all { bytes[it] == 0.toByte() } &&
            bytes[10] == 0xFF.toByte() &&
            bytes[11] == 0xFF.toByte()
        if (isV4Mapped) {
            return isPrivateOrLoopbackIpv4(bytes.copyOfRange(12, 16))
        }
        return false
    }
}
