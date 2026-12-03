package persona.spacepro.ui

import android.webkit.CookieManager
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.platform.LocalContext
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext
import persona.spacepro.remote.HubWebGateway
import persona.spacepro.remote.WorkspaceDraftStore
import persona.spacepro.state.HubWebAccess
import kotlin.coroutines.resume

internal sealed interface WorkspaceGateway {
    data object Starting : WorkspaceGateway
    data object Failed : WorkspaceGateway
    data class Ready(val origin: String) : WorkspaceGateway
}

/** Own the local service and its browser-only session for exactly the lifetime of one pairing. */
@Composable
internal fun workspaceGateway(access: HubWebAccess, retry: Int, persistDrafts: Boolean = false): WorkspaceGateway {
    val app = LocalContext.current.applicationContext
    var result by remember(access, retry, persistDrafts) { mutableStateOf<WorkspaceGateway>(WorkspaceGateway.Starting) }
    LaunchedEffect(access, retry, persistDrafts, app) {
        try {
            withContext(Dispatchers.IO) {
                val drafts = try {
                    access.hubId?.takeIf { persistDrafts }?.let { WorkspaceDraftStore.open(app, it, access.bearerToken) }
                } catch (_: Exception) {
                    // A temporarily unavailable draft store must not interrupt the paired workspace.
                    null
                }
                val gateway = HubWebGateway.open(access, PackagedHubWeb(app.assets), drafts = drafts)
                val name = gateway.cookie.substringBefore('=')
                try {
                    withContext(Dispatchers.Main.immediate) {
                        val accepted = suspendCancellableCoroutine<Boolean> { continuation ->
                            CookieManager.getInstance().setCookie(gateway.origin, gateway.cookie) {
                                if (continuation.isActive) continuation.resume(it)
                            }
                        }
                        check(accepted)
                        result = WorkspaceGateway.Ready(gateway.origin)
                    }
                    awaitCancellation()
                } finally {
                    gateway.close()
                    withContext(NonCancellable + Dispatchers.Main.immediate) {
                        CookieManager.getInstance().setCookie(gateway.origin, "$name=; Path=/; Max-Age=0; HttpOnly; SameSite=Strict")
                    }
                }
            }
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            result = WorkspaceGateway.Failed
        }
    }
    return result
}
