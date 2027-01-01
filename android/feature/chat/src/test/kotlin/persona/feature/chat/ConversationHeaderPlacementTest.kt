package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementBinding
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementEntry
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetLimit
import persona.core.contracts.generated.UIPlacementTarget
import persona.core.contracts.generated.UIPlacementVisibility
import persona.core.moduleapi.UIPlacementFormFactor
import persona.feature.chat.ConversationHeaderAction as Action

class ConversationHeaderPlacementTest {
    private val region = UIPlacementRegionID("core/conversation.header")
    private val all = Action.entries.toSet()
    private val defaults = setOf(Action.NewChat, Action.Topics)

    @Test fun phaseThreeAndLegacyLayoutsKeepTheNativeDefaultsOnBothWindows() {
        val baseline = listOf(
            bucket("global", all.map {
                bound(it, when (it) {
                    Action.Overview, Action.Files, Action.NewChat -> UIPlacementVisibility.Pinned
                    Action.BotChats -> UIPlacementVisibility.Hidden
                    else -> UIPlacementVisibility.More
                })
            }),
            bucket("compact", listOf(Action.Overview, Action.Files, Action.NewChat).map { entry(it, UIPlacementVisibility.More) }),
            bucket("android:compact", defaults.map { entry(it, UIPlacementVisibility.Pinned) }),
            bucket("android:regular", listOf(entry(Action.Overview, UIPlacementVisibility.More),
                entry(Action.Files, UIPlacementVisibility.More), entry(Action.Topics, UIPlacementVisibility.Pinned))),
        )
        val hub = UIPlacementSnapshot(UIPlacementLayout(baseline = baseline), UIPlacementRecommendation(baseline = baseline))
        for (form in UIPlacementFormFactor.entries) for (snapshot in listOf(null, hub, hub.copy(layout = UIPlacementLayout()))) {
            val projection = ConversationHeaderPlacement(snapshot, form)
            val pinned = projection.pinned(all)
            assertEquals(defaults, pinned)
            assertEquals(
                setOf(Action.Overview, Action.Files, Action.Share, Action.Find, Action.Knowledge, Action.Rename, Action.Terminal,
                    Action.Git, Action.BackgroundTasks, Action.ContextDetails),
                all.filter { projection.inMore(it, pinned) }.toSet(),
            )
        }
    }

    @Test fun botChatsShipsHiddenOnBothWindowsWithNoMenuEntryBeforeTheHubKnowsIt() {
        for (form in UIPlacementFormFactor.entries) {
            val native = ConversationHeaderPlacement(null, form)
            assertEquals(UIPlacementVisibility.Hidden, native.choice(Action.BotChats))
            assertFalse(native.inMore(Action.BotChats, native.pinned(all)))
            assertFalse(Action.BotChats in native.pinned(all))
        }
        assertEquals("last, as in the released order", Action.BotChats, Action.entries.last())
    }

    @Test fun compactOverridesAreIndependentAndUnavailableActionsUseNoToolbarSpace() {
        val rec = listOf(bucket("global", all.map { bound(it, UIPlacementVisibility.More) }, limit = 1))
        val layout = UIPlacementSnapshot(
            UIPlacementLayout(baseline = rec, overrides = listOf(bucket("android:compact", listOf(
                entry(Action.Overview, UIPlacementVisibility.Pinned),
                entry(Action.Files, UIPlacementVisibility.Pinned),
                entry(Action.Find, UIPlacementVisibility.Pinned),
                entry(Action.Share, UIPlacementVisibility.Hidden),
            )))),
            UIPlacementRecommendation("recommendation", rec),
        )
        val phone = ConversationHeaderPlacement(layout, UIPlacementFormFactor.Compact)
        val available = all - Action.Overview
        val pinned = phone.pinned(available)
        assertEquals(setOf(Action.Files), pinned)
        assertTrue(phone.inMore(Action.Find, pinned))
        assertFalse(phone.inMore(Action.Share, pinned))
        assertTrue(phone.target(Action.Files)?.hasOverride == true)
        val tablet = ConversationHeaderPlacement(layout, UIPlacementFormFactor.Regular)
        assertEquals(emptySet<Action>(), tablet.pinned(available))
        assertTrue(tablet.inMore(Action.Share, tablet.pinned(available)))
        assertFalse(tablet.target(Action.Files)?.hasOverride == true)
    }

