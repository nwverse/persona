package persona.core.domain.tasks

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.AssistantTimelineFeature
import persona.core.contracts.Fold
import persona.core.contracts.FoldCategoryCount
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
        assertEquals(setOf(TimelineEntryClass.PatrolFollowup), active!!.insideClasses)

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
    }

    @Test
    fun blankScopeAndUnknownSceneValuesFailClosedAndKeepAllEntriesVisible() {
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

        val unknownDisclosure = snapshot(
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
        val disclosurePolicy = resolveTimelineReadPolicy(unknownDisclosure, compactScopes, historySupportsTimeline = true)!!
        assertFalse(disclosurePolicy.valid)
        assertTrue(disclosurePolicy.insideClasses.isEmpty())

        val unknownGrouping = snapshot(
            effectiveTimeline = listOf(
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope("global"),
                    grouping = UIPlacementTimelineGrouping.Unknown("by_hour"),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
            ),
        )
        val groupingPolicy = resolveTimelineReadPolicy(unknownGrouping, compactScopes, historySupportsTimeline = true)!!
        assertFalse(groupingPolicy.valid)
        assertTrue(groupingPolicy.insideClasses.isEmpty())

        val unknownStyle = snapshot(
            effectiveTimeline = listOf(
                UIPlacementTimelineBucket(
                    scope = UIPlacementScope("global"),
                    style = UIPlacementTimelineStyle.Unknown("banner"),
                    entries = listOf(
                        UIPlacementTimelineEntry(UIPlacementTimelineClassID.PatrolFollowup, UIPlacementTimelinePosition.Inside),
                    ),
                ),
            ),
        )
        val stylePolicy = resolveTimelineReadPolicy(unknownStyle, compactScopes, historySupportsTimeline = true)!!
        assertFalse(stylePolicy.valid)
        assertTrue(stylePolicy.insideClasses.isEmpty())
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
        val patrolMeta = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:p1"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 1L, throughSeq = 2L),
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
                timelineEntries = listOf(patrolMeta),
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
    fun missingTimelineMetadataKeepsTruncatedLiveAndCacheRestoredRoundsVisible() {
        val policy = resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = true)!!
        // 1. Truncated final round: round 1 has complete Movable metadata (folds), while final round 2 has no
        // metadata (server withheld because it could not prove a stable complete range) and MUST remain visible.
        val completeInput = Item(
            id = "p1", seq = 10, role = "user", kind = "text", text = "patrol complete",
            source = MessageSource(kind = "patrol", title = "Nightly check"),
        )
        val completeReply = Item(id = "p2", seq = 11, role = "assistant", kind = "text", text = "all good")
        val truncatedInput = Item(
            id = "p3", seq = 12, role = "user", kind = "text", text = "patrol truncated",
            source = MessageSource(kind = "patrol", title = "Tail check"),
        )
        val truncatedReply = Item(id = "p4", seq = 13, role = "assistant", kind = "text", text = "partial")
        val completeMeta = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:p1"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 10L, throughSeq = 11L),
        )
        val truncatedItems = listOf(completeInput, completeReply, truncatedInput, truncatedReply)
        val truncatedProjected = AssistantConversation.project(
            lines = chatLines(truncatedItems.map(::LineItem), LineOptions(live = false)).lines,
            items = truncatedItems,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = policy,
                timelineEntries = listOf(completeMeta),
            ),
            inline = true,
            supervisingConversation = true,
        )
        assertTrue(truncatedProjected.foreground.any { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("p1") })
        assertTrue(truncatedProjected.foreground.any { it is ChatLine.Row && it.id == "p3" })
        assertTrue(truncatedProjected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("p3") })

        // 2. Live incremental round (arrived via after_seq without timeline_entries) stays visible.
        val incrementalInput = Item(
            id = "inc1", seq = 20, role = "user", kind = "text", text = "patrol increment",
            source = MessageSource(kind = "patrol", title = "Live update"),
        )
        val incrementalReply = Item(id = "inc2", seq = 21, role = "assistant", kind = "text", text = "done")
        val incItems = listOf(completeInput, completeReply, incrementalInput, incrementalReply)
        val incProjected = AssistantConversation.project(
            lines = chatLines(incItems.map(::LineItem), LineOptions(live = false)).lines,
            items = incItems,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = policy,
                timelineEntries = listOf(completeMeta),
            ),
            inline = true,
            supervisingConversation = true,
        )
        assertTrue(incProjected.foreground.any { it is ChatLine.Row && it.id == "inc1" })
        assertTrue(incProjected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("inc1") })

        // 3. Cache-restored snapshot (empty timelineEntries) keeps all rounds visible until server metadata arrives.
        val cachedProjected = AssistantConversation.project(
            lines = chatLines(listOf(completeInput, completeReply).map(::LineItem), LineOptions(live = false)).lines,
            items = listOf(completeInput, completeReply),
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = policy,
                timelineEntries = emptyList(),
            ),
            inline = true,
            supervisingConversation = true,
        )
        assertTrue(cachedProjected.foreground.any { it is ChatLine.Row && it.id == "p1" })
        assertTrue(cachedProjected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("p1") })
    }

    @Test
    fun indexedTimelineMetadataMatchesByRoundIdSeqIdAndTranscriptAnchor() {
        val policy = resolveTimelineReadPolicy(snapshot(), compactScopes, historySupportsTimeline = true)!!
        val r1In = Item("r1", 10, role = "user", kind = "text", text = "one", source = MessageSource(kind = "patrol"))
        val r1Out = Item("r1-a", 11, role = "assistant", kind = "text", text = "ok")
        val r2In = Item("r2", 20, role = "user", kind = "text", text = "two", source = MessageSource(kind = "patrol"))
        val r2Out = Item("r2-a", 21, role = "assistant", kind = "text", text = "ok")
        val r3In = Item("r3", 30, role = "user", kind = "text", text = "three", source = MessageSource(kind = "patrol"))
        val r3Out = Item("r3-a", 31, role = "assistant", kind = "text", text = "ok")
        val r4In = Item("r4", 40, role = "user", kind = "text", text = "four", source = MessageSource(kind = "patrol"))
        val r4Out = Item("r4-a", 41, role = "assistant", kind = "text", text = "ok")

        val metaById = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:r1"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 10L, throughSeq = 11L),
        )
        val metaBySeqId = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:seq:20"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 20L, throughSeq = 21L),
        )
        val metaByAnchorSeq = TimelineEntryMeta(
            id = TimelineEntryID("custom:entry:30"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 30L, throughSeq = 31L),
        )
        // Earliest matching metadata wins when both anchor.seq and round id exist (matching firstOrNull semantics).
        val r4LockedFirst = TimelineEntryMeta(
            id = TimelineEntryID("custom:first:40"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.LockedOutside,
            lockReason = TimelineLockReason.Unconfirmed,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 40L, throughSeq = 41L),
        )
        val r4MovableSecond = TimelineEntryMeta(
            id = TimelineEntryID("transcript:round:r4"),
            classId = TimelineEntryClass.PatrolFollowup,
            eligibility = TimelineEligibility.Movable,
            anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 40L, throughSeq = 41L),
        )
        val items = listOf(r1In, r1Out, r2In, r2Out, r3In, r3Out, r4In, r4Out)
        val projected = AssistantConversation.project(
            lines = chatLines(items.map(::LineItem), LineOptions(live = false)).lines,
            items = items,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = policy,
                timelineEntries = listOf(metaById, metaBySeqId, metaByAnchorSeq, r4LockedFirst, r4MovableSecond),
            ),
            inline = true,
            supervisingConversation = true,
        )
        val foldedRoundIds = projected.foreground
            .filterIsInstance<ChatLine.Extra>()
            .mapNotNull { it.payload as? UnifiedBackgroundGroup }
            .flatMap { it.members }
            .filterIsInstance<UnifiedFoldMember.Round>()
            .map { it.round.id }
        assertEquals(
            listOf(BackgroundFolding.lineId("r1"), BackgroundFolding.lineId("r2"), BackgroundFolding.lineId("r3")),
            foldedRoundIds,
        )
        assertTrue(projected.foreground.none { it is ChatLine.Row && it.id in setOf("r1", "r2", "r3") })
        assertTrue(projected.foreground.any { it is ChatLine.Row && it.id == "r4" })
        assertTrue(projected.foreground.none { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("r4") })
    }

    @Test
    fun mainAndDirectionConversationsQualifyWhileSideConversationsDoNot() {
        val leaders = setOf("dir-1", "dir-2")
        assertTrue(BackgroundFolding.supervisesConversation("main-chat", main = "main-chat", leaders = leaders))
        assertTrue(BackgroundFolding.supervisesConversation("dir-1", main = "main-chat", leaders = leaders))
        assertFalse(BackgroundFolding.supervisesConversation("side-chat", main = "main-chat", leaders = leaders))
    }

    private fun allMovablePolicy(
        position: UIPlacementTimelinePosition,
        overrides: Map<UIPlacementTimelineClassID, UIPlacementTimelinePosition> = emptyMap(),
        grouping: UIPlacementTimelineGrouping = UIPlacementTimelineGrouping.Adjacent,
    ): TimelineReadPolicy {
        val entries = UIPlacementTimelineClassID.ALL.map { classId ->
            UIPlacementTimelineEntry(classId, overrides[classId] ?: position)
        }
        return resolveTimelineReadPolicy(
            snapshot(
                effectiveTimeline = listOf(
                    UIPlacementTimelineBucket(
                        scope = UIPlacementScope("android:compact"),
                        initialDisclosure = UIPlacementTimelineDisclosure.Collapsed,
                        grouping = grouping,
                        style = UIPlacementTimelineStyle.Compact,
                        entries = entries,
                    ),
                ),
            ),
            compactScopes,
            historySupportsTimeline = true,
        )!!
    }

    private fun serverFoldItem(
        id: String,
        seq: Int,
        throughSeq: Int,
        category: String,
        rounds: Int = 1,
    ): Item = Item(
        id = id,
        seq = seq,
        ts = "2026-12-20T10:00:${seq.toString().padStart(2, '0')}Z",
        role = "assistant",
        kind = "fold",
        fold = Fold(
            items = (throughSeq - seq + 1).coerceAtLeast(1),
            throughSeq = throughSeq,
            throughId = "$id-end",
            scope = "background",
            rounds = rounds,
            categories = listOf(FoldCategoryCount(category, rounds)),
        ),
    )

    @Test
    fun allMovableClassesInsideFoldsServerBackgroundFoldsAfterUserWorkWithoutMergingIntoTurnWork() {
        // #45548 item 3: when all movable classes are configured inside and the hub returns earlier conversation
        // relays and scheduled tasks as scope="background" fold placeholders after a user turn with tool work (or a
        // work fold), Android must project them as a background group in chronological order instead of swallowing
        // them into the preceding user turn's ChatLine.Work.
        val policy = allMovablePolicy(UIPlacementTimelinePosition.Inside)
        val user1 = Item("u1", 1, ts = "2026-12-20T10:00:01Z", role = "user", kind = "text", text = "Check deployment")
        val workFold = Item(
            "wf2", 2, ts = "2026-12-20T10:00:02Z", role = "assistant", kind = "fold",
            fold = Fold(items = 2, tools = 1, throughSeq = 3, throughId = "res3"),
        )
        val reply1 = Item("a4", 4, ts = "2026-12-20T10:00:04Z", role = "assistant", kind = "text", text = "Healthy.")
        val convFold = serverFoldItem("fold:conv5", seq = 5, throughSeq = 8, category = BackgroundFoldCategories.CONVERSATION)
        val schedFold = serverFoldItem("fold:sched9", seq = 9, throughSeq = 12, category = BackgroundFoldCategories.SCHEDULED_TASK)
        val user2 = Item("u13", 13, ts = "2026-12-20T10:00:13Z", role = "user", kind = "text", text = "Thanks")
        val reply2 = Item("a14", 14, ts = "2026-12-20T10:00:14Z", role = "assistant", kind = "text", text = "Welcome.")
        val items = listOf(user1, workFold, reply1, convFold, schedFold, user2, reply2)
        val timelineMeta = listOf(
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:conv5"),
                classId = TimelineEntryClass.ConversationRelay,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 5L, throughSeq = 8L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:sched9"),
                classId = TimelineEntryClass.ScheduledTask,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 9L, throughSeq = 12L),
            ),
        )
        val folding = BackgroundFolding(
            rounds = true,
            unified = true,
            timelinePolicy = policy,
            timelineEntries = timelineMeta,
        )
        val projected = AssistantConversation.project(
            lines = chatLines(items.map(::LineItem), LineOptions(live = false)).lines,
            items = items,
            folding = folding,
            inline = true,
            supervisingConversation = true,
        ).foreground
        val lines = coalesceBackgroundLines(projected, folding)

        val groups = lines.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedBackgroundGroup }
        assertEquals("Expected one unified background group for conversation relay + scheduled task: ${lines.map { it.id }}", 1, groups.size)
        val group = groups.single()
        assertEquals(2, group.count)
        assertEquals(
            listOf(BackgroundFoldCategories.CONVERSATION to 1, BackgroundFoldCategories.SCHEDULED_TASK to 1),
            group.counts.map { it.kind to it.count },
        )
        assertEquals(listOf("fold:conv5", "fold:sched9"), group.members.map { it.id })

        // Preceding user turn work must contain ONLY its own work fold, and the background group must sit after reply1.
        val userWork = lines.filterIsInstance<ChatLine.Work>().single()
        assertEquals(listOf("wf2"), userWork.steps.map { it.id })
        val reply1Index = lines.indexOfFirst { it.id == "a4" }
        val groupIndex = lines.indexOfFirst { (it as? ChatLine.Extra)?.payload is UnifiedBackgroundGroup }
        val user2Index = lines.indexOfFirst { it.id == "u13" }
        assertTrue("Background group must follow reply1 and precede user2: ${lines.map { it.id }}",
            reply1Index in 0 until groupIndex && groupIndex < user2Index)
    }

    @Test
    fun serverBackgroundFoldsAfterPlainReplyPreserveOrderAndCoalesceWithAdjacentUnfoldedRound() {
        val policy = allMovablePolicy(UIPlacementTimelinePosition.Inside)
        val user1 = Item("u1", 1, ts = "2026-12-20T10:00:01Z", role = "user", kind = "text", text = "Hello")
        val reply1 = Item("a2", 2, ts = "2026-12-20T10:00:02Z", role = "assistant", kind = "text", text = "Hi")
        val convFold = serverFoldItem("fold:conv3", seq = 3, throughSeq = 5, category = BackgroundFoldCategories.CONVERSATION)
        val schedFold = serverFoldItem("fold:sched6", seq = 6, throughSeq = 8, category = BackgroundFoldCategories.SCHEDULED_TASK)
        val patrolIn = Item(
            "p9", 9, ts = "2026-12-20T10:00:09Z", role = "user", kind = "text", text = "patrol run",
            source = MessageSource(kind = "patrol", title = "Daily check"),
        )
        val patrolOut = Item("p10", 10, ts = "2026-12-20T10:00:10Z", role = "assistant", kind = "text", text = "all good")
        val user2 = Item("u11", 11, ts = "2026-12-20T10:00:11Z", role = "user", kind = "text", text = "Next")
        val items = listOf(user1, reply1, convFold, schedFold, patrolIn, patrolOut, user2)
        val timelineMeta = listOf(
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:conv3"),
                classId = TimelineEntryClass.ConversationRelay,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 3L, throughSeq = 5L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:sched6"),
                classId = TimelineEntryClass.ScheduledTask,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 6L, throughSeq = 8L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:p9"),
                classId = TimelineEntryClass.PatrolFollowup,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 9L, throughSeq = 10L),
            ),
        )
        val folding = BackgroundFolding(rounds = true, unified = true, timelinePolicy = policy, timelineEntries = timelineMeta)
        val lines = AssistantConversation.project(
            lines = chatLines(items.map(::LineItem), LineOptions(live = false)).lines,
            items = items,
            folding = folding,
            inline = true,
            supervisingConversation = true,
        ).foreground

        val group = lines.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedBackgroundGroup }.single()
        assertEquals(3, group.count)
        assertEquals(listOf("fold:conv3", "fold:sched6", BackgroundFolding.lineId("p9")), group.members.map { it.id })
        val reply1Index = lines.indexOfFirst { it.id == "a2" }
        val groupIndex = lines.indexOfFirst { (it as? ChatLine.Extra)?.payload is UnifiedBackgroundGroup }
        val user2Index = lines.indexOfFirst { it.id == "u11" }
        assertTrue("Background group must sit after reply1 and before user2: ${lines.map { it.id }}",
            reply1Index in 0 until groupIndex && groupIndex < user2Index)
    }

    @Test
    fun serverBackgroundFoldsAfterPromotedOrFoldedRoundsRemainIndependentFoldMembers() {
        val policy = allMovablePolicy(UIPlacementTimelinePosition.Inside)
        // Case A: server background folds immediately after a failed (promoted) patrol must still fold into a group.
        val failedIn = Item(
            "f1", 1, ts = "2026-12-20T10:00:01Z", role = "user", kind = "text", text = "failed patrol",
            source = MessageSource(kind = "patrol", title = "Broken"),
        )
        val failedOut = Item(
            "f2", 2, ts = "2026-12-20T10:00:02Z", role = "assistant", kind = "text",
            text = "API Error: upstream failed", isError = true,
        )
        val convFold = serverFoldItem("fold:conv3", seq = 3, throughSeq = 5, category = BackgroundFoldCategories.CONVERSATION)
        val schedFold = serverFoldItem("fold:sched6", seq = 6, throughSeq = 8, category = BackgroundFoldCategories.SCHEDULED_TASK)
        val afterPromotedItems = listOf(failedIn, failedOut, convFold, schedFold)
        val afterPromotedMeta = listOf(
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:f1"),
                classId = TimelineEntryClass.PatrolFollowup,
                eligibility = TimelineEligibility.LockedOutside,
                lockReason = TimelineLockReason.FailureOrAlert,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 1L, throughSeq = 2L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:conv3"),
                classId = TimelineEntryClass.ConversationRelay,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 3L, throughSeq = 5L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:sched6"),
                classId = TimelineEntryClass.ScheduledTask,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 6L, throughSeq = 8L),
            ),
        )
        val afterPromoted = AssistantConversation.project(
            lines = chatLines(afterPromotedItems.map(::LineItem), LineOptions(live = false)).lines,
            items = afterPromotedItems,
            folding = BackgroundFolding(rounds = true, unified = true, timelinePolicy = policy, timelineEntries = afterPromotedMeta),
            inline = true,
            supervisingConversation = true,
        ).foreground
        assertTrue("Failed patrol must stay visible outside", afterPromoted.any { it is ChatLine.Row && it.id == "f1" })
        assertTrue("Server folds must not render as raw Work rows", afterPromoted.none { it is ChatLine.Work })
        val afterPromotedGroup = afterPromoted.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedBackgroundGroup }.single()
        assertEquals(listOf("fold:conv3", "fold:sched6"), afterPromotedGroup.members.map { it.id })

        // Case B: server background fold immediately after a folded patrol must coalesce as its own ServerFold member.
        val patrolIn = Item(
            "p1", 1, ts = "2026-12-20T10:00:01Z", role = "user", kind = "text", text = "patrol ok",
            source = MessageSource(kind = "patrol", title = "Check"),
        )
        val patrolOut = Item("p2", 2, ts = "2026-12-20T10:00:02Z", role = "assistant", kind = "text", text = "ok")
        val afterFoldedItems = listOf(patrolIn, patrolOut, schedFold)
        val afterFoldedMeta = listOf(
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:p1"),
                classId = TimelineEntryClass.PatrolFollowup,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 1L, throughSeq = 2L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:sched6"),
                classId = TimelineEntryClass.ScheduledTask,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 6L, throughSeq = 8L),
            ),
        )
        val afterFolded = AssistantConversation.project(
            lines = chatLines(afterFoldedItems.map(::LineItem), LineOptions(live = false)).lines,
            items = afterFoldedItems,
            folding = BackgroundFolding(rounds = true, unified = true, timelinePolicy = policy, timelineEntries = afterFoldedMeta),
            inline = true,
            supervisingConversation = true,
        ).foreground
        val afterFoldedGroup = afterFolded.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedBackgroundGroup }.single()
        assertEquals(2, afterFoldedGroup.count)
        assertEquals(listOf(BackgroundFolding.lineId("p1"), "fold:sched6"), afterFoldedGroup.members.map { it.id })
        assertEquals(
            listOf(BackgroundFoldCategories.PATROL to 1, BackgroundFoldCategories.SCHEDULED_TASK to 1),
            afterFoldedGroup.counts.map { it.kind to it.count },
        )
    }

    @Test
    fun switchingAllMovableClassesBetweenInsideMixedAndOutsidePreservesSafetyInvariants() {
        val ownerIn = Item("u1", 1, ts = "2026-12-20T10:00:01Z", role = "user", kind = "text", text = "Owner question")
        val ownerOut = Item("a2", 2, ts = "2026-12-20T10:00:02Z", role = "assistant", kind = "text", text = "Owner answer")
        val convIn = Item(
            "c3", 3, ts = "2026-12-20T10:00:03Z", role = "user", kind = "text", text = "Relay update",
            source = MessageSource(kind = "conversation", conversationId = "dir-2", title = "Release"),
        )
        val convOut = Item("c4", 4, ts = "2026-12-20T10:00:04Z", role = "assistant", kind = "text", text = "Noted")
        val schedIn = Item(
            "s5", 5, ts = "2026-12-20T10:00:05Z", role = "user", kind = "text", text = "Scheduled digest",
            source = MessageSource(kind = "scheduled_task", title = "Morning digest"),
        )
        val schedOut = Item("s6", 6, ts = "2026-12-20T10:00:06Z", role = "assistant", kind = "text", text = "Digest sent")
        val failedIn = Item(
            "f7", 7, ts = "2026-12-20T10:00:07Z", role = "user", kind = "text", text = "Scheduled failure",
            source = MessageSource(kind = "scheduled_task", title = "Broken job"),
        )
        val failedOut = Item(
            "f8", 8, ts = "2026-12-20T10:00:08Z", role = "assistant", kind = "text",
            text = "API Error: 502", isError = true,
        )
        val pendingIn = Item(
            "w9", 9, ts = "2026-12-20T10:00:09Z", role = "user", kind = "text", text = "Relay decision",
            source = MessageSource(kind = "conversation", conversationId = "dir-3", title = "Approve"),
        )
        val pendingAsk = Item(
            "w10", 10, ts = "2026-12-20T10:00:10Z", role = "assistant", kind = "tool_use",
            toolUseId = "ask-pending", toolName = "ask_user",
        )
        val items = listOf(ownerIn, ownerOut, convIn, convOut, schedIn, schedOut, failedIn, failedOut, pendingIn, pendingAsk)
        val meta = listOf(
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:u1"),
                classId = TimelineEntryClass.Protected,
                eligibility = TimelineEligibility.LockedOutside,
                lockReason = TimelineLockReason.OwnerContent,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 1L, throughSeq = 2L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:c3"),
                classId = TimelineEntryClass.ConversationRelay,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 3L, throughSeq = 4L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:s5"),
                classId = TimelineEntryClass.ScheduledTask,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 5L, throughSeq = 6L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:f7"),
                classId = TimelineEntryClass.ScheduledTask,
                eligibility = TimelineEligibility.LockedOutside,
                lockReason = TimelineLockReason.FailureOrAlert,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 7L, throughSeq = 8L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:w9"),
                classId = TimelineEntryClass.ConversationRelay,
                eligibility = TimelineEligibility.LockedOutside,
                lockReason = TimelineLockReason.Pending,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 9L, throughSeq = 10L),
            ),
        )
        val rawLines = chatLines(items.map(::LineItem), LineOptions(live = false)).lines
        val active = ActivePendingSignals(activeToolUseIds = setOf("ask-pending"))

        fun projectWith(policy: TimelineReadPolicy): List<ChatLine> {
            val folds = policy.insideClasses.isNotEmpty()
            return AssistantConversation.project(
                lines = rawLines,
                items = items,
                folding = BackgroundFolding(
                    rounds = folds,
                    unified = folds,
                    active = active,
                    timelinePolicy = policy,
                    timelineEntries = meta,
                ),
                inline = true,
                supervisingConversation = true,
            ).foreground
        }

        // 1. All movable classes inside: convIn + schedIn fold together; owner, failed, pending stay outside.
        val allInside = projectWith(allMovablePolicy(UIPlacementTimelinePosition.Inside))
        val insideGroup = allInside.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedBackgroundGroup }.single()
        assertEquals(listOf(BackgroundFolding.lineId("c3"), BackgroundFolding.lineId("s5")), insideGroup.members.map { it.id })
        assertTrue(allInside.any { it is ChatLine.Row && it.id == "u1" })
        assertTrue(allInside.any { it is ChatLine.Row && it.id == "f7" })
        assertTrue(allInside.any { it is ChatLine.Row && it.id == "w9" })
        assertTrue(allInside.none { it is ChatLine.Row && it.id in setOf("c3", "s5") })

        // 2. Mixed: scheduled_task inside, conversation_relay outside.
        val mixed = projectWith(
            allMovablePolicy(
                position = UIPlacementTimelinePosition.Outside,
                overrides = mapOf(UIPlacementTimelineClassID.ScheduledTask to UIPlacementTimelinePosition.Inside),
            ),
        )
        assertTrue(mixed.any { it is ChatLine.Row && it.id == "c3" })
        assertTrue(mixed.any { it is ChatLine.Extra && it.id == BackgroundFolding.lineId("s5") })
        assertTrue(mixed.none { it is ChatLine.Row && it.id == "s5" })
        assertTrue(mixed.any { it is ChatLine.Row && it.id == "u1" })
        assertTrue(mixed.any { it is ChatLine.Row && it.id == "f7" })
        assertTrue(mixed.any { it is ChatLine.Row && it.id == "w9" })

        // 3. All movable classes outside: every round remains visible outside with zero background fold rows.
        val allOutside = projectWith(allMovablePolicy(UIPlacementTimelinePosition.Outside))
        assertTrue(allOutside.none { (it as? ChatLine.Extra)?.payload is UnifiedBackgroundGroup })
        assertTrue(allOutside.none { (it as? ChatLine.Extra)?.payload is BackgroundRound })
        assertTrue(allOutside.any { it is ChatLine.Row && it.id == "u1" })
        assertTrue(allOutside.any { it is ChatLine.Row && it.id == "c3" })
        assertTrue(allOutside.any { it is ChatLine.Row && it.id == "s5" })
        assertTrue(allOutside.any { it is ChatLine.Row && it.id == "f7" })
        assertTrue(allOutside.any { it is ChatLine.Row && it.id == "w9" })
    }

    @Test
    fun serverBackgroundFoldsHonorSameClassAndSingleGroupingViaRoundIdLookup() {
        val convFold = serverFoldItem("fold:conv3", seq = 3, throughSeq = 4, category = BackgroundFoldCategories.CONVERSATION)
        val schedFold1 = serverFoldItem("fold:sched5", seq = 5, throughSeq = 6, category = BackgroundFoldCategories.SCHEDULED_TASK)
        val schedFold2 = serverFoldItem("fold:sched7", seq = 7, throughSeq = 8, category = BackgroundFoldCategories.SCHEDULED_TASK)
        val items = listOf(convFold, schedFold1, schedFold2)
        val meta = listOf(
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:conv3"),
                classId = TimelineEntryClass.ConversationRelay,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 3L, throughSeq = 4L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:sched5"),
                classId = TimelineEntryClass.ScheduledTask,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 5L, throughSeq = 6L),
            ),
            TimelineEntryMeta(
                id = TimelineEntryID("transcript:round:sched7"),
                classId = TimelineEntryClass.ScheduledTask,
                eligibility = TimelineEligibility.Movable,
                anchor = TimelineAnchor(sourceKind = TimelineSourceKind.Transcript, seq = 7L, throughSeq = 8L),
            ),
        )
        val rawLines = chatLines(items.map(::LineItem), LineOptions(live = false)).lines

        val sameClass = AssistantConversation.project(
            lines = rawLines,
            items = items,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = allMovablePolicy(UIPlacementTimelinePosition.Inside, grouping = UIPlacementTimelineGrouping.SameClass),
                timelineEntries = meta,
            ),
            inline = true,
            supervisingConversation = true,
        ).foreground
        val standalone = sameClass.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedFoldMember.ServerFold }
        val grouped = sameClass.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedBackgroundGroup }
        assertEquals(listOf("fold:conv3"), standalone.map { it.id })
        assertEquals(1, grouped.size)
        assertEquals(listOf("fold:sched5", "fold:sched7"), grouped.single().members.map { it.id })

        val single = AssistantConversation.project(
            lines = rawLines,
            items = items,
            folding = BackgroundFolding(
                rounds = true,
                unified = true,
                timelinePolicy = allMovablePolicy(UIPlacementTimelinePosition.Inside, grouping = UIPlacementTimelineGrouping.Single),
                timelineEntries = meta,
            ),
            inline = true,
            supervisingConversation = true,
        ).foreground
        assertTrue(single.none { (it as? ChatLine.Extra)?.payload is UnifiedBackgroundGroup })
        assertEquals(
            listOf("fold:conv3", "fold:sched5", "fold:sched7"),
            single.mapNotNull { (it as? ChatLine.Extra)?.payload as? UnifiedFoldMember.ServerFold }.map { it.id },
        )
    }

    @Test
    fun continuityReducerReplacesCoveredScheduledTaskUserInputWhenBackgroundFoldMerges() {
        val reducer = persona.core.domain.ContinuityReducer()
        val raw = listOf(
            Item("u1", 1, role = "user", kind = "text", text = "Owner question"),
            Item("a2", 2, role = "assistant", kind = "text", text = "Owner answer"),
            Item(
                "s3", 3, role = "user", kind = "text", text = "Scheduled digest",
                source = MessageSource(kind = "scheduled_task", title = "Digest"),
            ),
            Item("s4", 4, role = "assistant", kind = "text", text = "Digest done"),
            Item("u5", 5, role = "user", kind = "text", text = "Next question"),
        )
        reducer.latest(raw, history = "h1", toSeq = 5, hasMore = true)
        val bgFold = serverFoldItem("fold:s3", seq = 3, throughSeq = 4, category = BackgroundFoldCategories.SCHEDULED_TASK)
        reducer.older(listOf(raw[0], raw[1], bgFold), hasMore = false)
        assertEquals(listOf("u1", "a2", "fold:s3", "u5"), reducer.items.map { it.id })
    }

    @Test
    fun continuityReducerAndLineStoreKeepClosedBackgroundFoldAndIgnoreBareTailReplay() {
        val ownerIn = Item("u1", 1, role = "user", kind = "text", text = "Owner question")
        val ownerOut = Item("a2", 2, role = "assistant", kind = "text", text = "Owner answer")
        val schedIn = Item(
            "s3", 3, role = "user", kind = "text", text = "Scheduled digest",
            source = MessageSource(kind = "scheduled_task", title = "Digest"),
        )
        val schedTool = Item("s3#1", 3, role = "assistant", kind = "tool_use", toolUseId = "c1", toolName = "Read")
        val schedTail = Item("s4", 4, role = "assistant", kind = "text", text = "Digest done")
        val nextUser = Item("u5", 5, role = "user", kind = "text", text = "Next question")
        val bgFold = serverFoldItem("fold:s3", seq = 3, throughSeq = 4, category = BackgroundFoldCategories.SCHEDULED_TASK)
            .let { it.copy(fold = it.fold!!.copy(throughId = "s4")) }

        // 1. Existing closed background fold + bare tail replay without opening input s3:
        //    must keep fold:s3 and drop replayed tail so s4 never becomes an orphan answer to u1.
        val reducer = persona.core.domain.ContinuityReducer()
        reducer.latest(listOf(ownerIn, ownerOut, bgFold, nextUser), history = "h1", toSeq = 5, hasMore = false)
        reducer.push(listOf(schedTool, schedTail), history = "h1", fromSeq = 3, toSeq = 5, moreAfter = false)
        assertEquals(listOf("u1", "a2", "fold:s3", "u5"), reducer.items.map { it.id })

        // 2. Same-batch background fold + bare tail without opening input s3: keep fold:s3 and drop tail.
        val sameBatch = persona.core.domain.ContinuityReducer()
        sameBatch.latest(listOf(ownerIn, ownerOut, bgFold, schedTail, nextUser), history = "h1", toSeq = 5, hasMore = false)
        assertEquals(listOf("u1", "a2", "fold:s3", "u5"), sameBatch.items.map { it.id })

        // 3. Replay carrying the opening input s3 at seq=3 expands fold:s3 cleanly.
        reducer.push(listOf(schedIn, schedTail), history = "h1", fromSeq = 3, toSeq = 5, moreAfter = false)
        assertEquals(listOf("u1", "a2", "s3", "s4", "u5"), reducer.items.map { it.id })

        // 4. Promoted tail (supervisionUser=true) is never silently hidden behind a closed background fold.
        val promotedReducer = persona.core.domain.ContinuityReducer()
        promotedReducer.latest(listOf(ownerIn, ownerOut, bgFold), history = "h1", toSeq = 4, hasMore = false)
        val promotedTail = schedTail.copy(supervisionUser = true)
        promotedReducer.push(listOf(promotedTail), history = "h1", fromSeq = 4, toSeq = 4, moreAfter = false)
        assertTrue(promotedReducer.items.any { it.id == "s4" && it.supervisionUser == true })

        // 5. LineStore.merge applies the same closed background-fold protection on bare tail replay and opening expansion.
        val store = persona.core.domain.lines.LineStore()
        fun toLine(item: Item) = LineItem(
            item,
            item.fold?.let {
                persona.core.domain.lines.Fold(
                    it.items, it.tools, it.thoughts, it.throughSeq, it.throughId,
                    scope = it.scope, rounds = it.rounds,
                )
            },
        )
        store.replace(listOf(ownerIn, ownerOut, bgFold, nextUser).map(::toLine))
        store.merge(listOf(schedTool, schedTail).map(::toLine))
        assertEquals(listOf("u1", "a2", "fold:s3", "u5"), store.items.map { it.id })
        store.merge(listOf(schedIn, schedTail).map(::toLine))
        assertEquals(listOf("u1", "a2", "s3", "s4", "u5"), store.items.map { it.id })
    }

    @Test
    fun continuityReducerAndLineStoreProtectAskUserFailureRefusalInnerFoldsSeqAndOwnerBoundaries() {
        fun toLine(item: Item) = LineItem(
            item,
            item.fold?.let {
                persona.core.domain.lines.Fold(
                    it.items, it.tools, it.thoughts, it.throughSeq, it.throughId,
                    scope = it.scope, rounds = it.rounds,
                )
            },
        )

        val ownerIn = Item("u1", 1, role = "user", kind = "text", text = "Owner question")
        val ownerOut = Item("a2", 2, role = "assistant", kind = "text", text = "Owner answer")
        val bgFold = serverFoldItem("fold:s3", seq = 3, throughSeq = 6, category = BackgroundFoldCategories.SCHEDULED_TASK)

        // 1. P2-1 / P2-2: Failure (isError=true), refusal (modelRefusal), and pending ask_user tails are NEVER dropped
        //    behind a closed background fold (in both ContinuityReducer and LineStore).
        val errorTail = Item("e4", 4, role = "assistant", kind = "text", text = "Failed reply", isError = true)
        val refusalTail = Item(
            "r4", 4, role = "assistant", kind = "text", text = "Refused",
            modelRefusal = persona.core.contracts.ModelRefusal(subtype = "policy", category = "safety", explanation = "blocked"),
        )
        val askUserTail = Item(
            "ask4", 4, role = "assistant", kind = "tool_use",
            toolUseId = "call-ask", toolName = "mcp__persona__ask_user",
        )
        val bareAskUserTail = Item(
            "ask4b", 4, role = "assistant", kind = "tool_use",
            toolUseId = "call-ask-b", toolName = "ask_user",
        )
        for (protectedTail in listOf(errorTail, refusalTail, askUserTail, bareAskUserTail)) {
            val reducer = persona.core.domain.ContinuityReducer()
            reducer.latest(listOf(ownerIn, ownerOut, bgFold), history = "h1", toSeq = 6, hasMore = false)
            reducer.push(listOf(protectedTail), history = "h1", fromSeq = 4, toSeq = 6, moreAfter = false)
            assertTrue(
                "ContinuityReducer must preserve protected tail ${protectedTail.id}",
                reducer.items.any { it.id == protectedTail.id },
            )

            val store = persona.core.domain.lines.LineStore()
            store.replace(listOf(ownerIn, ownerOut, bgFold).map(::toLine))
            store.merge(listOf(protectedTail).map(::toLine))
            assertTrue(
                "LineStore must preserve protected tail ${protectedTail.id}",
                store.items.any { it.id == protectedTail.id },
            )
        }

        // 2. P2-1 (ContinuityReducer.kt:379): Existing inner work fold is absorbed when incoming background fold covers it.
        val innerWorkFold = Item(
            "fold:w4", 4, role = "assistant", kind = "fold",
            fold = Fold(items = 2, tools = 1, throughSeq = 5, throughId = "w5"),
        )
        val schedIn = Item(
            "s3", 3, role = "user", kind = "text", text = "Scheduled digest",
            source = MessageSource(kind = "scheduled_task", title = "Digest"),
        )
        val absorbReducer = persona.core.domain.ContinuityReducer()
        absorbReducer.latest(listOf(ownerIn, ownerOut, schedIn, innerWorkFold), history = "h1", toSeq = 6, hasMore = true)
        absorbReducer.older(listOf(ownerIn, ownerOut, bgFold), hasMore = false)
        assertEquals(listOf("u1", "a2", "fold:s3"), absorbReducer.items.map { it.id })

        val absorbStore = persona.core.domain.lines.LineStore()
        absorbStore.replace(listOf(ownerIn, ownerOut, schedIn, innerWorkFold).map(::toLine))
        absorbStore.merge(listOf(ownerIn, ownerOut, bgFold).map(::toLine))
        assertEquals(listOf("u1", "a2", "fold:s3"), absorbStore.items.map { it.id })

        // 3. P2-1 (ContinuityReducer.kt:358-359): New inner work fold arriving inside an already-closed background fold is dropped.
        val dropInnerReducer = persona.core.domain.ContinuityReducer()
        dropInnerReducer.latest(listOf(ownerIn, ownerOut, bgFold), history = "h1", toSeq = 6, hasMore = false)
        dropInnerReducer.push(listOf(innerWorkFold), history = "h1", fromSeq = 4, toSeq = 6, moreAfter = false)
        assertEquals(listOf("u1", "a2", "fold:s3"), dropInnerReducer.items.map { it.id })

        val dropInnerStore = persona.core.domain.lines.LineStore()
        dropInnerStore.replace(listOf(ownerIn, ownerOut, bgFold).map(::toLine))
        dropInnerStore.merge(listOf(innerWorkFold).map(::toLine))
        assertEquals(listOf("u1", "a2", "fold:s3"), dropInnerStore.items.map { it.id })

        // 4. P2-1 (ContinuityReducer.kt:409): Same opening id with DIFFERENT seq must NOT expand fold:s3.
        val wrongSeqOpening = schedIn.copy(seq = 4)
        val seqReducer = persona.core.domain.ContinuityReducer()
        seqReducer.latest(listOf(ownerIn, ownerOut, bgFold), history = "h1", toSeq = 6, hasMore = false)
        seqReducer.push(listOf(wrongSeqOpening), history = "h1", fromSeq = 4, toSeq = 6, moreAfter = false)
        assertTrue("Mismatched seq must keep fold:s3 closed", seqReducer.items.any { it.id == "fold:s3" })

        val seqStore = persona.core.domain.lines.LineStore()
        seqStore.replace(listOf(ownerIn, ownerOut, bgFold).map(::toLine))
        seqStore.merge(listOf(wrongSeqOpening).map(::toLine))
        assertTrue("LineStore mismatched seq must keep fold:s3 closed", seqStore.items.any { it.id == "fold:s3" })

        // 5. P2-2 (ContinuityReducer.kt:382 / Web withoutFolded & mergeBatch boundaries):
        //    A background fold spanning a real owner user message must never delete that owner message or hide its reply.
        val midOwner = Item("u5", 5, role = "user", kind = "text", text = "Owner follow-up inside span")
        val midOwnerReply = Item("a6", 6, role = "assistant", kind = "text", text = "Answer to owner follow-up")
        val spanningBgFold = serverFoldItem("fold:s3", seq = 3, throughSeq = 6, category = BackgroundFoldCategories.SCHEDULED_TASK)

        val ownerProtectReducer = persona.core.domain.ContinuityReducer()
        ownerProtectReducer.latest(
            listOf(ownerIn, ownerOut, schedIn, midOwner, midOwnerReply),
            history = "h1", toSeq = 6, hasMore = true,
        )
        ownerProtectReducer.older(listOf(ownerIn, ownerOut, spanningBgFold), hasMore = false)
        assertTrue("Real owner message u5 must never be deleted by spanning bg fold", ownerProtectReducer.items.any { it.id == "u5" })
        assertTrue("Reply a6 after real owner boundary u5 must never be deleted", ownerProtectReducer.items.any { it.id == "a6" })

        val ownerProtectStore = persona.core.domain.lines.LineStore()
        ownerProtectStore.replace(listOf(ownerIn, ownerOut, schedIn, midOwner, midOwnerReply).map(::toLine))
        ownerProtectStore.merge(listOf(ownerIn, ownerOut, spanningBgFold).map(::toLine))
        assertTrue("LineStore must keep real owner message u5", ownerProtectStore.items.any { it.id == "u5" })
        assertTrue("LineStore must keep reply a6 after u5", ownerProtectStore.items.any { it.id == "a6" })

        // Also check bare-tail replay clipping at a real owner boundary inside a closed background fold.
        val clipReducer = persona.core.domain.ContinuityReducer()
        clipReducer.latest(listOf(ownerIn, ownerOut, spanningBgFold, midOwner), history = "h1", toSeq = 6, hasMore = false)
        clipReducer.push(listOf(midOwnerReply), history = "h1", fromSeq = 6, toSeq = 6, moreAfter = false)
        assertTrue("Bare tail a6 after real owner boundary u5 must not be dropped", clipReducer.items.any { it.id == "a6" })

        val clipStore = persona.core.domain.lines.LineStore()
        clipStore.replace(listOf(ownerIn, ownerOut, spanningBgFold, midOwner).map(::toLine))
        clipStore.merge(listOf(midOwnerReply).map(::toLine))
        assertTrue("LineStore bare tail a6 after u5 must not be dropped", clipStore.items.any { it.id == "a6" })
    }
}
