package persona.platform.shortcuts

import android.content.Context
import androidx.annotation.StringRes
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.glance.ColorFilter
import androidx.glance.GlanceId
import androidx.glance.GlanceModifier
import androidx.glance.Image
import androidx.glance.ImageProvider
import androidx.glance.LocalSize
import androidx.glance.action.ActionParameters
import androidx.glance.action.clickable
import androidx.glance.appwidget.GlanceAppWidget
import androidx.glance.appwidget.GlanceAppWidgetReceiver
import androidx.glance.appwidget.SizeMode
import androidx.glance.appwidget.action.ActionCallback
import androidx.glance.appwidget.action.actionRunCallback
import androidx.glance.appwidget.appWidgetBackground
import androidx.glance.appwidget.cornerRadius
import androidx.glance.appwidget.provideContent
import androidx.glance.appwidget.updateAll
import androidx.glance.background
import androidx.glance.layout.Alignment
import androidx.glance.layout.Box
import androidx.glance.layout.Column
import androidx.glance.layout.Row
import androidx.glance.layout.Spacer
import androidx.glance.layout.fillMaxSize
import androidx.glance.layout.height
import androidx.glance.layout.padding
import androidx.glance.layout.size
import androidx.glance.layout.width
import androidx.glance.text.Text
import androidx.glance.text.TextAlign
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import persona.core.contracts.api.SafePauseController
import persona.core.contracts.api.SafePauseStatus
import persona.core.designsystem.Tokens

internal enum class SafePauseWidgetAction {
    Pause,
    ResumeAndOpenSettings,
}

internal enum class SafePauseWidgetVisualState {
    Normal,
    Paused,
    Off,
}

internal enum class SafePauseWidgetLayoutMode {
    Compact1x1,
    Wide2x1,
}

internal data class SafePauseWidgetPresentation(
    val visualState: SafePauseWidgetVisualState,
    @param:StringRes val titleRes: Int,
    @param:StringRes val subtitleRes: Int,
    val highlighted: Boolean,
    val action: SafePauseWidgetAction,
)

/**
 * Pure state mapping for [SafePauseWidget], sharing the exact same compliance semantics as
 * [SafePauseTileService]:
 * - Any Persona accessibility service enabled -> Normal ("Safe Pause") -> Pause.
 * - Both services disabled & paused == true -> Paused highlighted ("Safe Paused" / "Tap to restore") -> Resume + Settings.
 * - Both services disabled & paused == false -> Off ("Safe Pause" / "Tap to enable") -> Resume + Settings.
 */
internal fun resolveSafePauseWidgetPresentation(status: SafePauseStatus): SafePauseWidgetPresentation = when {
    status.anyAccessibilityEnabled -> SafePauseWidgetPresentation(
        visualState = SafePauseWidgetVisualState.Normal,
        titleRes = R.string.shortcuts_safe_pause_widget_label,
        subtitleRes = R.string.shortcuts_safe_pause_widget_subtitle_normal,
        highlighted = false,
        action = SafePauseWidgetAction.Pause,
    )
    status.paused -> SafePauseWidgetPresentation(
        visualState = SafePauseWidgetVisualState.Paused,
        titleRes = R.string.shortcuts_safe_pause_widget_paused_title,
        subtitleRes = R.string.shortcuts_safe_pause_widget_paused_subtitle,
        highlighted = true,
        action = SafePauseWidgetAction.ResumeAndOpenSettings,
    )
    else -> SafePauseWidgetPresentation(
        visualState = SafePauseWidgetVisualState.Off,
        titleRes = R.string.shortcuts_safe_pause_widget_label,
        subtitleRes = R.string.shortcuts_safe_pause_widget_off_subtitle,
        highlighted = false,
        action = SafePauseWidgetAction.ResumeAndOpenSettings,
    )
}

