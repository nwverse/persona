package persona.spacepro.ui

import android.annotation.SuppressLint
import android.content.Context
import android.graphics.Color as AndroidColor
import android.net.http.SslError
import android.view.View
import android.view.ViewGroup
import android.webkit.SslErrorHandler
import android.webkit.WebChromeClient
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.annotation.DrawableRes
import androidx.annotation.StringRes
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.res.painterResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.compose.ui.viewinterop.AndroidView
import com.pico.spatial.ui.design.Button
import com.pico.spatial.ui.design.ButtonDefaults
import com.pico.spatial.ui.design.Icon
import com.pico.spatial.ui.design.IconButton
import com.pico.spatial.ui.design.LinearProgressIndicator
import com.pico.spatial.ui.design.PicoTheme
import com.pico.spatial.ui.design.Text
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import persona.spacepro.R
import persona.spacepro.remote.RfbProtocol
import persona.spacepro.state.HubWebAccess
import persona.spacepro.state.HubWebDestination
import persona.spacepro.state.SpatialAppController
import persona.spacepro.state.SpatialUiState
import persona.spacepro.state.TokenUsageSummary

private enum class HubWebPinState {
    Checking,
    Verified,
    Failed,
}

@StringRes
fun hubWebDestinationTitleRes(destination: HubWebDestination): Int = when (destination) {
    HubWebDestination.Inbox -> R.string.spacepro_nav_inbox
    HubWebDestination.Todos -> R.string.spacepro_nav_todos
    HubWebDestination.Knowledge -> R.string.spacepro_nav_knowledge
    HubWebDestination.TokenUsage -> R.string.spacepro_nav_usage
    HubWebDestination.Machines -> R.string.spacepro_nav_machines_files
    HubWebDestination.Extensions -> R.string.spacepro_nav_extensions
    HubWebDestination.Settings -> R.string.spacepro_nav_full_settings
}

@DrawableRes
fun hubWebDestinationIconRes(destination: HubWebDestination): Int = when (destination) {
    HubWebDestination.Inbox -> R.drawable.ic_spacepro_inbox
    HubWebDestination.Todos -> R.drawable.ic_spacepro_todos
    HubWebDestination.Knowledge -> R.drawable.ic_spacepro_knowledge
    HubWebDestination.TokenUsage -> R.drawable.ic_spacepro_usage
    HubWebDestination.Machines -> R.drawable.ic_spacepro_folder
    HubWebDestination.Extensions -> R.drawable.ic_spacepro_extensions
    HubWebDestination.Settings -> R.drawable.ic_spacepro_settings
}

/**
 * Seamless authenticated Full-Parity Embedded Hub View for long-tail main-branch pages
 * (Inbox AI triage, Todos & Calendar, Knowledge Base, Token Usage Calendar, Machines/Files/Previews,
 * Extensions Market, and full Hub Settings).
 *
 * Security posture mirrors [RemoteScreenWindow]:
 * - Blocks public cleartext HTTP origins via [RfbProtocol.isAllowedHubScreenUrl].
 * - Verifies SPKI TLS fingerprint via [RfbProtocol.verifyPinnedHubTls] before loading `#token=`.
 * - Locks navigations to the paired hub origin via [RfbProtocol.isSameHubOrigin].
 * - Keeps bearer token strictly in the URL fragment (`#token=`), which Persona web consumes and strips immediately.
 */
