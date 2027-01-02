package persona.core.designsystem

import android.os.Build
import android.view.WindowInsets
import androidx.compose.runtime.Immutable
import kotlin.math.ceil
import kotlin.math.max
import kotlin.math.min
import kotlin.math.roundToInt

/**
 * Pure bounding rectangle in dp, keeping [PhoneScreenshotStatusBarLayout] independent of Android
 * framework `Rect` mutability in pure JVM unit tests.
 */
@Immutable
data class StatusBarRectDp(
    val left: Float,
    val top: Float,
    val right: Float,
    val bottom: Float,
) {
    val width: Float get() = (right - left).coerceAtLeast(0f)
    val height: Float get() = (bottom - top).coerceAtLeast(0f)
    val isEmpty: Boolean get() = width <= 0f || height <= 0f

    fun intersects(other: StatusBarRectDp): Boolean =
        !isEmpty && !other.isEmpty &&
            left < other.right && right > other.left &&
            top < other.bottom && bottom > other.top
}

/** Pure integer pixel bounding rectangle for compositing the status-bar watermark into a bitmap. */
@Immutable
data class StatusBarRectPx(
    val left: Int,
    val top: Int,
    val right: Int,
    val bottom: Int,
) {
    val width: Int get() = (right - left).coerceAtLeast(0)
    val height: Int get() = (bottom - top).coerceAtLeast(0)
    val centerX: Int get() = (left + right) / 2
    val centerY: Int get() = (top + bottom) / 2
}

/** Where the centered status-bar repository watermark sits inside the top safe band. */
enum class PhoneScreenshotStatusBarPlacement {
    /** Vertically centered inside the status-bar clock/battery row (no centered camera cutout). */
    InStatusBar,
    /** Centered in a safe band directly below a centered camera punch-hole/notch inside the top cutout inset. */
    BelowCenteredCutout,
}

/**
 * Pure geometry calculator for the Android phone top status-bar centered screenshot watermark
 * (`GitHub mark + nwverse/persona`, #53595; aligned with iOS `PhoneScreenshotStatusBarLayout`).
 *
 * Rules:
 * - Portrait phone windows only (`windowHeightDp > windowWidthDp`, not regular tablet/unfolded widths).
 * - Requires a visible status bar (`statusBarTopDp >= MIN_STATUS_BAR_TOP_DP`) and sufficient horizontal
 *   clearance from the left clock and right signal/Wi-Fi/battery indicators.
 * - Inspects every top [DisplayCutout] bounding rect:
 *   - Side cutouts (left/right punch-hole) push out that side's reserved clearance so the centered mark
 *     never overlaps the camera cutout or shifted clock/icons.
 *   - Centered cutouts (punch-hole or notch colliding with the centered status-bar slot) are never drawn
 *     over; if the top inset leaves room directly below the cutout (`cutout.bottom + CUTOUT_CLEARANCE_DP`
 *     through `effectiveTopBandDp`) the mark drops into that safe band ([PhoneScreenshotStatusBarPlacement.BelowCenteredCutout]);
 *     otherwise returns `null` (safely skipped).
 */
