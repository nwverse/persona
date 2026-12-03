package persona.spacepro.ui

import android.content.Context
import android.view.View
import android.view.ViewGroup
import android.webkit.WebView
import androidx.annotation.DrawableRes
import androidx.annotation.StringRes
import persona.spacepro.R
import persona.spacepro.state.HubWebDestination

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
