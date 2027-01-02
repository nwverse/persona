package persona.android.ui

import android.app.Activity
import android.content.Context
import android.content.ContextWrapper
import android.graphics.Bitmap
import android.graphics.BitmapFactory
import android.graphics.Canvas
import android.graphics.Rect
import android.os.Build
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.view.PixelCopy
import android.view.View
import android.view.Window
import androidx.annotation.RequiresApi
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.statusBarsPadding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.runtime.withFrameNanos
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.drawWithContent
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.layer.GraphicsLayer
import androidx.compose.ui.graphics.rememberGraphicsLayer
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.semantics.clearAndSetSemantics
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.Density
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext
import kotlinx.coroutines.yield
import persona.core.designsystem.AppOverlayWindowRegistry
import persona.core.designsystem.AppStyle
import persona.core.designsystem.FeedbackNotice
import persona.core.designsystem.FeedbackStyle
import persona.core.designsystem.JToastHost
import persona.core.designsystem.LocalAppOverlayWindowRegistry
import persona.core.designsystem.LocalAppStyleStore
import persona.core.designsystem.LocalGlassSource
import persona.core.designsystem.PersonaScreenshotRepoLockup
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.PhoneScreenshotStatusBarLayout
import persona.core.designsystem.Tokens
import persona.core.designsystem.isScreenshotBannerSupported
import persona.core.designsystem.rememberToastState
import persona.feature.chat.BrandedScreenshotFile
import persona.feature.chat.ScreenshotBannerOverlay
import persona.feature.chat.ScreenshotOverlayState
import persona.feature.chat.media.MediaShare
import java.io.File
import java.io.FileOutputStream
import kotlin.coroutines.resume
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

/**
 * Abstraction over Android 14+ (`API 34+`) `Activity.ScreenCaptureCallback` for app-wide screenshot
 * watermarking (#53595). Inject a fake via [LocalAppScreenCaptureObserver] in tests.
 */
internal interface AppScreenCaptureObserver {
    fun register(onCapture: () -> Unit): AutoCloseable
}

/** Optional test override for app-wide screenshot detection. */
internal val LocalAppScreenCaptureObserver = compositionLocalOf<AppScreenCaptureObserver?> { null }

/** Snapshot of the visible application window(s) alongside the resolved top status-bar watermark slot. */
internal data class AppWindowCapture(
    val bitmap: Bitmap,
    val density: Float,
    val slot: PhoneScreenshotStatusBarLayout?,
    /** Optional override when the topmost window uses a fixed dark appearance (e.g. ImageViewer). */
    val darkOverride: Boolean? = null,
)

/** Abstraction for capturing the current visible window bitmap + status-bar layout (injectable in tests). */
internal fun interface AppWindowCapturer {
    suspend fun capture(): AppWindowCapture?
}

/** Optional test override for full-window screenshot capture. */
internal val LocalAppWindowCapturer = compositionLocalOf<AppWindowCapturer?> { null }

/** Rendered watermarked screenshot file ready for one-tap Share or Save. */
@Immutable
internal data class WatermarkedScreenshotFile(
    val file: File,
    val widthPx: Int,
    val heightPx: Int,
)

/**
 * Registers/unregisters `Activity.ScreenCaptureCallback` on Android 14+ (API 34+) using the normal
 * install-time permission `DETECT_SCREEN_CAPTURE` (no runtime prompt). Safely degrades to a no-op
 * on Android 13 and earlier.
 */
internal class ActivityAppScreenCaptureObserver(
    private val activity: Activity,
    private val sdkInt: Int = Build.VERSION.SDK_INT,
) : AppScreenCaptureObserver {
    override fun register(onCapture: () -> Unit): AutoCloseable {
        if (!isScreenshotBannerSupported(sdkInt) || Build.VERSION.SDK_INT < Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            return AutoCloseable {}
        }
        return registerApi34(activity, onCapture)
    }

    @RequiresApi(Build.VERSION_CODES.UPSIDE_DOWN_CAKE)
    private fun registerApi34(activity: Activity, onCapture: () -> Unit): AutoCloseable {
        val callback = Activity.ScreenCaptureCallback { onCapture() }
        val registered = try {
            activity.registerScreenCaptureCallback(activity.mainExecutor, callback)
            true
        } catch (_: SecurityException) {
            false
        } catch (_: IllegalStateException) {
            false
        } catch (_: UnsupportedOperationException) {
            false
        }
        if (!registered) return AutoCloseable {}
        return AutoCloseable {
            try {
                activity.unregisterScreenCaptureCallback(callback)
            } catch (_: IllegalStateException) {
                // Activity already finishing or callback already removed.
            } catch (_: IllegalArgumentException) {
                // Callback was not registered.
            }
        }
    }
}