@Immutable
data class PhoneScreenshotStatusBarLayout(
    val rectDp: StatusBarRectDp,
    val placement: PhoneScreenshotStatusBarPlacement,
) {
    /** Converts [rectDp] into integer pixel coordinates clamped inside a `[0, widthPx] x [0, heightPx]` bitmap. */
    fun toPixelRect(density: Float, maxWidthPx: Int, maxHeightPx: Int): StatusBarRectPx {
        val left = (rectDp.left * density).roundToInt().coerceIn(0, maxWidthPx)
        val top = (rectDp.top * density).roundToInt().coerceIn(0, maxHeightPx)
        val right = (rectDp.right * density).roundToInt().coerceIn(left, maxWidthPx)
        val bottom = (rectDp.bottom * density).roundToInt().coerceIn(top, maxHeightPx)
        return StatusBarRectPx(left, top, right, bottom)
    }

    companion object {
        /** Minimum top status-bar height (dp) required to host the single-line watermark safely. */
        const val MIN_STATUS_BAR_TOP_DP: Float = 24f

        /** Regular-width lower bound (dp): tablets and unfolded foldables skip the phone status-bar slot. */
        const val REGULAR_MIN_WIDTH_DP: Float = 600f
        const val REGULAR_MIN_HEIGHT_DP: Float = 480f

        /** Vertical height (dp) of the single-line `GitHub mark + nwverse/persona` watermark slot. */
        const val SLOT_HEIGHT_DP: Float = 18f

        /** Minimum horizontal reserve (dp) from each window edge for the left clock and right system icons. */
        const val MIN_SIDE_RESERVE_DP: Float = 96f

        /** Proportional horizontal reserve on wider phones so clock/battery clusters keep breathing room. */
        const val SIDE_RESERVE_RATIO: Float = 0.25f

        /** Minimum centered horizontal width (dp) required to render `GitHub mark + nwverse/persona` untruncated. */
        const val MIN_CENTER_WIDTH_DP: Float = 128f

        /** Horizontal breathing room (dp) added around the measured lockup width when extra room exists. */
        const val HORIZONTAL_BREATHING_DP: Float = 8f

        /** Minimum gap (dp) kept between a display cutout bounding rect and the watermark slot. */
        const val CUTOUT_CLEARANCE_DP: Float = 4f

        /** Top edge clearance (dp) inside the status bar so the watermark never kisses the physical bezel. */
        const val TOP_EDGE_MARGIN_DP: Float = 2f

        /** Bottom clearance (dp) kept above the app's own top bar below the status-bar inset. */
        const val BOTTOM_EDGE_MARGIN_DP: Float = 2f

        /** Maximum vertical slack (dp) below a centered punch-hole inside the top status/cutout inset when using the below-cutout band. */
        const val MAX_BELOW_CUTOUT_DROP_DP: Float = 8f

        /**
         * Computes the centered status-bar slot in window dp coordinates, or `null` when the window
         * is landscape, regular/tablet, status bar is hidden/too short, horizontal room is too tight,
         * or a centered camera cutout leaves no unobstructed safe band.
         */
        fun slot(
            windowWidthDp: Float,
            windowHeightDp: Float,
            statusBarTopDp: Float,
            statusBarHidden: Boolean = false,
            cutoutTopDp: Float = 0f,
            cutoutRectsDp: List<StatusBarRectDp> = emptyList(),
            contentWidthDp: Float = MIN_CENTER_WIDTH_DP,
        ): PhoneScreenshotStatusBarLayout? {
            if (statusBarHidden) return null
            if (windowWidthDp <= 0f || windowHeightDp <= 0f) return null
            // Portrait phone only (matches iOS `windowBounds.height > windowBounds.width` and excludes tablets/unfolded foldables).
            if (windowHeightDp <= windowWidthDp) return null
            if (windowWidthDp >= REGULAR_MIN_WIDTH_DP && windowHeightDp >= REGULAR_MIN_HEIGHT_DP) return null

            val effectiveTopBandDp = max(statusBarTopDp, cutoutTopDp)
            if (statusBarTopDp < MIN_STATUS_BAR_TOP_DP || effectiveTopBandDp < SLOT_HEIGHT_DP + TOP_EDGE_MARGIN_DP + BOTTOM_EDGE_MARGIN_DP) {
                return null
            }

            // Only inspect cutouts that touch the top band (ignore bottom or side chin cutouts).
            val topCutouts = cutoutRectsDp.filter { !it.isEmpty && it.top < effectiveTopBandDp }

            // Start from baseline clock / signal-battery reserves.
            var leftReserveDp = max(MIN_SIDE_RESERVE_DP, windowWidthDp * SIDE_RESERVE_RATIO)
            var rightReserveDp = max(MIN_SIDE_RESERVE_DP, windowWidthDp * SIDE_RESERVE_RATIO)

            // Side-mounted cutouts (left or right punch-holes) push out their respective side reserve
            // so the centered slot stays symmetric and clear of both the camera and shifted status icons.
            val windowMidX = windowWidthDp / 2f
            val centeredCutouts = mutableListOf<StatusBarRectDp>()
            for (cutout in topCutouts) {
                when {
                    cutout.right <= windowMidX - MIN_CENTER_WIDTH_DP / 2f -> {
                        leftReserveDp = max(leftReserveDp, cutout.right + CUTOUT_CLEARANCE_DP)
                    }
                    cutout.left >= windowMidX + MIN_CENTER_WIDTH_DP / 2f -> {
                        rightReserveDp = max(rightReserveDp, (windowWidthDp - cutout.left) + CUTOUT_CLEARANCE_DP)
                    }
                    else -> {
                        centeredCutouts += cutout
                    }
                }
            }

            // Keep horizontal placement strictly centered on the full window.
            val symmetricSideReserveDp = max(leftReserveDp, rightReserveDp)
            val availableCenterWidthDp = windowWidthDp - symmetricSideReserveDp * 2f
            val neededWidthDp = max(MIN_CENTER_WIDTH_DP, contentWidthDp)
            if (availableCenterWidthDp < neededWidthDp) return null

            val slotWidthDp = min(availableCenterWidthDp, ceil(neededWidthDp) + HORIZONTAL_BREATHING_DP)
            val slotLeftDp = ((windowWidthDp - slotWidthDp) / 2f).roundToInt().toFloat()
            val slotRightDp = slotLeftDp + slotWidthDp

            // Primary candidate: vertically centered in the status-bar row (~50-52% of statusBarTopDp).
            val targetMidY = (statusBarTopDp * 0.52f).roundToInt().toFloat()
            val primaryTopDp = max(
                TOP_EDGE_MARGIN_DP,
                min(targetMidY - SLOT_HEIGHT_DP / 2f, effectiveTopBandDp - SLOT_HEIGHT_DP - BOTTOM_EDGE_MARGIN_DP),
            )
            val primaryRect = StatusBarRectDp(
                left = slotLeftDp,
                top = primaryTopDp,
                right = slotRightDp,
                bottom = primaryTopDp + SLOT_HEIGHT_DP,
            )

            val paddedCenteredCutouts = centeredCutouts.map { cutout ->
                StatusBarRectDp(
                    left = cutout.left - CUTOUT_CLEARANCE_DP,
                    top = cutout.top - CUTOUT_CLEARANCE_DP,
                    right = cutout.right + CUTOUT_CLEARANCE_DP,
                    bottom = cutout.bottom + CUTOUT_CLEARANCE_DP,
                )
            }

            if (primaryRect.bottom <= effectiveTopBandDp && paddedCenteredCutouts.none { primaryRect.intersects(it) }) {
                return PhoneScreenshotStatusBarLayout(
                    rectDp = primaryRect,
                    placement = PhoneScreenshotStatusBarPlacement.InStatusBar,
                )
            }

            // Fallback when a centered camera punch-hole/notch overlaps the primary slot:
            // place the watermark in the centered safe band directly below the lowest centered cutout
            // ONLY if it stays inside the top inset (plus a small bounded breathing allowance that never
            // invades the app top bar's controls) and never intersects any top cutout.
            val lowestCenteredBottomDp = centeredCutouts.maxOfOrNull { it.bottom } ?: return null
            val belowTopDp = ceil(lowestCenteredBottomDp + CUTOUT_CLEARANCE_DP)
            val belowBottomDp = belowTopDp + SLOT_HEIGHT_DP
            val maxAllowedBottomDp = effectiveTopBandDp + MAX_BELOW_CUTOUT_DROP_DP
            if (belowBottomDp > maxAllowedBottomDp) return null

            // Below a centered punch-hole, status-bar clock/battery stay above us, but still keep
            // safe page margins from both window edges so nothing clips on rounded corners.
            val belowRect = StatusBarRectDp(
                left = slotLeftDp,
                top = belowTopDp,
                right = slotRightDp,
                bottom = belowBottomDp,
            )
            if (paddedCenteredCutouts.any { belowRect.intersects(it) }) return null
            if (topCutouts.any { cutout ->
                    belowRect.intersects(
                        StatusBarRectDp(
                            left = cutout.left - CUTOUT_CLEARANCE_DP,
                            top = cutout.top - CUTOUT_CLEARANCE_DP,
                            right = cutout.right + CUTOUT_CLEARANCE_DP,
                            bottom = cutout.bottom + CUTOUT_CLEARANCE_DP,
                        ),
                    )
                }
            ) {
                return null
            }

            return PhoneScreenshotStatusBarLayout(
                rectDp = belowRect,
                placement = PhoneScreenshotStatusBarPlacement.BelowCenteredCutout,
            )
        }

        /**
         * Reads status-bar visibility, top inset, and top [DisplayCutout] bounding rectangles from
         * [windowInsets] and computes the status-bar slot for a window of `[windowWidthPx] x [windowHeightPx]`.
         */
        fun fromWindowInsets(
            windowWidthPx: Int,
            windowHeightPx: Int,
            density: Float,
            windowInsets: WindowInsets?,
            contentWidthDp: Float = MIN_CENTER_WIDTH_DP,
        ): PhoneScreenshotStatusBarLayout? {
            if (density <= 0f || windowWidthPx <= 0 || windowHeightPx <= 0 || windowInsets == null) return null
            val statusBarHidden: Boolean
            val statusBarTopPx: Int
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                statusBarHidden = !windowInsets.isVisible(WindowInsets.Type.statusBars())
                statusBarTopPx = windowInsets.getInsets(WindowInsets.Type.statusBars()).top
            } else {
                statusBarHidden = false
                @Suppress("DEPRECATION")
                statusBarTopPx = windowInsets.systemWindowInsetTop
            }
            val cutout = windowInsets.displayCutout
            val cutoutTopPx = cutout?.safeInsetTop ?: 0
            val cutoutRectsDp = cutout?.boundingRects.orEmpty().map { rect ->
                StatusBarRectDp(
                    left = rect.left / density,
                    top = rect.top / density,
                    right = rect.right / density,
                    bottom = rect.bottom / density,
                )
            }
            return slot(
                windowWidthDp = windowWidthPx / density,
                windowHeightDp = windowHeightPx / density,
                statusBarTopDp = statusBarTopPx / density,
                statusBarHidden = statusBarHidden,
                cutoutTopDp = cutoutTopPx / density,
                cutoutRectsDp = cutoutRectsDp,
                contentWidthDp = contentWidthDp,
            )
        }
    }
}
