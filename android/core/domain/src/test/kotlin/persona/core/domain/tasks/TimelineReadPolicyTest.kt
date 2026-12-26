package persona.core.domain.tasks

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AssistantTimelineFeature
import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.api.HubManager
import persona.core.contracts.api.ManagerRoster
import persona.core.contracts.api.targetHistorySupportsTimeline
import persona.core.contracts.generated.TimelineAnchor
import persona.core.contracts.generated.TimelineEligibility
import persona.core.contracts.generated.TimelineEntryClass
import persona.core.contracts.generated.TimelineEntryID
import persona.core.contracts.generated.TimelineEntryMeta
import persona.core.contracts.generated.TimelineLockReason
import persona.core.contracts.generated.TimelineSourceKind
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementManagerID
import persona.core.contracts.generated.UIPlacementOwnerKind
import persona.core.contracts.generated.UIPlacementOwnerRef
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRevision
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementTimelineBucket
import persona.core.contracts.generated.UIPlacementTimelineClassID
import persona.core.contracts.generated.UIPlacementTimelineDisclosure
import persona.core.contracts.generated.UIPlacementTimelineEntry
import persona.core.contracts.generated.UIPlacementTimelineGrouping
import persona.core.contracts.generated.UIPlacementTimelinePosition
import persona.core.contracts.generated.UIPlacementTimelineSection
import persona.core.contracts.generated.UIPlacementTimelineStyle
import persona.core.domain.lines.ChatLine
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.LineOptions
import persona.core.domain.lines.chatLines

class TimelineReadPolicyTest {
    private val compactScopes = listOf(
        UIPlacementScope("android:compact"),
        UIPlacementScope("compact"),
        UIPlacementScope("global"),
    )