/**
 * Captures the currently visible application screen — including full-screen Compose Dialogs
 * (`JFullScreen` viewers/search/full-text pages) and platform bottom sheets (`JSheet` /
 * `JSettingsSheet` / `JPageSizedSettingsSheet`) tracked in [overlayRegistry] — and resolves the
 * portrait status-bar watermark slot via [PhoneScreenshotStatusBarLayout.fromWindowInsets].
 */
internal class ActivityAppWindowCapturer(
    private val activity: Activity,
    private val overlayRegistry: AppOverlayWindowRegistry? = null,
) : AppWindowCapturer {
    override suspend fun capture(): AppWindowCapture? = withContext(Dispatchers.Main) {
        if (activity.isFinishing || activity.isDestroyed) return@withContext null
        val baseWindow = activity.window ?: return@withContext null
        val baseDecor = baseWindow.decorView
        val baseWidth = baseDecor.width
        val baseHeight = baseDecor.height
        if (baseWidth <= 0 || baseHeight <= 0) return@withContext null

        val density = activity.resources.displayMetrics.density.coerceAtLeast(1f)
        val activeOverlays = overlayRegistry?.activeEntries.orEmpty()
        val topOverlay = activeOverlays.lastOrNull()

        // If a non-fullscreen alert/dialog is open that cannot host the Share/Save overlay, skip
        // cleanly so we never capture an obscured window or trap the action bar behind an alert.
        if (topOverlay != null && !topOverlay.canHostOverlay) {
            return@withContext null
        }

        // Resolve status-bar slot from the topmost full-screen window if present, else the base Activity window.
        val topOverlayWindow = topOverlay?.windowProvider?.invoke()
        val slotWindow = if (topOverlay != null && topOverlay.fullScreen && topOverlayWindow != null) {
            topOverlayWindow
        } else {
            baseWindow
        }
        val slotDecor = slotWindow.decorView
        val slotWidth = slotDecor.width.takeIf { it > 0 } ?: baseWidth
        val slotHeight = slotDecor.height.takeIf { it > 0 } ?: baseHeight
        val slotInsets = slotDecor.rootWindowInsets ?: baseDecor.rootWindowInsets
        val slot = PhoneScreenshotStatusBarLayout.fromWindowInsets(
            windowWidthPx = slotWidth,
            windowHeightPx = slotHeight,
            density = density,
            windowInsets = slotInsets,
        ) ?: return@withContext null

        // If the topmost overlay is a full-screen dialog window (e.g. ImageViewer, ChatSearchScreen,
        // FullTextReader), capture it directly. Otherwise capture the base Activity window and
        // composite any open overlay windows (sheets/settings) on top at their screen offsets.
        if (topOverlay != null && topOverlay.fullScreen) {
            val dialogWindow = topOverlayWindow ?: return@withContext null
            val dialogDecor = dialogWindow.decorView
            if (dialogDecor.width <= 0 || dialogDecor.height <= 0) return@withContext null
            val dialogBmp = captureWindowBitmap(dialogWindow, dialogDecor, dialogDecor.width, dialogDecor.height)
                ?: return@withContext null
            return@withContext AppWindowCapture(
                bitmap = dialogBmp,
                density = density,
                slot = slot,
                darkOverride = topOverlay.dark,
            )
        }

        val composed = captureWindowBitmap(baseWindow, baseDecor, baseWidth, baseHeight)
            ?: return@withContext null
        if (activeOverlays.isNotEmpty()) {
            val baseLoc = IntArray(2)
            baseDecor.getLocationOnScreen(baseLoc)
            val canvas = Canvas(composed)
            for (overlay in activeOverlays) {
                val overlayWindow = overlay.windowProvider() ?: run {
                    if (!composed.isRecycled) composed.recycle()
                    return@withContext null
                }
                val overlayDecor = overlayWindow.decorView
                val ow = overlayDecor.width
                val oh = overlayDecor.height
                if (ow <= 0 || oh <= 0) {
                    if (!composed.isRecycled) composed.recycle()
                    return@withContext null
                }
                val overlayBmp = captureWindowBitmap(overlayWindow, overlayDecor, ow, oh) ?: run {
                    if (!composed.isRecycled) composed.recycle()
                    return@withContext null
                }
                try {
                    val overlayLoc = IntArray(2)
                    overlayDecor.getLocationOnScreen(overlayLoc)
                    val dx = (overlayLoc[0] - baseLoc[0]).toFloat()
                    val dy = (overlayLoc[1] - baseLoc[1]).toFloat()
                    canvas.drawBitmap(overlayBmp, dx, dy, null)
                } finally {
                    if (!overlayBmp.isRecycled) overlayBmp.recycle()
                }
            }
        }
        AppWindowCapture(
            bitmap = composed,
            density = density,
            slot = slot,
            darkOverride = topOverlay?.dark,
        )
    }

    private suspend fun captureWindowBitmap(
        window: Window,
        decor: View,
        width: Int,
        height: Int,
    ): Bitmap? {
        val target = try {
            Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        } catch (_: OutOfMemoryError) {
            return null
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            val copied = suspendCancellableCoroutine { cont ->
                val handler = Handler(Looper.getMainLooper())
                try {
                    PixelCopy.request(
                        window,
                        Rect(0, 0, width, height),
                        target,
                        { result ->
                            if (cont.isActive) cont.resume(result == PixelCopy.SUCCESS)
                        },
                        handler,
                    )
                } catch (_: Exception) {
                    if (cont.isActive) cont.resume(false)
                }
            }
            if (copied) return target
        }
        // Fallback when PixelCopy is unavailable (e.g., software surface or Robolectric).
        return try {
            val canvas = Canvas(target)
            decor.draw(canvas)
            target
        } catch (_: Exception) {
            if (!target.isRecycled) target.recycle()
            null
        }
    }
}

