package persona.linkprobe

import android.annotation.SuppressLint
import okhttp3.OkHttpClient
import java.security.MessageDigest
import java.security.cert.CertificateException
import java.security.cert.X509Certificate
import java.util.Base64
import java.util.concurrent.TimeUnit
import javax.net.ssl.SSLContext
import javax.net.ssl.X509TrustManager

/** Accepts only a certificate whose public key has one of [pins]; it never falls back to the system CAs. */
@SuppressLint("CustomX509TrustManager") // the hub's certificate is self-signed: the pin from pairing is the trust
internal class PinnedTrust(private val pins: Collection<String>) : X509TrustManager {
    override fun checkServerTrusted(chain: Array<out X509Certificate>?, authType: String?) {
        val leaf = chain?.firstOrNull() ?: throw CertificateException("no certificate")
        val digest = MessageDigest.getInstance("SHA-256").digest(leaf.publicKey.encoded)
        if (Base64.getUrlEncoder().withoutPadding().encodeToString(digest) !in pins) throw CertificateException("hub key mismatch")
    }

    override fun checkClientTrusted(chain: Array<out X509Certificate>?, authType: String?) = throw CertificateException("no clients")
    override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
}

/** The client for one hub. Redirects are off, so a credential only ever goes to a paired address. */
internal fun hubClient(pins: Collection<String>): OkHttpClient {
    val builder = OkHttpClient.Builder().followRedirects(false).followSslRedirects(false)
        .connectTimeout(8, TimeUnit.SECONDS).readTimeout(8, TimeUnit.SECONDS)
        .pingInterval(10, TimeUnit.SECONDS) // as persona-link; OkHttp fails the socket when a pong is a whole interval late
    if (pins.isNotEmpty()) {
        val trust = PinnedTrust(pins)
        val context = SSLContext.getInstance("TLS").apply { init(null, arrayOf(trust), null) }
        builder.sslSocketFactory(context.socketFactory, trust)
            .hostnameVerifier { _, _ -> true } // the pin already names the hub; its certificate names no address
    }
    return builder.build()
}
