package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Test
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementVisibility.Hidden
import persona.core.contracts.generated.UIPlacementVisibility.More
import persona.core.moduleapi.UIPlacementFormFactor.Compact
import persona.core.moduleapi.UIPlacementFormFactor.Regular

/** The auto-join rules (#34164) show only where the owner's layout for this Android window says so. */
class MeetingAutoJoinPlacementTest {
    private val id = MeetingAutoJoinEntry.Rules.id
    private val region = MeetingAutoJoinEntry.region.id

    private fun snapshot(vararg hosts: String, shownAt: String?): UIPlacementSnapshot {
        val catalog = listOf(UIPlacementBucket(UIPlacementScope("global"), region,
            entries = listOf(UIPlacementEntry(id, UIPlacementBinding(hosts = hosts.toList()), Hidden))))
        val overrides = listOfNotNull(shownAt?.let {
            UIPlacementBucket(UIPlacementScope(it), region, entries = listOf(UIPlacementEntry(id, visibility = More)))
        })
        return UIPlacementSnapshot(UIPlacementLayout(baseline = catalog, overrides = overrides), UIPlacementRecommendation("catalog", catalog))
    }

    @Test fun hiddenUntilTheLayoutIsReadAndByDefault() {
        assertEquals("core/settings.meeting-auto-join" to "module/lark/meeting-auto-join", region.raw to id.raw)
        for (form in listOf(Compact, Regular)) {
            assertEquals(Hidden, null.meetingAutoJoinVisibility(form))
            assertEquals(Hidden, snapshot("web", "android", shownAt = null).meetingAutoJoinVisibility(form))
        }
    }

    @Test fun shownOnlyInTheWindowSizeItWasShownFor() {
        val shown = snapshot("web", "android", shownAt = "android:compact")
        assertEquals(More, shown.meetingAutoJoinVisibility(Compact))
        assertEquals(Hidden, shown.meetingAutoJoinVisibility(Regular))
    }

    @Test fun aHubThatOffersTheEntryToTheWebOnlyOrShowsItThereChangesNothingHere() {
        assertEquals(Hidden, snapshot("web", shownAt = "compact").meetingAutoJoinVisibility(Compact))
        assertEquals(Hidden, snapshot("web", "android", shownAt = "web:compact").meetingAutoJoinVisibility(Compact))
    }
}