@Composable
fun HubParityWebPane(
    destination: HubWebDestination,
    state: SpatialUiState,
    onOpenConnectionSettings: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val access = state.hubWebAccess
    if (access == null) {
        OfflineHubParityCard(
            onOpenConnectionSettings = onOpenConnectionSettings,
            modifier = modifier,
        )
        return
    }

    var reloadNonce by remember(destination) { mutableIntStateOf(0) }
    var loadProgress by remember(destination) { mutableIntStateOf(0) }
    var canGoBack by remember(destination) { mutableStateOf(false) }
    var webViewRef by remember { mutableStateOf<WebView?>(null) }

    Column(
        modifier = modifier
            .fillMaxSize()
            .padding(start = 20.dp, end = 20.dp, bottom = 20.dp),
        verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
    ) {
        if (destination == HubWebDestination.TokenUsage) {
            TokenUsageSummaryStrip(usage = state.hubParity.tokenUsage)
        }

        Row(
            modifier = Modifier
                .fillMaxWidth()
                .glassCardSurface(
                    fill = SpatialAccents.NeutralSurfaceSoft,
                    radius = SpatialTokens.ControlRadius,
                )
                .padding(horizontal = 12.dp, vertical = 6.dp),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            if (canGoBack) {
                IconButton(
                    onClick = { webViewRef?.goBack() },
                    modifier = Modifier.spatialCompactHitTarget(),
                ) {
                    Icon(
                        painter = painterResource(R.drawable.ic_spacepro_back),
                        contentDescription = stringResource(R.string.spacepro_web_back),
                        modifier = Modifier.size(20.dp),
                    )
                }
            }
            SpatialLeadingIcon(
                drawableRes = hubWebDestinationIconRes(destination),
                tint = PicoTheme.colorScheme.labelSecondary,
            )
            Text(
                text = stringResource(hubWebDestinationTitleRes(destination)),
                style = spatialSubtitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
                maxLines = 1,
                modifier = Modifier.weight(1f),
            )
            PulsingStatusDot(
                color = SpatialAccents.WorkingGreen,
                pulsing = loadProgress in 1..99,
                size = 8.dp,
            )
            IconButton(
                onClick = { reloadNonce++ },
                modifier = Modifier.spatialCompactHitTarget(),
            ) {
                Icon(
                    painter = painterResource(R.drawable.ic_spacepro_refresh),
                    contentDescription = stringResource(R.string.spacepro_web_reload),
                    modifier = Modifier.size(20.dp),
                )
            }
        }

        AnimatedVisibility(
            visible = loadProgress in 1..99,
            enter = fadeIn(),
            exit = fadeOut(),
        ) {
            LinearProgressIndicator(
                progress = { loadProgress / 100f },
                modifier = Modifier
                    .fillMaxWidth()
                    .height(3.dp)
                    .clip(RoundedCornerShape(SpatialTokens.PillRadius)),
            )
        }

        Box(
            modifier = Modifier
                .weight(1f)
                .fillMaxWidth()
                .glassCardSurface(
                    fill = SpatialAccents.NeutralSurfaceSoft,
                    border = SpatialAccents.GlassBorderElevated,
                    radius = SpatialTokens.CardRadius,
                ),
        ) {
            VerifiedHubParityWebView(
                access = access,
                routePath = destination.routePath,
                reloadNonce = reloadNonce,
                onProgressChanged = { loadProgress = it },
                onNavigationStateChanged = { webView, back ->
                    webViewRef = webView
                    canGoBack = back
                },
                modifier = Modifier.fillMaxSize(),
            )
        }
    }
}

@Composable
private fun TokenUsageSummaryStrip(usage: TokenUsageSummary) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .glassCardSurface(fill = SpatialAccents.NeutralSurface, radius = SpatialTokens.CardRadius)
            .padding(horizontal = 20.dp, vertical = 14.dp),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(24.dp),
    ) {
        UsageMetricPill(
            label = stringResource(R.string.spacepro_web_token_today),
            value = formatCompactTokens(usage.todayTokens),
            accent = SpatialAccents.WorkingGreen,
        )
        UsageMetricPill(
            label = stringResource(R.string.spacepro_web_token_7d),
            value = formatCompactTokens(usage.last7DaysTokens),
            accent = SpatialAccents.UnreadBlue,
        )
        UsageMetricPill(
            label = stringResource(R.string.spacepro_web_token_30d),
            value = formatCompactTokens(usage.last30DaysTokens),
            accent = SpatialAccents.OrbIndigo,
        )
        Spacer(modifier = Modifier.weight(1f))
        if (usage.recentDays.isNotEmpty()) {
            val bars = usage.recentDays.takeLast(14)
            val maxTokens = (bars.maxOfOrNull { it.total } ?: 1L).coerceAtLeast(1L)
            Row(
                modifier = Modifier.height(38.dp),
                verticalAlignment = Alignment.Bottom,
                horizontalArrangement = Arrangement.spacedBy(5.dp),
            ) {
                bars.forEach { day ->
                    val total = day.total
                    val frac = (total.toFloat() / maxTokens.toFloat()).coerceIn(0.14f, 1f)
                    Box(
                        modifier = Modifier
                            .width(8.dp)
                            .fillMaxHeight(frac)
                            .clip(RoundedCornerShape(4.dp))
                            .background(
                                if (total > 0L) SpatialAccents.WorkingGreen.copy(alpha = 0.45f + 0.55f * frac)
                                else SpatialAccents.NeutralSurface,
                            ),
                    )
                }
            }
        }
    }
}