internal fun resolveSafePauseWidgetLayoutMode(widthDp: Float, heightDp: Float): SafePauseWidgetLayoutMode =
    if (widthDp >= SAFE_PAUSE_WIDE_MIN_WIDTH_DP && widthDp > heightDp * 1.15f) {
        SafePauseWidgetLayoutMode.Wide2x1
    } else {
        SafePauseWidgetLayoutMode.Compact1x1
    }

private const val SAFE_PAUSE_WIDE_MIN_WIDTH_DP = 104f

/**
 * Compact Banking Safe Pause home-screen widget (1x1 / 2x1).
 *
 * Designed to sit right beside banking apps or inside the same home-screen folder:
 * - Normal state: shield icon + "Safe Pause"; tap triggers [SafePauseController.pause].
 * - Paused state: clearly highlighted "Safe Paused / Tap to restore"; tap clears the pause flag
 *   and opens Android's standard `Settings.ACTION_ACCESSIBILITY_SETTINGS` without ever silently
 *   re-enabling accessibility or wireless debugging.
 */
class SafePauseWidget : GlanceAppWidget() {
    override val sizeMode: SizeMode = SizeMode.Exact

    override suspend fun provideGlance(context: Context, id: GlanceId) {
        val controller = SurfacesDependencies.of(context).safePause()
        controller.refresh()
        provideContent {
            val status by controller.status.collectAsState()
            val revision by WidgetLook.revision.collectAsState()
            val look = remember(revision) { WidgetLook.current(context) }
            val presentation = remember(status) { resolveSafePauseWidgetPresentation(status) }
            Content(context, look, presentation)
        }
    }

    @Composable
    private fun Content(
        context: Context,
        look: WidgetLook,
        presentation: SafePauseWidgetPresentation,
    ) {
        val size = LocalSize.current
        val layoutMode = resolveSafePauseWidgetLayoutMode(size.width.value, size.height.value)
        val title = context.getString(presentation.titleRes)
        val subtitle = context.getString(presentation.subtitleRes)
        val surfaceColor = if (presentation.highlighted) look.badge else look.card
        val badgeColor = if (presentation.highlighted) look.accent else look.badge
        val iconTint = if (presentation.highlighted) look.card else look.accent

        val container = GlanceModifier.fillMaxSize()
            .appWidgetBackground()
            .widgetCornerRadius()
            .background(surfaceColor)
            .padding(
                horizontal = if (layoutMode == SafePauseWidgetLayoutMode.Wide2x1) Tokens.Space.s else Tokens.Space.xs,
                vertical = Tokens.Space.xs,
            )
            .clickable(actionRunCallback<SafePauseWidgetActionCallback>())

        when (layoutMode) {
            SafePauseWidgetLayoutMode.Compact1x1 -> Column(
                modifier = container,
                verticalAlignment = Alignment.CenterVertically,
                horizontalAlignment = Alignment.CenterHorizontally,
            ) {
                ShieldBadge(
                    badgeColor = badgeColor,
                    iconTint = iconTint,
                    compact = true,
                    contentDescription = title,
                )
                Spacer(GlanceModifier.height(Tokens.Space.xxs))
                Text(
                    text = title,
                    style = look.micro.copy(textAlign = TextAlign.Center),
                    maxLines = if (presentation.highlighted) 1 else 2,
                )
                if (presentation.highlighted) {
                    Text(
                        text = subtitle,
                        style = look.micro.copy(textAlign = TextAlign.Center),
                        maxLines = 1,
                    )
                }
            }

            SafePauseWidgetLayoutMode.Wide2x1 -> Row(
                modifier = container,
                verticalAlignment = Alignment.CenterVertically,
            ) {
                ShieldBadge(
                    badgeColor = badgeColor,
                    iconTint = iconTint,
                    compact = false,
                    contentDescription = title,
                )
                Spacer(GlanceModifier.width(Tokens.Space.s))
                Column(GlanceModifier.defaultWeight()) {
                    Text(
                        text = title,
                        style = look.itemTitle,
                        maxLines = 1,
                    )
                    Spacer(GlanceModifier.height(Tokens.Space.xxs))
                    Text(
                        text = subtitle,
                        style = look.caption,
                        maxLines = 1,
                    )
                }
            }
        }
    }