    @Test fun liveHeaderFollowsNewLimitAndTreatsUnlimitedSentinelAsNull() {
        val pinnedActions = listOf(Action.Overview, Action.Files, Action.NewChat, Action.Share, Action.Find)
        val rec = listOf(bucket("global", all.map {
            bound(it, if (it in pinnedActions) UIPlacementVisibility.Pinned else UIPlacementVisibility.More)
        }, limit = 4))
        fun headerWith(scope: String, limit: Int?, form: UIPlacementFormFactor): ConversationHeaderPlacement {
            val overrides = limit?.let { listOf(bucket(scope, emptyList(), limit = it)) }.orEmpty()
            val snap = UIPlacementSnapshot(
                UIPlacementLayout(revision = UIPlacementRevision("rev-h"), baseline = rec, overrides = overrides),
                UIPlacementRecommendation("rec", rec),
            )
            return ConversationHeaderPlacement(snap, form)
        }

        // Production ChatChrome allows up to 4 header slots; phone Assistant allows up to 2.
        val capTwo = headerWith("android:compact", 2, UIPlacementFormFactor.Compact)
        assertEquals(2, capTwo.limit)
        val pinnedTwo = capTwo.pinned(all, room = 4)
        assertEquals(setOf(Action.Overview, Action.Files), pinnedTwo)
        assertTrue(capTwo.inMore(Action.NewChat, pinnedTwo))

        val capZero = headerWith("android:compact", 0, UIPlacementFormFactor.Compact)
        assertEquals(0, capZero.limit)
        val pinnedZero = capZero.pinned(all, room = 4)
        assertEquals(emptySet<Action>(), pinnedZero)
        assertTrue(capZero.inMore(Action.Overview, pinnedZero))

        // Higher catalog limits (e.g. 5/6) remain bounded by the host's physical room on narrow phone headers.
        val capFivePhone = headerWith("android:compact", 5, UIPlacementFormFactor.Compact)
        assertEquals(setOf(Action.Overview, Action.Files), capFivePhone.pinned(all, room = 2))
        assertEquals(setOf(Action.Overview, Action.Files, Action.NewChat, Action.Share), capFivePhone.pinned(all, room = 4))

        // Regular (tablet) Assistant passes room = actions.size, so higher limits (e.g. 5) take full effect.
        val capFiveTablet = headerWith("android:regular", 5, UIPlacementFormFactor.Regular)
        assertEquals(5, capFiveTablet.limit)
        assertEquals(pinnedActions.toSet(), capFiveTablet.pinned(all, room = pinnedActions.size))
        val setOp = requireNotNull(capFiveTablet.limitTarget()?.change(3))
            .patch(UIPlacementSnapshot(UIPlacementLayout(revision = UIPlacementRevision("rev-h")), UIPlacementRecommendation("rec", rec)))
            .operations.single()
        assertEquals(
            UIPlacementSetLimit(target = UIPlacementTarget(UIPlacementScope("android:regular"), region), limit = 3),
            setOp,
        )
        val clearOp = requireNotNull(capFiveTablet.restore())
            .patch(UIPlacementSnapshot(UIPlacementLayout(revision = UIPlacementRevision("rev-h")), UIPlacementRecommendation("rec", rec)))
            .operations.single()
        assertEquals(
            UIPlacementClearOverride(target = UIPlacementTarget(UIPlacementScope("android:regular"), region), leaf = UIPlacementLeaf.Limit),
            clearOp,
        )

        val unlimited = headerWith("android:regular", Int.MAX_VALUE, UIPlacementFormFactor.Regular)
        assertEquals(null, unlimited.limit)
    }

    private fun bucket(scope: String, entries: List<UIPlacementEntry>, limit: Int? = null) =
        UIPlacementBucket(UIPlacementScope(scope), region, entries, limit = limit)

    private fun entry(action: Action, visibility: UIPlacementVisibility) = UIPlacementEntry(action.id, visibility = visibility)

    private fun bound(action: Action, visibility: UIPlacementVisibility) =
        entry(action, visibility).copy(binding = UIPlacementBinding(hosts = listOf("android")))
}
