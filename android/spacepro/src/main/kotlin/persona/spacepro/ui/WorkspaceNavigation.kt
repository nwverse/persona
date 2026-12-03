package persona.spacepro.ui

import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import persona.core.contracts.SessionKey
import persona.spacepro.remote.HubScreenPage

/** OS window actions are offered for the route the full Web client is displaying. */
internal data class WorkspaceLocation(val session: SessionKey? = null, val machine: String? = null) {
    companion object {
        private val ASSISTANT_PATHS = setOf("persona", "j")

        fun from(url: String?, origin: String): WorkspaceLocation {
            if (!HubScreenPage.isSameHubOrigin(url, origin)) return WorkspaceLocation()
            val address = url?.toHttpUrlOrNull() ?: return WorkspaceLocation()

            val path = address.pathSegments
            return when {
                path.size == 3 && path[0] == "s" -> session(path[1], path[2])
                path.size == 5 && path[0] == "t" -> session(path[1], path[4])
                path.size == 2 && path[0] in ASSISTANT_PATHS -> session(address.queryParameter("machine"), path[1])
                path.size >= 2 && path[0] == "machines" -> WorkspaceLocation(machine = path[1].takeIf(String::isNotBlank))
                else -> WorkspaceLocation()
            }
        }

        /** Only document paths can enter Android's saved navigation state. Keep a conversation's machine binding. */
        fun resumableRoute(url: String?, origin: String): String? {
            if (!HubScreenPage.isSameHubOrigin(url, origin)) return null
            val address = url?.toHttpUrlOrNull() ?: return null
            val path = address.pathSegments
            val root = path.firstOrNull()
            if (PackagedHubWeb.isReservedRoot(root) || root == "assets" || root == "pake") return null
            val route = address.newBuilder().query(null).fragment(null)
            if (path.size == 2 && path[0] in ASSISTANT_PATHS) {
                for (name in listOf("machine", "manager")) {
                    address.queryParameterValues(name).singleOrNull()?.takeIf(String::isNotBlank)?.let { route.addQueryParameter(name, it) }
                }
            }
            val clean = route.build()
            return clean.encodedPath + (clean.encodedQuery?.let { "?$it" } ?: "")
        }

        fun externalLink(url: String): Boolean {
            val address = url.toHttpUrlOrNull() ?: return false
            val host = address.host.trimEnd('.')
            return address.isHttps && address.username.isEmpty() && address.password.isEmpty() &&
                host != "localhost" && !host.endsWith(".localhost") && host != "::1" && !host.startsWith("127.")
        }

        fun windowAction(url: String, origin: String): WorkspaceLocation? {
            val address = url.toHttpUrlOrNull() ?: return null
            if (!HubScreenPage.isSameHubOrigin(url, origin) || address.encodedPath != "/_spacepro/window" ||
                address.fragment != null || address.queryParameterValues("type").size != 1
            ) return null
            val machine = address.queryParameterValues("machine").singleOrNull()?.takeIf(String::isNotBlank) ?: return null
            return when (address.queryParameter("type")) {
                "agent" -> {
                    val id = address.queryParameterValues("session").singleOrNull()?.takeIf(String::isNotBlank) ?: return null
                    if (address.queryParameterNames != setOf("type", "machine", "session")) return null
                    WorkspaceLocation(SessionKey(machine, id), machine)
                }
                "screen" -> if (address.queryParameterNames == setOf("type", "machine")) WorkspaceLocation(machine = machine) else null
                else -> null
            }
        }

        private fun session(machine: String?, id: String): WorkspaceLocation =
            if (machine.isNullOrBlank() || id.isBlank()) WorkspaceLocation()
            else WorkspaceLocation(SessionKey(machine, id), machine)
    }
}

/** The launch activity and the spatial Compose host are separate Android surfaces. */
internal object HubWorkspaceBack {
    private var active: (() -> Boolean)? = null

    fun bind(handler: () -> Boolean) { active = handler }
    fun unbind(handler: () -> Boolean) { if (active === handler) active = null }
    fun goBack(): Boolean = active?.invoke() == true
}