@Composable
private fun UsageMetricPill(
    label: String,
    value: String,
    accent: androidx.compose.ui.graphics.Color,
) {
    Column(verticalArrangement = Arrangement.spacedBy(2.dp)) {
        Text(
            text = label,
            style = spatialMetaStyle(),
            color = PicoTheme.colorScheme.labelTertiary,
            maxLines = 1,
        )
        Text(
            text = value,
            style = spatialTitleStyle(),
            color = accent,
            maxLines = 1,
        )
    }
}

@Composable
private fun OfflineHubParityCard(
    onOpenConnectionSettings: () -> Unit,
    modifier: Modifier = Modifier,
) {
    Box(
        modifier = modifier.fillMaxSize().padding(32.dp),
        contentAlignment = Alignment.Center,
    ) {
        Column(
            modifier = Modifier
                .widthIn(max = 520.dp)
                .glassCardSurface(radius = SpatialTokens.WindowRadius)
                .padding(32.dp),
            verticalArrangement = Arrangement.spacedBy(SpatialTokens.GapMin),
        ) {
            Text(
                text = stringResource(R.string.spacepro_web_offline_title),
                style = spatialTitleStyle(),
                color = PicoTheme.colorScheme.labelPrimary,
            )
            Text(
                text = stringResource(R.string.spacepro_web_offline_desc),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
            Button(
                onClick = onOpenConnectionSettings,
                size = ButtonDefaults.Regular,
                modifier = Modifier.spatialHitTarget(),
                colors = ButtonDefaults.buttonColors(
                    containerColor = PicoTheme.colorScheme.fillPrimary,
                    contentColor = PicoTheme.colorScheme.labelPrimaryLight,
                ),
            ) {
                Text(
                    text = stringResource(R.string.spacepro_settings_connection),
                    style = spatialBodyStyle(),
                    maxLines = 1,
                )
            }
        }
    }
}

@SuppressLint("SetJavaScriptEnabled")
@Composable
private fun VerifiedHubParityWebView(
    access: HubWebAccess,
    routePath: String,
    reloadNonce: Int,
    onProgressChanged: (Int) -> Unit,
    onNavigationStateChanged: (WebView, Boolean) -> Unit,
    modifier: Modifier = Modifier,
) {
    val hubUrl = access.hubUrl
    val allowedUrl = RfbProtocol.isAllowedHubScreenUrl(hubUrl)
    val expectedPin = access.hubFingerprint?.takeIf(String::isNotBlank)
    val pinForPreflight = if (
        allowedUrl &&
        !access.systemTrusted &&
        hubUrl.startsWith("https://", ignoreCase = true)
    ) {
        expectedPin
    } else {
        null
    }

    var pinState by remember(hubUrl, pinForPreflight, allowedUrl, reloadNonce) {
        mutableStateOf(
            when {
                !allowedUrl -> HubWebPinState.Failed
                pinForPreflight != null -> HubWebPinState.Checking
                else -> HubWebPinState.Verified
            },
        )
    }

    LaunchedEffect(hubUrl, pinForPreflight, allowedUrl, reloadNonce) {
        if (!allowedUrl) {
            pinState = HubWebPinState.Failed
            return@LaunchedEffect
        }
        if (pinForPreflight == null) {
            pinState = HubWebPinState.Verified
            return@LaunchedEffect
        }
        pinState = HubWebPinState.Checking
        val ok = withContext(Dispatchers.IO) {
            RfbProtocol.verifyPinnedHubTls(hubUrl, pinForPreflight)
        }
        pinState = if (ok) HubWebPinState.Verified else HubWebPinState.Failed
    }

    when (pinState) {
        HubWebPinState.Checking -> Box(
            modifier = modifier.fillMaxSize().padding(24.dp),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = stringResource(R.string.spacepro_web_loading),
                style = spatialBodyStyle(),
                color = PicoTheme.colorScheme.labelSecondary,
            )
        }

        HubWebPinState.Failed -> Box(
            modifier = modifier
                .fillMaxSize()
                .background(SpatialAccents.DangerContainer)
                .padding(24.dp),
            contentAlignment = Alignment.Center,
        ) {
            Text(
                text = stringResource(R.string.spacepro_remote_screen_pin_failed),
                style = spatialBodyStyle(),
                color = SpatialAccents.DangerRed,
            )
        }

        HubWebPinState.Verified -> {
            val targetUrl = remember(access, routePath) {
                SpatialAppController.buildAuthenticatedWebUrl(access, routePath)
            }
            if (targetUrl == null) {
                Box(
                    modifier = modifier
                        .fillMaxSize()
                        .background(SpatialAccents.DangerContainer)
                        .padding(24.dp),
                    contentAlignment = Alignment.Center,
                ) {
                    Text(
                        text = stringResource(R.string.spacepro_remote_screen_pin_failed),
                        style = spatialBodyStyle(),
                        color = SpatialAccents.DangerRed,
                    )
                }
                return
            }
            val loadKey = "$targetUrl::$reloadNonce"
            AndroidView(
                modifier = modifier.clip(RoundedCornerShape(SpatialTokens.CardRadius)),
                factory = { context ->
                    SpatialVisibleWebView(context).apply {
                        setBackgroundColor(AndroidColor.parseColor("#0F1522"))
                        settings.javaScriptEnabled = true
                        settings.domStorageEnabled = true
                        settings.mediaPlaybackRequiresUserGesture = false
                        webChromeClient = object : WebChromeClient() {
                            override fun onProgressChanged(view: WebView?, newProgress: Int) {
                                onProgressChanged(newProgress)
                            }
                        }
                        webViewClient = createHubParityWebViewClient(
                            allowedHubUrl = hubUrl,
                            hubFingerprint = expectedPin,
                            onNavigationUpdated = { view ->
                                onNavigationStateChanged(view, view.canGoBack())
                            },
                        )
                        tag = loadKey
                        loadUrl(targetUrl)
                        onResume()
                        resumeTimers()
                    }
                },
                update = { webView ->
                    webView.onResume()
                    webView.webViewClient = createHubParityWebViewClient(
                        allowedHubUrl = hubUrl,
                        hubFingerprint = expectedPin,
                        onNavigationUpdated = { view ->
                            onNavigationStateChanged(view, view.canGoBack())
                        },
                    )
                    if (webView.tag != loadKey) {
                        webView.tag = loadKey
                        webView.loadUrl(targetUrl)
                    }
                },
                onRelease = { webView ->
                    webView.onPause()
                    webView.stopLoading()
                    webView.loadUrl("about:blank")
                    webView.destroy()
                },
            )
        }
    }
}

