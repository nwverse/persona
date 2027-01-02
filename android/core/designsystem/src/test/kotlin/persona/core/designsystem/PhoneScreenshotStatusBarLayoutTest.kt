package persona.core.designsystem

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import kotlin.math.abs

class PhoneScreenshotStatusBarLayoutTest {
    @Test fun fitsPortraitPhoneWithNoCutoutCenteredBetweenClockAndBattery() {
        val layout = PhoneScreenshotStatusBarLayout.slot(
            windowWidthDp = 412f,
            windowHeightDp = 915f,
            statusBarTopDp = 36f,
        )
        assertNotNull(layout)
        val rect = layout!!.rectDp
        assertEquals(PhoneScreenshotStatusBarPlacement.InStatusBar, layout.placement)
        // Horizontally centered on the window.
        val center = (rect.left + rect.right) / 2f
        assertTrue("Expected centered mark, center=$center", abs(center - 206f) <= 1f)
        // Keeps clear of left clock and right signal/battery reserve.
        assertTrue(rect.left >= PhoneScreenshotStatusBarLayout.MIN_SIDE_RESERVE_DP - 1f)
        assertTrue(412f - rect.right >= PhoneScreenshotStatusBarLayout.MIN_SIDE_RESERVE_DP - 1f)
        // Stays cleanly inside the status-bar height above the app's own top bar.
        assertTrue(rect.top >= PhoneScreenshotStatusBarLayout.TOP_EDGE_MARGIN_DP)
        assertTrue(rect.bottom <= 36f)
        assertEquals(PhoneScreenshotStatusBarLayout.SLOT_HEIGHT_DP, rect.height, 0.01f)
    }

    @Test fun fitsCompactPortraitPhone360dpWidth() {
        val layout = PhoneScreenshotStatusBarLayout.slot(
            windowWidthDp = 360f,
            windowHeightDp = 780f,
            statusBarTopDp = 32f,
        )
        assertNotNull(layout)
        val rect = layout!!.rectDp
        assertEquals(PhoneScreenshotStatusBarPlacement.InStatusBar, layout.placement)
        assertTrue(rect.width >= PhoneScreenshotStatusBarLayout.MIN_CENTER_WIDTH_DP)
        assertTrue(rect.left >= PhoneScreenshotStatusBarLayout.MIN_SIDE_RESERVE_DP - 1f)
        assertTrue(360f - rect.right >= PhoneScreenshotStatusBarLayout.MIN_SIDE_RESERVE_DP - 1f)
        assertTrue(rect.bottom <= 32f)
    }

    @Test fun fitsLeftPunchHoleCutoutWithoutOverlap() {
        val leftCutout = StatusBarRectDp(left = 12f, top = 8f, right = 42f, bottom = 36f)
        val layout = PhoneScreenshotStatusBarLayout.slot(
            windowWidthDp = 412f,
            windowHeightDp = 915f,
            statusBarTopDp = 40f,
            cutoutTopDp = 40f,
            cutoutRectsDp = listOf(leftCutout),
        )
        assertNotNull(layout)
        assertEquals(PhoneScreenshotStatusBarPlacement.InStatusBar, layout!!.placement)
        assertTrue(layout.rectDp.left >= leftCutout.right + PhoneScreenshotStatusBarLayout.CUTOUT_CLEARANCE_DP)
        assertTrue(!layout.rectDp.intersects(leftCutout))
    }

    @Test fun fitsRightPunchHoleCutoutWithoutOverlap() {
        val rightCutout = StatusBarRectDp(left = 370f, top = 8f, right = 400f, bottom = 36f)
        val layout = PhoneScreenshotStatusBarLayout.slot(
            windowWidthDp = 412f,
            windowHeightDp = 915f,
            statusBarTopDp = 40f,
            cutoutTopDp = 40f,
            cutoutRectsDp = listOf(rightCutout),
        )
        assertNotNull(layout)
        assertEquals(PhoneScreenshotStatusBarPlacement.InStatusBar, layout!!.placement)
        assertTrue(layout.rectDp.right <= rightCutout.left - PhoneScreenshotStatusBarLayout.CUTOUT_CLEARANCE_DP)
        assertTrue(!layout.rectDp.intersects(rightCutout))
    }