    private fun snapshot(
        timelineV2: Boolean = true,
        adopted: Boolean? = true,
        effectiveTimeline: List<UIPlacementTimelineBucket>? = listOf(
            UIPlacementTimelineBucket(
                scope = UIPlacementScope("global"),
                initialDisclosure = UIPlacementTimelineDisclosure.Collapsed,
                grouping = UIPlacementTimelineGrouping.Adjacent,
                style = UIPlacementTimelineStyle.Compact,
                entries = listOf(
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Outside),
                ),
            ),
        ),
    ): UIPlacementSnapshot = UIPlacementSnapshot(
        layout = UIPlacementLayout(
            owner = UIPlacementOwnerRef(UIPlacementOwnerKind.HubPublic, "hub-1", UIPlacementManagerID("assistant")),
            revision = UIPlacementRevision("r1"),
            timeline = adopted?.let { UIPlacementTimelineSection(adopted = it) },
        ),
        recommendation = UIPlacementRecommendation(digest = "d1"),
        effectiveTimeline = effectiveTimeline,
        timelineV2 = timelineV2,
    )

    @Test
    fun requiresV2AdoptedAndHistorySupportToActivate() {
        val active = resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = true)
        assertNotNull(active)
        assertEquals("patrol_followup", active!!.foldClasses)
        assertEquals(setOf(TimelineEntryClass.PatrolFollowup), active.insideClasses)

        // Missing ui_placements_timeline_v2 -> stay on legacy path.
        assertNull(resolveTimelineReadPolicy(snapshot(timelineV2 = false), compactScopes, historySupportsTimeline = true))
        // Unadopted timeline -> stay on legacy path.
        assertNull(resolveTimelineReadPolicy(snapshot(adopted = false), compactScopes, historySupportsTimeline = true))
        assertNull(resolveTimelineReadPolicy(snapshot(adopted = null), compactScopes, historySupportsTimeline = true))
        // Target conversation history does not support fold_classes -> stay on legacy path.
        assertNull(resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = false))
        // Missing effective_timeline bucket -> stay on legacy path.
        assertNull(resolveTimelineReadPolicy(snapshot(effectiveTimeline = emptyList()), compactScopes, historySupportsTimeline = true))
    }

    @Test
    fun multiManagerHistoryCapabilityDoesNotInheritDefaultManagerFlagForOtherManagers() {
        val roster = ManagerRoster(
            managers = listOf(
                HubManager(id = "assistant", isDefault = true, online = true),
                HubManager(id = "work", online = true, assistantTimelineV1 = null),
                HubManager(id = "upgraded", online = true, assistantTimelineV1 = true),
                HubManager(id = "legacy", online = true, assistantTimelineV1 = false),
            ),
            defaultId = "assistant",
        )
        val features = listOf(AssistantTimelineFeature)
        assertTrue(targetHistorySupportsTimeline(features, "assistant", "assistant", roster))
        assertFalse(targetHistorySupportsTimeline(features, "work", "assistant", roster))
        assertTrue(targetHistorySupportsTimeline(features, "upgraded", "assistant", roster))
        assertFalse(targetHistorySupportsTimeline(features, "legacy", "assistant", roster))
        assertFalse(targetHistorySupportsTimeline(emptyList(), "assistant", "assistant", roster))
    }

    @Test
    fun exactScopeSelectionPrefersNarrowestWithoutClientInheritanceMerge() {
        val snap = snapshot(
            effectiveTimeline = listOf(
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope("global"),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Inside),
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope("android:compact"),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
            ),
        )
        val policy = resolveTimelineReadPolicy(snap, compactScopes, historySupportsTimeline = true)!!
        assertEquals(UIPlacementScope("android:compact"), policy.scope)
        assertEquals(setOf(TimelineEntryClass.PatrolFollowup), policy.insideClasses)
        assertEquals("patrol_followup", policy.foldClasses)
    }

    @Test
    fun blankScopeFailsClosedWhileUnsupportedSceneFieldsDoNotBreakPositionFolding() {
        val invalidScope = snapshot(
            effectiveTimeline = listOf(
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope(""),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
            ),
        )
        val blank = resolveTimelineReadPolicy(invalidScope, listOf(UIPlacementScope("")), historySupportsTimeline = true)!!
        assertFalse(blank.valid)
        assertTrue(blank.insideClasses.isEmpty())
        assertEquals("", blank.foldClasses)

        // Android only consumes per-class inside/outside positions; unknown scene values from other platforms do not
        // break position resolution.
        val unknownScene = snapshot(
            effectiveTimeline = listOf(
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope("global"),
                    initialDisclosure = UIPlacementTimelineDisclosure.Unknown("peek"),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
            ),
        )
        val policy = resolveTimelineReadPolicy(unknownScene, compactScopes, historySupportsTimeline = true)!!
        assertTrue(policy.valid)
        assertEquals(setOf(TimelineEntryClass.PatrolFollowup), policy.insideClasses)
        assertEquals("patrol_followup", policy.foldClasses)
    }

    @Test
    fun assessTimelineEntryKeepsFailedPendingUnconfirmedProtectedAndUnknownVisible() {
        val policy = resolveTimelineReadPolicy(
            snapshot(
                effectiveTimeline = listOf(
                    UIPlacementTimelineBucket(
                        scope = UIPlacementScope("global"),
                        entries = listOf(
                            UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                            UIPlacementTimelineEntry(UIPlacementTimelineClassID.Supervision, UIPlacementTimelinePosition.Outside),
                        ),
                    ),
                ),
            ),
            compactScopes,
            historySupportsTimeline = true,
        )!!
        val validAnchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 10L, throughSeq = 12L)

        // Movable & inside -> Inside
        assertEquals(
            TimelineDisposition.Inside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:p1"),
                    classId = TimelineEntryClass.PatrolFollowup,
                    eligibility = TimelineEligibility.Movable,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Failed / alert -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:f1"),
                    classId = TimelineEntryClass.PatrolFollowup,
                    eligibility = TimelineEligibility.LockedOutside,
                    lockReason = TimelineLockReason.FailureOrAlert,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Pending / waiting confirmation -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:w1"),
                    classId = TimelineEntryClass.PatrolFollowup,
                    eligibility = TimelineEligibility.LockedOutside,
                    lockReason = TimelineLockReason.Pending,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Unconfirmed / unfinished -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:u1"),
                    classId = TimelineEntryClass.PatrolFollowup,
                    eligibility = TimelineEligibility.LockedOutside,
                    lockReason = TimelineLockReason.Unconfirmed,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Protected class -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:pr1"),
                    classId = TimelineEntryClass.Protected,
                    eligibility = TimelineEligibility.Movable,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Unknown class (wire "unknown" and future string) -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:unk1"),
                    classId = TimelineEntryClass.UnknownValue,
                    eligibility = TimelineEligibility.Movable,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:unk2"),
                    classId = TimelineEntryClass.Unknown("future_class"),
                    eligibility = TimelineEligibility.Movable,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Position outside -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:sup1"),
                    classId = TimelineEntryClass.Supervision,
                    eligibility = TimelineEligibility.Movable,
                    anchor = validAnchor,
                ),
                policy,
            ).disposition,
        )

        // Missing anchor locator -> Outside
        assertEquals(
            TimelineDisposition.Outside,
            assessTimelineEntry(
                TimelineEntryMeta(
                    id = TimelineEntryID("transcript:round:noanchor"),
                    classId = TimelineEntryClass.PatrolFollowup,
                    eligibility = TimelineEligibility.Movable,
                    anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript),
                ),
                policy,
            ).disposition,
        )
    }

    @Test
    fun assistantConversationFoldsOnlyPolicyInsideClassesAndKeepsFailedPendingUnfinishedVisible() {
        val policy = resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = true)!!
        val patrolInput = Item(
            id = "p1", seq = 1, role = "user", kind = "text", text = "patrol run",
            source = MessageSource(kind = "patrol", title = "Nightly check"),
        )
        val patrolReply = Item(id = "p2", seq = 2, role = "assistant", kind = "text", text = "all good")
        val supInput = Item(
            id = "s1", seq = 3, role = "user", kind = "text", text = "supervise task",
            source = MessageSource(kind = "supervision", title = "Task watch"),
        )
        val supReply = Item(id = "s2", seq = 4, role = "assistant", kind = "text", text = "checked")
        val failedPatrolInput = Item(
            id = "f1", seq = 5, role = "user", kind = "text", text = "patrol failed",
            source = MessageSource(kind = "patrol", title = "Broken job"),
        )
        val failedPatrolReply = Item(
            id = "f2", seq = 6, role = "assistant", kind = "text",
            text = "API Error: upstream failed", isError = true,
        )
        val pendingPatrolInput = Item(
            id = "w1", seq = 7, role = "user", kind = "text", text = "patrol waiting",
            source = MessageSource(kind = "patrol", title = "Needs approval"),
        )
        val pendingPatrolAsk = Item(
            id = "w2", seq = 8, role = "assistant", kind = "tool_use",
            toolUseId = "ask-1", toolName = "ask_user",
        )
        val items = listOf(
            patrolInput, patrolReply,
            supInput, supReply,
            failedPatrolInput, failedPatrolReply,
            pendingPatrolInput, pendingPatrolAsk,
        )
        val lines = chatLines(items.map(::LineItem), LineOptions(live = true)).lines
        val projected = AssistantConversation.project(
            lines = lines,
            items = items,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                active = ActivePendingSignals(activeToolUseIds = setOf("ask-1")),
                timelinePolicy = policy,
            ),
            inline = true,
            supervisingConversation = true,
        )
        // Patrol round folded into BackgroundRound; supervision (position=outside), failed patrol, and live/pending
        // patrol all remain directly visible in foreground.
        assertTrue(projected.foreground.any { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("p1") })
        assertTrue(projected.foreground.any { it is ChatLine.Row && it.id == "s1" })
        assertTrue(projected.foreground.any { it is ChatLine.Row && it.id == "f1" })
        assertTrue(projected.foreground.any { it is ChatLine.Row && it.id == "w1" })
        assertTrue(projected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("s1") })
        assertTrue(projected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("f1") })
        assertTrue(projected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("w1") })
    }

    @Test
    fun lockedOutsideTimelineMetadataOverridesClientFolding() {
        val policy = resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = true)!!
        val patrolInput = Item(
            id = "p1", seq = 10, role = "user", kind = "text", text = "patrol run",
            source = MessageSource(kind = "patrol", title = "Nightly check"),
        )
        val patrolReply = Item(id = "p2", seq = 11, role = "assistant", kind = "text", text = "all good")
        val lockedMeta = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:p1"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.LockedOutside,
            lockReason = TimelineLockReason.Unconfirmed,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 10L, throughSeq = 11L),
        )
        val items = listOf(patrolInput, patrolReply)
        val projected = AssistantConversation.project(
            lines = chatLines(items.map(::LineItem), LineOptions(live = false)).lines,
            items = items,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = policy,
                timelineEntries = listOf(lockedMeta),
            ),
            inline = true,
            supervisingConversation = true,
        )
        assertTrue(projected.foreground.any { it is ChatLine.Row && it.id == "p1" })
        assertTrue(projected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("p1") })
    }

    @Test
    fun mainAndDirectionConversationsQualifyWhileSideConversationsDoNot() {
        val leaders = setOf("dir-1", "dir-2")
        assertTrue(BackgroundFolding.supervisesConversation("main-chat", main = "main-chat", leaders = leaders))
        assertTrue(BackgroundFolding.supervisesConversation("dir-1", main = "main-chat", leaders = leaders))
        assertFalse(BackgroundFolding.supervisesConversation("side-chat", main = "main-chat", leaders = leaders))
    }
}