/**
 * PICO OS 6 `SpatialLaunchActivity` keeps the host `DecorView` at `View.INVISIBLE`, causing stock
 * Android `WebView` (`AwContents`) to stay `document.visibilityState == "hidden"` at 0 FPS.
 * Reporting `View.VISIBLE` and enforcing hardware-accelerated layers keeps embedded Hub views
 * and Remote Screen streams rendering smoothly inside spatial windows.
 */
internal class SpatialVisibleWebView(context: Context) : WebView(context) {
    init {
        try {
            enableSlowWholeDocumentDraw()
        } catch (_: Throwable) {
            // Best-effort for Chromium draw outside standard DecorView visibility.
        }
        layoutParams = ViewGroup.LayoutParams(
            ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.MATCH_PARENT,
        )
        setLayerType(View.LAYER_TYPE_HARDWARE, null)
    }

    override fun getWindowVisibility(): Int = View.VISIBLE

    override fun isShown(): Boolean = visibility == View.VISIBLE

    override fun onWindowVisibilityChanged(visibility: Int) {
        super.onWindowVisibilityChanged(View.VISIBLE)
        ensureSpatialVisible()
    }

    override fun dispatchWindowVisibilityChanged(visibility: Int) {
        super.dispatchWindowVisibilityChanged(View.VISIBLE)
    }