/**
 * Composites the captured single-line `GitHub mark + nwverse/persona` lockup into the centered
 * status-bar slot of a full-window screenshot without altering the page's own top bar, and saves
 * the PNG into `cache/shared/screenshot-watermark/` for the existing FileProvider.
 */
internal object AppScreenshotWatermarkRenderer {
    const val OUTPUT_DIR = "shared/screenshot-watermark"
    const val MAX_THUMBNAIL_SIDE_PX = 240
    private const val STALE_RUN_TTL_MS = 24L * 60 * 60 * 1000
    private const val MAX_RECENT_RUNS = 4

    fun outputFolder(context: Context): File = File(context.cacheDir, OUTPUT_DIR)

    /**
     * Composites [lockupBitmap] centered inside [slot] on a mutable copy of [windowBitmap],
     * writes the resulting PNG under [folder], and prunes stale runs.
     *
     * Does not recycle [windowBitmap] or [lockupBitmap] — the caller owns their lifecycles.
     */
    suspend fun writeWatermarkedScreenshot(
        windowBitmap: Bitmap,
        lockupBitmap: Bitmap,
        density: Float,
        slot: PhoneScreenshotStatusBarLayout,
        folder: File,
    ): WatermarkedScreenshotFile = withContext(Dispatchers.Default) {
        val widthPx = windowBitmap.width
        val heightPx = windowBitmap.height
        require(widthPx > 0 && heightPx > 0) { "Window bitmap must be non-empty" }
        val slotPx = slot.toPixelRect(density, widthPx, heightPx)
        require(slotPx.width > 0 && slotPx.height > 0) { "Resolved status-bar slot is empty" }

        val runFolder = File(folder, "run-${System.nanoTime()}")
        withContext(Dispatchers.IO) {
            folder.mkdirs()
            runFolder.mkdirs()
        }

        var composed: Bitmap? = null
        try {
            val mutable = windowBitmap.copy(Bitmap.Config.ARGB_8888, true)
                ?: error("Unable to copy captured window bitmap")
            composed = mutable
            val canvas = Canvas(mutable)
            val lockupW = lockupBitmap.width.coerceAtLeast(1)
            val lockupH = lockupBitmap.height.coerceAtLeast(1)
            // Keep aspect ratio and never overflow the computed safe status-bar slot.
            val scale = min(
                1f,
                min(slotPx.width.toFloat() / lockupW.toFloat(), slotPx.height.toFloat() / lockupH.toFloat()),
            )
            val drawW = (lockupW * scale).roundToInt().coerceAtLeast(1)
            val drawH = (lockupH * scale).roundToInt().coerceAtLeast(1)
            val dstLeft = slotPx.left + (slotPx.width - drawW) / 2
            val dstTop = slotPx.top + (slotPx.height - drawH) / 2
            val dstRect = Rect(dstLeft, dstTop, dstLeft + drawW, dstTop + drawH)
            canvas.drawBitmap(lockupBitmap, null, dstRect, null)

            val file = File(runFolder, "Persona-screenshot.png")
            withContext(Dispatchers.IO) {
                val tmp = File(runFolder, ".Persona-screenshot.png.tmp")
                FileOutputStream(tmp).use { stream ->
                    check(mutable.compress(Bitmap.CompressFormat.PNG, 100, stream)) { "PNG compression failed" }
                }
                if (file.exists()) file.delete()
                if (!tmp.renameTo(file)) {
                    tmp.copyTo(file, overwrite = true)
                    tmp.delete()
                }
                pruneStaleRuns(folder = folder, keep = runFolder)
            }
            WatermarkedScreenshotFile(file = file, widthPx = widthPx, heightPx = heightPx)
        } finally {
            composed?.let { if (!it.isRecycled) it.recycle() }
        }
    }