    @Test fun centeredPunchHoleMovesWatermarkToSafeBandDirectlyBelowCutout() {
        // Typical Pixel/Galaxy centered punch-hole inside a 48dp top cutout/status band.
        val centerCutout = StatusBarRectDp(left = 192f, top = 6f, right = 220f, bottom = 32f)
        val layout = PhoneScreenshotStatusBarLayout.slot(
            windowWidthDp = 412f,
            windowHeightDp = 915f,
            statusBarTopDp = 48f,
            cutoutTopDp = 48f,
            cutoutRectsDp = listOf(centerCutout),
        )
        assertNotNull(layout)
        assertEquals(PhoneScreenshotStatusBarPlacement.BelowCenteredCutout, layout!!.placement)
        assertTrue(
            "Watermark must sit clear below the centered punch-hole",
            layout.rectDp.top >= centerCutout.bottom + PhoneScreenshotStatusBarLayout.CUTOUT_CLEARANCE_DP,
        )
        assertTrue(!layout.rectDp.intersects(centerCutout))
        val center = (layout.rectDp.left + layout.rectDp.right) / 2f
        assertTrue(abs(center - 206f) <= 1f)
    }

    @Test fun deepCenteredNotchWithNoSafeRoomBelowSkipsWatermark() {
        // A tall centered notch filling almost the entire status bar leaves no room below within tolerance.
        val deepNotch = StatusBarRectDp(left = 146f, top = 0f, right = 266f, bottom = 42f)
        val layout = PhoneScreenshotStatusBarLayout.slot(
            windowWidthDp = 412f,
            windowHeightDp = 915f,
            statusBarTopDp = 44f,
            cutoutTopDp = 44f,
            cutoutRectsDp = listOf(deepNotch),
        )
        assertNull(layout)
    }

    @Test fun skipsLandscapeOrientation() {
        val layout = PhoneScreenshotStatusBarLayout.slot(
            windowWidthDp = 915f,
            windowHeightDp = 412f,
            statusBarTopDp = 32f,
        )
        assertNull(layout)
    }

    @Test fun skipsRegularTabletAndUnfoldedFoldableWindows() {
        // Unfolded foldable (portrait)
        assertNull(
            PhoneScreenshotStatusBarLayout.slot(
                windowWidthDp = 669f,
                windowHeightDp = 951f,
                statusBarTopDp = 36f,
            ),
        )
        // Portrait tablet
        assertNull(
            PhoneScreenshotStatusBarLayout.slot(
                windowWidthDp = 800f,
                windowHeightDp = 1280f,
                statusBarTopDp = 36f,
            ),
        )
    }

    @Test fun skipsHiddenOrTooShortStatusBar() {
        assertNull(
            PhoneScreenshotStatusBarLayout.slot(
                windowWidthDp = 412f,
                windowHeightDp = 915f,
                statusBarTopDp = 36f,
                statusBarHidden = true,
            ),
        )
        assertNull(
            PhoneScreenshotStatusBarLayout.slot(
                windowWidthDp = 412f,
                windowHeightDp = 915f,
                statusBarTopDp = 0f,
            ),
        )
        assertNull(
            PhoneScreenshotStatusBarLayout.slot(
                windowWidthDp = 412f,
                windowHeightDp = 915f,
                statusBarTopDp = 18f,
            ),
        )
    }

    @Test fun skipsNarrowWindowWithInsufficientCenterWidth() {
        // 300dp - 2 * 96dp = 108dp < 128dp min center width.
        assertNull(
            PhoneScreenshotStatusBarLayout.slot(
                windowWidthDp = 300f,
                windowHeightDp = 680f,
                statusBarTopDp = 36f,
            ),
        )
    }

    @Test fun skipsWhenWideSideCutoutSqueezesCenterGapBelowMinimum() {
        val wideLeftCutout = StatusBarRectDp(left = 0f, top = 0f, right = 135f, bottom = 36f)
        assertNull(
            PhoneScreenshotStatusBarLayout.slot(
                windowWidthDp = 380f,
                windowHeightDp = 800f,
                statusBarTopDp = 36f,
                cutoutTopDp = 36f,
                cutoutRectsDp = listOf(wideLeftCutout),
            ),
        )
    }

    @Test fun convertsSlotToClampedPixelRect() {
        val layout = PhoneScreenshotStatusBarLayout.slot(
            windowWidthDp = 400f,
            windowHeightDp = 860f,
            statusBarTopDp = 40f,
        )!!
        val px = layout.toPixelRect(density = 3f, maxWidthPx = 1200, maxHeightPx = 2580)
        assertTrue(px.left in 0 until px.right)
        assertTrue(px.right <= 1200)
        assertTrue(px.top in 0 until px.bottom)
        assertTrue(px.bottom <= 2580)
        assertTrue(px.width > 0)
        assertTrue(px.height > 0)
    }
}