    override fun onVisibilityChanged(changedView: View, visibility: Int) {
        super.onVisibilityChanged(changedView, View.VISIBLE)
        ensureSpatialVisible()
    }

    override fun onVisibilityAggregated(isVisible: Boolean) {
        super.onVisibilityAggregated(true)
        ensureSpatialVisible()
    }

    override fun onAttachedToWindow() {
        super.onAttachedToWindow()
        ensureSpatialVisible()
    }

    override fun onSizeChanged(w: Int, h: Int, oldw: Int, oldh: Int) {
        super.onSizeChanged(w, h, oldw, oldh)
        if (w > 0 && h > 0) {
            ensureSpatialVisible()
        }
    }

    private fun ensureSpatialVisible() {
        onResume()
        resumeTimers()
        invalidate()
    }
}

private fun createHubParityWebViewClient(
    allowedHubUrl: String,
    hubFingerprint: String?,
    onNavigationUpdated: (WebView) -> Unit,
): WebViewClient = object : WebViewClient() {
    override fun shouldOverrideUrlLoading(view: WebView, request: WebResourceRequest): Boolean {
        val targetUrl = request.url?.toString()
        // Strictly restrict navigations to the paired hub origin so credentials never leave the hub.
        return !RfbProtocol.isSameHubOrigin(targetUrl, allowedHubUrl)
    }

    override fun onPageFinished(view: WebView, url: String?) {
        super.onPageFinished(view, url)
        injectSpatialGlassTheme(view)
        onNavigationUpdated(view)
    }

    override fun onReceivedSslError(view: WebView, handler: SslErrorHandler, error: SslError) {
        val cert = error.certificate?.x509Certificate
        val pinned = cert != null && RfbProtocol.matchesSpkiFingerprint(cert.publicKey.encoded, hubFingerprint)
        if (pinned) {
            handler.proceed()
        } else {
            handler.cancel()
        }
    }
}

/**
 * Injects calm Cloud Crystal glass styling into the embedded Persona Hub web UI:
 * - Translucent root surfaces so PICO OS 6 glass shines softly through.
 * - Dark color scheme for comfortable micro-OLED contrast.
 * - Hides the duplicate desktop sidebar shell when embedded inside Space Pro's native rail.
 */
private fun injectSpatialGlassTheme(webView: WebView) {
    val js = """
        (function() {
          try {
            if (!localStorage.getItem('persona.theme')) {
              localStorage.setItem('persona.theme', 'dark');
              document.documentElement.classList.add('dark');
            }
            var id = 'persona-spacepro-glass-css';
            var style = document.getElementById(id);
            if (!style) {
              style = document.createElement('style');
              style.id = id;
              document.head.appendChild(style);
            }
            style.textContent = [
              ':root { color-scheme: dark; }',
              'html, body, #root { width: 100%; height: 100%; min-height: 100vh; min-height: 100dvh; background-color: #0F1522 !important; color: #F1F5F9; }',
              '.bg-canvas { background-color: rgba(15, 21, 34, 0.92) !important; }',
              '.bg-surface, .bg-inset { background-color: rgba(255, 255, 255, 0.06) !important; backdrop-filter: blur(18px); }',
              'button, a, [role="button"] { min-height: 44px; }',
              '::-webkit-scrollbar { width: 6px; height: 6px; }',
              '::-webkit-scrollbar-thumb { background: rgba(255,255,255,0.18); border-radius: 999px; }'
            ].join('\n');
          } catch (e) {}
        })();
    """.trimIndent()
    webView.evaluateJavascript(js, null)
}