    internal fun pruneStaleRuns(
        folder: File,
        keep: File,
        nowMs: Long = System.currentTimeMillis(),
        ttlMs: Long = STALE_RUN_TTL_MS,
        maxRecentRuns: Int = MAX_RECENT_RUNS,
    ) {
        val entries = folder.listFiles()?.filter { it != keep } ?: return
        val sorted = entries.sortedByDescending { it.lastModified() }
        val keepOthers = (maxRecentRuns - 1).coerceAtLeast(0)
        sorted.forEachIndexed { index, entry ->
            val ageMs = nowMs - entry.lastModified()
            if (ageMs >= ttlMs || index >= keepOthers) {
                entry.deleteRecursively()
            }
        }
    }

    suspend fun decodeThumbnail(file: File, maxSidePx: Int = MAX_THUMBNAIL_SIDE_PX): Bitmap? = withContext(Dispatchers.IO) {
        if (!file.exists()) return@withContext null
        val bounds = BitmapFactory.Options().apply { inJustDecodeBounds = true }
        BitmapFactory.decodeFile(file.absolutePath, bounds)
        if (bounds.outWidth <= 0 || bounds.outHeight <= 0) return@withContext null
        val longest = max(bounds.outWidth, bounds.outHeight)
        var sample = 1
        while (longest / (sample * 2) >= maxSidePx) sample *= 2
        val opts = BitmapFactory.Options().apply {
            inSampleSize = sample
            inPreferredConfig = Bitmap.Config.RGB_565
        }
        BitmapFactory.decodeFile(file.absolutePath, opts)
    }
}

private data class WatermarkStageJob(
    val runId: Int,
    val capture: AppWindowCapture,
)

private sealed interface WatermarkOverlayState {
    data object Hidden : WatermarkOverlayState
    data object Preparing : WatermarkOverlayState
    data class Ready(val output: WatermarkedScreenshotFile, val thumbnail: ImageBitmap?) : WatermarkOverlayState
}

private const val WATERMARK_CAPTURE_DEBOUNCE_MS = 600L
private const val WATERMARK_OVERLAY_AUTO_DISMISS_MS = 12_000L

