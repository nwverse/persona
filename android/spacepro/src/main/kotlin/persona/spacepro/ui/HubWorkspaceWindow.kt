package persona.spacepro.ui

import android.annotation.SuppressLint
import android.content.ActivityNotFoundException
import android.content.Intent
import android.graphics.Bitmap
import android.view.View
import android.webkit.CookieManager
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebResourceResponse
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Toast
import androidx.annotation.StringRes
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.alpha
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.Text
import com.pico.spatial.ui.design.windows.Toolbar
import com.pico.spatial.ui.platform.ViewPoint
import persona.core.contracts.api.ConnectionState
import persona.spacepro.R
import persona.spacepro.hooks.PicoOsHooks
import persona.spacepro.platform.LaunchActivity
import persona.spacepro.platform.WorkspaceWebMedia
import persona.spacepro.remote.HubScreenPage
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.WorkspaceMode
import persona.spacepro.state.WorkspaceShortcut

@Composable
internal fun HubWorkspaceWindow(state: SpatialUiState, controller: SpatialAppController, modifier: Modifier = Modifier) {
    val context = LocalContext.current
    val live = state.workspaceMode as? WorkspaceMode.Live ?: return
    val access = state.hubWebAccess
    val blocked = live.connectionState == ConnectionState.Revoked || live.connectionState == ConnectionState.CertificateMismatch
    var retry by remember { mutableIntStateOf(0) }
    var toolsOpen by remember { mutableStateOf(false) }
    var browser by remember { mutableStateOf<WebView?>(null) }
    var location by remember { mutableStateOf(WorkspaceLocation()) }
    var lastPath by rememberSaveable(live.hubId) { mutableStateOf("/") }
    val openSettings = {
        toolsOpen = false
        controller.openManualPairingSettings()
    }
    val reconnect: () -> Unit = {
        controller.reconnectHub()
        retry++
    }
    val gateway = if (access != null && !blocked) workspaceGateway(access, retry, persistDrafts = true) else WorkspaceGateway.Failed
    val back: () -> Boolean = {
        when {
            toolsOpen -> { toolsOpen = false; true }
            browser?.canGoBack() == true -> { browser?.goBack(); true }
            else -> false
        }
    }
    DisposableEffect(browser, toolsOpen, state.settingsOpen) {
        if (!state.settingsOpen) HubWorkspaceBack.bind(back)
        onDispose { HubWorkspaceBack.unbind(back) }
    }

    Box(modifier.alpha(if (state.settingsOpen) 0f else 1f)) {
        when (gateway) {
            WorkspaceGateway.Starting -> Text(
                stringResource(R.string.spacepro_connecting_badge), modifier = Modifier.align(Alignment.Center),
            )
            WorkspaceGateway.Failed -> WorkspaceRecovery(
                message = when (live.connectionState) {
                    ConnectionState.Revoked -> R.string.spacepro_err_hub_access_rejected
                    ConnectionState.CertificateMismatch -> R.string.spacepro_err_hub_certificate_mismatch
                    ConnectionState.WaitingForNetwork -> R.string.spacepro_workspace_offline
                    else -> R.string.spacepro_workspace_unavailable
                },
                onConnect = openSettings,
                onRetry = if (blocked) null else reconnect,
            )
            is WorkspaceGateway.Ready -> key(gateway.origin) {
                WorkspaceBrowser(
                    origin = gateway.origin,
                    startPath = lastPath,
                    covered = state.settingsOpen,
                    shortcut = state.pendingWorkspaceShortcut,
                    onShortcutHandled = controller::consumeWorkspaceShortcut,
                    onView = { browser = it },
                    onLocation = { url ->
                        location = WorkspaceLocation.from(url, gateway.origin)
                        WorkspaceLocation.resumableRoute(url, gateway.origin)?.let { lastPath = it }
                    },
                    onConnect = openSettings,
                    onRetry = reconnect,
                    onWindow = { target ->
                        if (target.session != null) {
                            state.sessions.firstOrNull { it.key == target.session }?.let { controller.popOutAgentWindow(context, it.key) }
                        } else {
                            state.machines.firstOrNull { it.id == target.machine && it.online }?.let { controller.openRemoteScreenWindow(context, it) }
                        }
                    },
                )
            }
        }
        if (!state.settingsOpen) {
            Toolbar(followViewpoints = setOf(ViewPoint.Front)) {
                Row(
                    modifier = Modifier.glassCardSurface(SpatialGlass.Floating, SpatialTokens.PillRadius)
                        .padding(horizontal = 8.dp),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(4.dp),
                ) {
                    SpatialSecondaryIconButton(onClick = { toolsOpen = !toolsOpen }, modifier = Modifier.spatialIconTarget()) {
                        SpatialLeadingIcon(R.drawable.ic_spacepro_settings, stringResource(R.string.spacepro_workspace_tools))
                    }
                    if (toolsOpen) {
                        val session = state.sessions.firstOrNull { it.key == location.session }
                        val machine = state.machines.firstOrNull { it.id == location.machine && it.online }
                        if (session != null) SpatialSecondaryIconButton(
                            onClick = { controller.popOutAgentWindow(context, session.key); toolsOpen = false },
                            modifier = Modifier.spatialIconTarget(),
                        ) { SpatialLeadingIcon(R.drawable.ic_spacepro_popout, stringResource(R.string.spacepro_popout_window)) }
                        if (machine != null) SpatialSecondaryIconButton(
                            onClick = { controller.openRemoteScreenWindow(context, machine); toolsOpen = false },
                            modifier = Modifier.spatialIconTarget(),
                        ) { SpatialLeadingIcon(R.drawable.ic_spacepro_screen, stringResource(R.string.spacepro_open_remote_screen)) }
                        SpatialSecondaryIconButton(
                            onClick = { PicoOsHooks.openVoiceOrbWindow(context); toolsOpen = false },
                            modifier = Modifier.spatialIconTarget(),
                        ) { SpatialLeadingIcon(R.drawable.ic_spacepro_voice, stringResource(R.string.spacepro_voice_orb_title)) }
                        Button(onClick = openSettings, modifier = Modifier.spatialHitTarget()) {
                            Text(stringResource(R.string.spacepro_settings_connection))
                        }
                    }
                }
            }
        }
    }
}

