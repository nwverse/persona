package persona.spacepro.remote

import java.io.IOException
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.Proxy
import java.net.Socket
import java.net.SocketAddress
import javax.net.SocketFactory

/** An ADB reverse always terminates on this device. The platform's SOCKS selector must not receive its requests. */
internal object LoopbackHubSockets : SocketFactory() {
    override fun createSocket(): Socket = object : Socket(Proxy.NO_PROXY) {
        override fun connect(endpoint: SocketAddress?, timeout: Int) {
            if ((endpoint as? InetSocketAddress)?.address?.isLoopbackAddress != true) {
                throw IOException("Expected a loopback peer")
            }
            super.connect(endpoint, timeout)
        }
    }

    override fun createSocket(host: String, port: Int): Socket = connected(InetSocketAddress(host, port))
    override fun createSocket(host: InetAddress, port: Int): Socket = connected(InetSocketAddress(host, port))

    override fun createSocket(host: String, port: Int, local: InetAddress, localPort: Int): Socket =
        connected(InetSocketAddress(host, port), InetSocketAddress(local, localPort))

    override fun createSocket(host: InetAddress, port: Int, local: InetAddress, localPort: Int): Socket =
        connected(InetSocketAddress(host, port), InetSocketAddress(local, localPort))

    private fun connected(peer: InetSocketAddress, local: InetSocketAddress? = null): Socket {
        val socket = createSocket()
        try {
            if (local != null) socket.bind(local)
            socket.connect(peer)
            return socket
        } catch (failure: Throwable) {
            socket.close()
            throw failure
        }
    }
}