/**
 * App-root screenshot watermark host (#53595) covering every mobile page — including separate
 * platform Dialog/Sheet windows (`JFullScreen` image viewer, search, full-text reader, `JSheet` /
 * `JSettingsSheet`) via [LocalAppOverlayWindowRegistry].
 *
 * When Settings › Appearance › "Persona banner in screenshots" is enabled and the user takes a
 * system screenshot on a portrait phone window (with safe status-bar room), this captures the
 * topmost visible window(s) (leaving the page's original top bar untouched), composites the centered
 * single-line `GitHub mark + nwverse/persona` lockup into the top status-bar safe slot off the main
 * thread, and surfaces a lightweight dismissible Share / Save bar in that same topmost window.
 */
@Composable
internal fun AppScreenshotWatermarkHost(
    blocked: Boolean = false,
    onShareFiles: ((List<File>) -> Boolean)? = null,
    onSaveBytes: (suspend (ByteArray) -> Boolean)? = null,
) {
    val context = androidx.compose.ui.platform.LocalContext.current
    val resources = LocalResources.current
    val dark = PersonaTheme.darkTheme
    val style = PersonaTheme.style
    val scope = rememberCoroutineScope()
    val toast = rememberToastState()

    val styleStore = LocalAppStyleStore.current
    val enabled = styleStore?.screenshotBannerEnabled?.collectAsState()?.value == true
    val overlayRegistry = LocalAppOverlayWindowRegistry.current

    val injectedObserver = LocalAppScreenCaptureObserver.current
    val observer = remember(context, injectedObserver) {
        injectedObserver ?: context.findActivity()?.let(::ActivityAppScreenCaptureObserver)
    }
    val injectedCapturer = LocalAppWindowCapturer.current
    val capturer = remember(context, injectedCapturer, overlayRegistry) {
        injectedCapturer ?: context.findActivity()?.let { ActivityAppWindowCapturer(it, overlayRegistry) }
    }

    val lifecycleOwner = LocalLifecycleOwner.current
    var lifecycleStarted by remember(lifecycleOwner) {
        mutableStateOf(lifecycleOwner.lifecycle.currentState.isAtLeast(Lifecycle.State.STARTED))
    }
    DisposableEffect(lifecycleOwner) {
        val lifecycleObserver = LifecycleEventObserver { _, event ->
            when (event) {
                Lifecycle.Event.ON_START -> lifecycleStarted = true
                Lifecycle.Event.ON_STOP -> lifecycleStarted = false
                else -> Unit
            }
        }
        lifecycleOwner.lifecycle.addObserver(lifecycleObserver)
        onDispose { lifecycleOwner.lifecycle.removeObserver(lifecycleObserver) }
    }

    var pendingRunId by remember { mutableIntStateOf(0) }
    val nextRunId = remember { intArrayOf(0) }
    var stageJob by remember { mutableStateOf<WatermarkStageJob?>(null) }
    var stageLaidOutRun by remember { mutableIntStateOf(0) }
    var overlayState by remember { mutableStateOf<WatermarkOverlayState>(WatermarkOverlayState.Hidden) }
    var actionBusy by remember { mutableStateOf(false) }
    var saveJob by remember { mutableStateOf<Job?>(null) }
    val lastCaptureAt = remember { longArrayOf(-1L) }

    fun dismissOverlay() {
        pendingRunId = 0
        overlayState = WatermarkOverlayState.Hidden
        stageJob = null
    }

    DisposableEffect(Unit) {
        onDispose {
            saveJob?.cancel()
            saveJob = null
            overlayRegistry?.setOverlayFor(null, null)
            dismissOverlay()
        }
    }

    LaunchedEffect(enabled, blocked) {
        if (!enabled || blocked) dismissOverlay()
    }

    val shouldObserve = enabled && !blocked && lifecycleStarted
    val triggerCapture by rememberUpdatedState(newValue = {
        val now = SystemClock.elapsedRealtime()
        if (lastCaptureAt[0] < 0L || now - lastCaptureAt[0] >= WATERMARK_CAPTURE_DEBOUNCE_MS) {
            lastCaptureAt[0] = now
            nextRunId[0] += 1
            pendingRunId = nextRunId[0]
        }
    })

    DisposableEffect(observer, shouldObserve) {
        if (observer == null || !shouldObserve) {
            onDispose { }
        } else {
            val registration = observer.register { triggerCapture() }
            onDispose { registration.close() }
        }
    }

    // Capture the visible window bitmap only after any previously shown Share/Save overlay has been
    // recomposed and drawn off screen so a second screenshot within 12s never captures our own bar.
    LaunchedEffect(pendingRunId, enabled, blocked) {
        val runId = pendingRunId
        if (runId == 0 || !enabled || blocked) return@LaunchedEffect
        val activeCapturer = capturer ?: run {
            if (pendingRunId == runId) pendingRunId = 0
            return@LaunchedEffect
        }
        stageJob = null
        if (overlayState != WatermarkOverlayState.Hidden) {
            overlayState = WatermarkOverlayState.Hidden
            // Wait two vsync frames so Compose commits the hidden state and RenderThread draws the
            // clean frame without the previous floating bar before PixelCopy reads the surface.
            withFrameNanos { }
            withFrameNanos { }
        }
        try {
            val captured = activeCapturer.capture()
            val slot = captured?.slot
            if (captured == null || slot == null) {
                captured?.bitmap?.let { if (!it.isRecycled) it.recycle() }
                if (pendingRunId == runId) pendingRunId = 0
                overlayState = WatermarkOverlayState.Hidden
                return@LaunchedEffect
            }
            overlayState = WatermarkOverlayState.Preparing
            stageLaidOutRun = 0
            stageJob = WatermarkStageJob(runId = runId, capture = captured)
            if (pendingRunId == runId) pendingRunId = 0
        } catch (cancelled: CancellationException) {
            throw cancelled
        } catch (_: Exception) {
            if (pendingRunId == runId) pendingRunId = 0
            overlayState = WatermarkOverlayState.Hidden
            toast.show(
                FeedbackNotice(
                    resources.getString(persona.feature.chat.R.string.chat_screenshot_banner_render_failed),
                    style = FeedbackStyle.Error,
                ),
            )
        }
    }

    // Auto-dismiss once ready and idle so the floating bar never lingers indefinitely.
    LaunchedEffect(overlayState, actionBusy) {
        if (overlayState is WatermarkOverlayState.Ready && !actionBusy) {
            delay(WATERMARK_OVERLAY_AUTO_DISMISS_MS)
            dismissOverlay()
        }
    }

    // Recycle captured window bitmap once the stage unmounts on every exit path.
    DisposableEffect(stageJob) {
        val ownedStage = stageJob
        onDispose {
            ownedStage?.capture?.bitmap?.let { if (!it.isRecycled) it.recycle() }
        }
    }

    val activeStage = stageJob?.takeIf { enabled && !blocked }
    if (activeStage != null) {
        val activeSlot = activeStage.capture.slot
        if (activeSlot != null) {
            key(activeStage.runId) {
                val lockupLayer = rememberGraphicsLayer()
                StatusBarWatermarkStage(
                    slot = activeSlot,
                    density = activeStage.capture.density,
                    lockupLayer = lockupLayer,
                    dark = activeStage.capture.darkOverride ?: dark,
                    style = style,
                    onRecorded = {
                        if (stageLaidOutRun != activeStage.runId) stageLaidOutRun = activeStage.runId
                    },
                )
                LaunchedEffect(activeStage.runId, stageLaidOutRun, enabled, blocked) {
                    if (stageLaidOutRun != activeStage.runId || !enabled || blocked) return@LaunchedEffect
                    yield()
                    var lockupBitmap: Bitmap? = null
                    try {
                        lockupBitmap = withContext(Dispatchers.Main) {
                            lockupLayer.toImageBitmap().asAndroidBitmap()
                        }
                        val folder = AppScreenshotWatermarkRenderer.outputFolder(context)
                        val output = AppScreenshotWatermarkRenderer.writeWatermarkedScreenshot(
                            windowBitmap = activeStage.capture.bitmap,
                            lockupBitmap = lockupBitmap,
                            density = activeStage.capture.density,
                            slot = activeSlot,
                            folder = folder,
                        )
                        val thumbnail = AppScreenshotWatermarkRenderer.decodeThumbnail(output.file)?.asImageBitmap()
                        if (stageJob?.runId == activeStage.runId) stageJob = null
                        overlayState = WatermarkOverlayState.Ready(output = output, thumbnail = thumbnail)
                    } catch (cancelled: CancellationException) {
                        if (stageJob?.runId == activeStage.runId) stageJob = null
                        throw cancelled
                    } catch (_: Exception) {
                        if (stageJob?.runId == activeStage.runId) stageJob = null
                        overlayState = WatermarkOverlayState.Hidden
                        toast.show(
                            FeedbackNotice(
                                resources.getString(persona.feature.chat.R.string.chat_screenshot_banner_render_failed),
                                style = FeedbackStyle.Error,
                            ),
                        )
                    } finally {
                        lockupBitmap?.let { if (!it.isRecycled) it.recycle() }
                    }
                }
            }
        }
    }

    val state = overlayState
    val showBar = state != WatermarkOverlayState.Hidden || toast.current != null
    val topOverlayEntry = overlayRegistry?.topEntry?.takeIf { it.canHostOverlay }
    val applyStatusBarPadding = topOverlayEntry == null || topOverlayEntry.fullScreen
    val overlaySlotContent: @Composable () -> Unit = {
        Box(
            modifier = Modifier
                .fillMaxSize()
                .then(if (applyStatusBarPadding) Modifier.statusBarsPadding() else Modifier)
                .padding(horizontal = Tokens.Space.page, vertical = Tokens.Space.s),
        ) {
            Column(
                modifier = Modifier.align(Alignment.TopCenter),
                horizontalAlignment = Alignment.CenterHorizontally,
                verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                if (state != WatermarkOverlayState.Hidden) {
                    AppScreenshotWatermarkOverlay(
                        state = state,
                        busy = actionBusy,
                        onShare = { output ->
                            if (actionBusy) return@AppScreenshotWatermarkOverlay
                            val shared = onShareFiles?.invoke(listOf(output.file))
                                ?: MediaShare.shareImageFiles(context, listOf(output.file))
                            if (!shared) {
                                toast.show(
                                    FeedbackNotice(
                                        resources.getString(persona.feature.chat.R.string.chat_screenshot_banner_share_failed),
                                        style = FeedbackStyle.Error,
                                    ),
                                )
                            }
                        },
                        onSave = { output ->
                            if (actionBusy) return@AppScreenshotWatermarkOverlay
                            actionBusy = true
                            saveJob?.cancel()
                            saveJob = scope.launch {
                                try {
                                    val bytes = withContext(Dispatchers.IO) { output.file.readBytes() }
                                    val saved = onSaveBytes?.invoke(bytes) ?: MediaShare.saveImage(context, bytes)
                                    toast.show(
                                        if (saved) {
                                            FeedbackNotice(
                                                resources.getString(persona.feature.chat.R.string.chat_screenshot_banner_saved),
                                                style = FeedbackStyle.Success,
                                            )
                                        } else {
                                            FeedbackNotice(
                                                resources.getString(persona.feature.chat.R.string.chat_screenshot_banner_save_failed),
                                                style = FeedbackStyle.Error,
                                            )
                                        },
                                    )
                                } catch (cancelled: CancellationException) {
                                    throw cancelled
                                } catch (_: Exception) {
                                    toast.show(
                                        FeedbackNotice(
                                            resources.getString(persona.feature.chat.R.string.chat_screenshot_banner_save_failed),
                                            style = FeedbackStyle.Error,
                                        ),
                                    )
                                } finally {
                                    actionBusy = false
                                }
                            }
                        },
                        onDismiss = ::dismissOverlay,
                    )
                }
                JToastHost(toast)
            }
        }
    }

    // When a separate platform Dialog/Sheet window is open on top of the Activity window, host the
    // Share/Save overlay inside that topmost window so it stays visible and tappable; otherwise draw
    // it directly in the Activity root window.
    val currentOverlayContent by rememberUpdatedState(overlaySlotContent)
    DisposableEffect(overlayRegistry, topOverlayEntry, showBar) {
        if (overlayRegistry != null && topOverlayEntry != null && showBar) {
            overlayRegistry.setOverlayFor(topOverlayEntry) { currentOverlayContent() }
        } else {
            overlayRegistry?.setOverlayFor(null, null)
        }
        onDispose {
            overlayRegistry?.setOverlayFor(null, null)
        }
    }

    if (showBar && topOverlayEntry == null) {
        overlaySlotContent()
    }
}