@Composable
internal fun WorkspaceRecovery(@StringRes message: Int, onConnect: () -> Unit, onRetry: (() -> Unit)? = null) {
    Box(Modifier.fillMaxSize().readingSurface(), contentAlignment = Alignment.Center) {
        Column(verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin)) {
            Text(stringResource(message), style = spatialSubtitleStyle())
            Row(horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapCozy)) {
                if (onRetry != null) Button(onClick = onRetry) { Text(stringResource(R.string.spacepro_retry)) }
                Button(onClick = onConnect) { Text(stringResource(R.string.spacepro_settings_connection)) }
            }
        }
    }
}

@SuppressLint("SetJavaScriptEnabled")
@Composable
private fun WorkspaceBrowser(
    origin: String,
    startPath: String,
    covered: Boolean,
    shortcut: WorkspaceShortcut?,
    onShortcutHandled: (WorkspaceShortcut) -> Unit,
    onView: (WebView?) -> Unit,
    onLocation: (String?) -> Unit,
    onConnect: () -> Unit,
    onRetry: () -> Unit,
    onWindow: (WorkspaceLocation) -> Unit,
) {
    val openWindow by rememberUpdatedState(onWindow)
    val updateLocation by rememberUpdatedState(onLocation)
    var failed by remember { mutableStateOf(false) }
    var web by remember { mutableStateOf<WebView?>(null) }
    DisposableEffect(web) {
        val current = web
        val lifecycle = LaunchActivity.workspaceHost()?.lifecycle
        // OS6 keeps the spatial window "visible" to Chromium. Let the official editor save on real app backgrounding.
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_PAUSE) current?.notifyWorkspacePause(origin)
        }
        lifecycle?.addObserver(observer)
        onDispose { lifecycle?.removeObserver(observer) }
    }
    LaunchedEffect(web, shortcut) {
        val view = web ?: return@LaunchedEffect
        if (shortcut != null) {
            val destination = origin + shortcut.path
            if (view.url != destination) view.loadUrl(destination)
            onShortcutHandled(shortcut)
        }
    }
    Box(Modifier.fillMaxSize()) {
        AndroidView(
            modifier = Modifier.fillMaxSize(),
            factory = { context ->
                SpatialVisibleWebView(context).apply {
                    setBackgroundColor(android.graphics.Color.WHITE)
                    settings.apply {
                        javaScriptEnabled = true
                        domStorageEnabled = true
                        allowFileAccess = false
                        allowContentAccess = false
                        mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
                        userAgentString += " PersonaSpacePro/1"
                    }
                    CookieManager.getInstance().setAcceptThirdPartyCookies(this, false)
                    val trusted: (String) -> Boolean = { HubScreenPage.isSameHubOrigin(it, origin) }
                    val media = WorkspaceWebMedia(this, isTrustedPage = trusted, origin = origin)
                    webChromeClient = media
                    webViewClient = object : WebViewClient() {
                        override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
                            val url = request.url.toString()
                            val userNavigation = request.isForMainFrame && request.method == "GET" && request.hasGesture() && view.url?.let(trusted) == true
                            if (!trusted(url)) {
                                if (userNavigation && WorkspaceLocation.externalLink(url)) {
                                    val intent = Intent(Intent.ACTION_VIEW, request.url).addCategory(Intent.CATEGORY_BROWSABLE)
                                        .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
                                    try {
                                        context.startActivity(intent)
                                    } catch (_: ActivityNotFoundException) {
                                        Toast.makeText(context, R.string.spacepro_workspace_link_unavailable, Toast.LENGTH_SHORT).show()
                                    } catch (_: SecurityException) {
                                        Toast.makeText(context, R.string.spacepro_workspace_link_unavailable, Toast.LENGTH_SHORT).show()
                                    }
                                }
                                return true
                            }
                            if (request.url.encodedPath == "/_spacepro/window") {
                                if (userNavigation) WorkspaceLocation.windowAction(url, origin)?.let(openWindow)
                                return true
                            }
                            return request.isForMainFrame && WorkspaceLocation.resumableRoute(url, origin) == null
                        }

                        override fun onPageStarted(view: WebView, url: String?, favicon: Bitmap?) {
                            media.invalidateDocument()
                            failed = false
                        }

                        override fun doUpdateVisitedHistory(view: WebView, url: String?, isReload: Boolean) {
                            media.onLocationChanged(url)
                            updateLocation(url)
                        }
                        override fun onPageFinished(view: WebView, url: String?) { updateLocation(url) }
                        override fun onReceivedError(view: WebView, request: WebResourceRequest, error: WebResourceError) {
                            if (request.isForMainFrame) failed = true
                        }
                        override fun onReceivedHttpError(view: WebView, request: WebResourceRequest, response: WebResourceResponse) {
                            if (request.isForMainFrame && response.statusCode >= 400) failed = true
                        }
                    }
                    web = this
                    onView(this)
                    if (shortcut == null) loadUrl(origin + startPath)
                }
            },
            update = { view ->
                val visibility = if (covered) View.INVISIBLE else View.VISIBLE
                if (view.visibility != visibility) {
                    if (covered) {
                        view.notifyWorkspacePause(origin)
                        view.clearFocus()
                    }
                    view.visibility = visibility
                    view.importantForAccessibility = if (covered) View.IMPORTANT_FOR_ACCESSIBILITY_NO_HIDE_DESCENDANTS else View.IMPORTANT_FOR_ACCESSIBILITY_AUTO
                }
            },
            onRelease = { view ->
                (view.webChromeClient as? WorkspaceWebMedia)?.invalidateDocument()
                web = null
                onView(null)
                view.stopLoading()
                view.onPause()
                view.webChromeClient = null
                view.destroy()
            },
        )
        if (failed) WorkspaceRecovery(R.string.spacepro_workspace_unavailable, onConnect, onRetry)
    }
}

private fun WebView.notifyWorkspacePause(origin: String) {
    if (HubScreenPage.isSameHubOrigin(url, origin)) {
        evaluateJavascript("window.dispatchEvent(new Event('pagehide'))", null)
    }
}