    @Composable
    private fun ShieldBadge(
        badgeColor: androidx.glance.unit.ColorProvider,
        iconTint: androidx.glance.unit.ColorProvider,
        compact: Boolean,
        contentDescription: String,
    ) {
        val boxSize = if (compact) Tokens.Size.wellXS else Tokens.Size.slimBar
        val iconSize = if (compact) Tokens.Space.Standard.l else Tokens.Size.icon
        Box(
            modifier = GlanceModifier.size(boxSize)
                .cornerRadius(boxSize / 2)
                .background(badgeColor),
            contentAlignment = Alignment.Center,
        ) {
            Image(
                provider = ImageProvider(R.drawable.ic_tile_safe_pause),
                contentDescription = contentDescription,
                modifier = GlanceModifier.size(iconSize),
                colorFilter = ColorFilter.tint(iconTint),
            )
        }
    }

    companion object {
        private const val TAG = "SafePauseWidget"
        private val refreshScope = CoroutineScope(SupervisorJob() + Dispatchers.Default)

        /** Redraws every placed Safe Pause widget asynchronously (no-op when none is placed). */
        fun refreshAsync(context: Context) {
            val appContext = context.applicationContext ?: context
            refreshScope.launch {
                refreshData(appContext)
            }
        }

        /** Redraws placed Safe Pause widgets for state changes. */
        suspend fun refreshData(context: Context) {
            refreshDataInternal(context)
        }

        internal suspend fun refreshDataInternal(
            context: Context,
            hasPlaced: (Context) -> Boolean = { hasPlacedAppWidgets(it, SafePauseWidgetReceiver::class.java) },
            updateAll: suspend (Context) -> Unit = { SafePauseWidget().updateAll(it) },
        ) {
            if (!hasPlaced(context)) return
            val appContext = context.applicationContext ?: context
            runWidgetUpdateSafely(TAG) { updateAll(appContext) }
        }

        /** Invalidates appearance tokens and redraws placed Safe Pause widgets when theme/style changes. */
        suspend fun refreshAppearance(context: Context) {
            refreshAppearanceInternal(context)
        }

        internal suspend fun refreshAppearanceInternal(
            context: Context,
            hasPlaced: (Context) -> Boolean = { hasPlacedAppWidgets(it, SafePauseWidgetReceiver::class.java) },
            updateAll: suspend (Context) -> Unit = { SafePauseWidget().updateAll(it) },
        ) {
            WidgetLook.invalidate()
            if (!hasPlaced(context)) return
            val appContext = context.applicationContext ?: context
            runWidgetUpdateSafely(TAG) { updateAll(appContext) }
        }
    }
}

class SafePauseWidgetReceiver : GlanceAppWidgetReceiver() {
    override val glanceAppWidget: GlanceAppWidget = SafePauseWidget()
}

class SafePauseWidgetActionCallback : ActionCallback {
    override suspend fun onAction(
        context: Context,
        glanceId: GlanceId,
        parameters: ActionParameters,
    ) {
        val controller = SurfacesDependencies.of(context).safePause()
        handleSafePauseWidgetTap(
            controller = controller,
            refreshWidget = { SafePauseWidget.refreshData(context) },
            refreshTile = { SafePauseTileService.refresh(context) },
        )
    }
}

internal suspend fun handleSafePauseWidgetTap(
    controller: SafePauseController,
    refreshWidget: suspend () -> Unit,
    refreshTile: () -> Unit,
): SafePauseWidgetAction {
    val current = controller.refresh()
    val action = resolveSafePauseWidgetPresentation(current).action
    when (action) {
        SafePauseWidgetAction.Pause -> controller.pause()
        SafePauseWidgetAction.ResumeAndOpenSettings -> controller.resumeAndOpenAccessibilitySettings()
    }
    refreshTile()
    refreshWidget()
    return action
}