/**
 * Hidden offscreen 1x1 px staging layout that records [PersonaScreenshotRepoLockup] into a
 * [GraphicsLayer] at the exact window density and status-bar slot width/height.
 */
@Composable
private fun StatusBarWatermarkStage(
    slot: PhoneScreenshotStatusBarLayout,
    density: Float,
    lockupLayer: GraphicsLayer,
    dark: Boolean,
    style: AppStyle,
    onRecorded: () -> Unit,
) {
    val maxWidthPx = (slot.rectDp.width * density).roundToInt().coerceAtLeast(1)
    val maxHeightPx = (slot.rectDp.height * density).roundToInt().coerceAtLeast(1)
    val recorded = remember(slot, density) { booleanArrayOf(false) }

    CompositionLocalProvider(
        LocalDensity provides Density(density = density, fontScale = 1f),
        LocalGlassSource provides null,
    ) {
        PersonaTheme(darkTheme = dark, reduceMotion = true, style = style) {
            Layout(
                modifier = Modifier
                    .testTag("app-screenshot-watermark-stage")
                    .clearAndSetSemantics {},
                content = {
                    Box(
                        modifier = Modifier.drawWithContent {
                            if (!recorded[0] && size.width >= 1f && size.height >= 1f) {
                                lockupLayer.record { this@drawWithContent.drawContent() }
                                recorded[0] = true
                                onRecorded()
                            }
                        },
                        contentAlignment = Alignment.Center,
                    ) {
                        PersonaScreenshotRepoLockup()
                    }
                },
            ) { measurables, _ ->
                val placeable = measurables.first().measure(
                    Constraints(
                        minWidth = 0,
                        maxWidth = maxWidthPx,
                        minHeight = 0,
                        maxHeight = maxHeightPx,
                    ),
                )
                layout(1, 1) {
                    placeable.place(0, 0)
                }
            }
        }
    }
}

/**
 * Lightweight, dismissible floating Share / Save bar shown at the top of the window after a system
 * screenshot is detected (clear of Android's bottom-left system screenshot preview and composers).
 * Reuses [ScreenshotBannerOverlay] from `:feature:chat`.
 */
@Composable
private fun AppScreenshotWatermarkOverlay(
    state: WatermarkOverlayState,
    busy: Boolean,
    onShare: (WatermarkedScreenshotFile) -> Unit,
    onSave: (WatermarkedScreenshotFile) -> Unit,
    onDismiss: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val mapped = when (state) {
        WatermarkOverlayState.Hidden -> ScreenshotOverlayState.Hidden
        WatermarkOverlayState.Preparing -> ScreenshotOverlayState.Preparing
        is WatermarkOverlayState.Ready -> ScreenshotOverlayState.Ready(
            output = BrandedScreenshotFile(state.output.file, state.output.widthPx, state.output.heightPx),
            thumbnail = state.thumbnail,
        )
    }
    ScreenshotBannerOverlay(
        state = mapped,
        busy = busy,
        onShare = { file -> onShare(WatermarkedScreenshotFile(file.file, file.widthPx, file.heightPx)) },
        onSave = { file -> onSave(WatermarkedScreenshotFile(file.file, file.widthPx, file.heightPx)) },
        onDismiss = onDismiss,
        modifier = modifier,
        overlayTag = "app-screenshot-watermark-overlay",
        shareTag = "app-screenshot-watermark-share",
        saveTag = "app-screenshot-watermark-save",
        dismissTag = "app-screenshot-watermark-dismiss",
    )
}

private tailrec fun Context.findActivity(): Activity? = when (this) {
    is Activity -> this
    is ContextWrapper -> baseContext.findActivity()
    else -> null
}
