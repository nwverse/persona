package persona.feature.settings

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.LiveRegionMode
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.liveRegion
import androidx.compose.ui.semantics.semantics
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import kotlinx.coroutines.launch
import persona.core.contracts.UIPlacementAccess
import persona.core.contracts.UIPlacementBatchEdit
import persona.core.contracts.UIPlacementEditResult
import persona.core.contracts.UIPlacementEditor
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementClearTimelineOverride
import persona.core.contracts.generated.UIPlacementOp
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetTimelinePosition
import persona.core.contracts.generated.UIPlacementSetTimelineScene
import persona.core.contracts.generated.UIPlacementTakeOverTimeline
import persona.core.contracts.generated.UIPlacementTimelineBucket
import persona.core.contracts.generated.UIPlacementTimelineClassID
import persona.core.contracts.generated.UIPlacementTimelineDisclosure
import persona.core.contracts.generated.UIPlacementTimelineGrouping
import persona.core.contracts.generated.UIPlacementTimelineLeaf
import persona.core.contracts.generated.UIPlacementTimelinePosition
import persona.core.contracts.generated.UIPlacementTimelineStyle
import persona.core.designsystem.GroupPosition
import persona.core.designsystem.JAction
import persona.core.designsystem.JActionSheet
import persona.core.designsystem.JCheckbox
import persona.core.designsystem.JDialog
import persona.core.designsystem.JGroupItem
import persona.core.designsystem.JNotice
import persona.core.designsystem.JRow
import persona.core.designsystem.LocalWindowLayout
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Status
import persona.core.designsystem.Tokens
import persona.core.domain.tasks.effectiveTimelineBucket
import persona.core.moduleapi.UIPlacementFormFactor

private val TimelineGlobalScope = UIPlacementScope("global")
private val TimelineNarrowScopes = listOf(
    UIPlacementScope("compact"),
    UIPlacementScope("regular"),
    UIPlacementScope("android:compact"),
    UIPlacementScope("android:regular"),
)

private sealed interface TimelineEditingTarget {
    data class ClassPosition(val classId: UIPlacementTimelineClassID) : TimelineEditingTarget
    data object Disclosure : TimelineEditingTarget
    data object Grouping : TimelineEditingTarget
    data object Style : TimelineEditingTarget
}

private data class PendingTimelineTakeover(
    val title: String,
    val beforeLabel: String,
    val afterLabel: String,
    val operations: List<UIPlacementOp>,
)

private data class InactiveTimelineChoice(
    val key: String,
    val classId: UIPlacementTimelineClassID? = null,
    val position: UIPlacementTimelinePosition? = null,
    val disclosure: UIPlacementTimelineDisclosure? = null,
    val grouping: UIPlacementTimelineGrouping? = null,
    val style: UIPlacementTimelineStyle? = null,
)

/**
 * Native Android timeline layout editor (#37328).
 *
 * Visible only when the Hub negotiates `ui_placements_timeline_v2` and advertises a timeline recommendation catalog.
 * On the first edit while `layout.timeline.adopted` is not yet true, a confirmation dialog explains that the public
 * timeline layout applies to all assistants, previews the pending edit and any inactive saved choices, and submits
 * `take_over_timeline` as the first operation followed by the edit in one atomic PATCH.
 */
@Composable
fun TimelinePlacementSettings(
    editor: UIPlacementEditor,
    collapsible: Boolean = true,
) {
    val state = key(editor) { editor.state.collectAsStateWithLifecycle().value }
    val snapshot = state.snapshot ?: return
    val timelineRec = snapshot.recommendation.timeline ?: return
    if (!snapshot.timelineV2) return

    val catalog = remember(timelineRec) {
        timelineRec.catalog.filter { entry ->
            "android" in entry.hosts && entry.classId !is UIPlacementTimelineClassID.Unknown
        }
    }
    val disclosures = remember(timelineRec) {
        timelineRec.disclosures.filter { it !is UIPlacementTimelineDisclosure.Unknown }
    }
    val groupings = remember(timelineRec) {
        timelineRec.groupings.filter { it !is UIPlacementTimelineGrouping.Unknown }
    }
    val styles = remember(timelineRec) {
        timelineRec.styles.filter { it !is UIPlacementTimelineStyle.Unknown }
    }
    if (catalog.isEmpty() && disclosures.isEmpty() && groupings.isEmpty() && styles.isEmpty()) return

    val form = if (LocalWindowLayout.current.regular) UIPlacementFormFactor.Regular else UIPlacementFormFactor.Compact
    val formScope = UIPlacementScope(if (form == UIPlacementFormFactor.Regular) "regular" else "compact")
    val scopeChain = remember(form) {
        listOf(form.clientScope, formScope, TimelineGlobalScope)
    }

    val title = stringResource(R.string.settings_layout_timeline_title)
    if (collapsible && !PlacementDisclosure(title)) return

    val adopted = snapshot.layout.timeline?.adopted == true
    val effectiveBucket = remember(snapshot, scopeChain) {
        effectiveTimelineBucket(snapshot.effectiveTimeline, scopeChain)
    }
    val effectivePositions = remember(snapshot, catalog, effectiveBucket) {
        resolveDisplayedPositions(snapshot, catalog, effectiveBucket)
    }
    val effectiveDisclosure = remember(snapshot, effectiveBucket) {
        effectiveBucket?.initialDisclosure
            ?: recommendedSceneBucket(snapshot, scopeChain)?.initialDisclosure
            ?: UIPlacementTimelineDisclosure.Collapsed
    }
    val effectiveGrouping = remember(snapshot, effectiveBucket) {
        effectiveBucket?.grouping
            ?: recommendedSceneBucket(snapshot, scopeChain)?.grouping
            ?: UIPlacementTimelineGrouping.Single
    }
    val effectiveStyle = remember(snapshot, effectiveBucket) {
        effectiveBucket?.style
            ?: recommendedSceneBucket(snapshot, scopeChain)?.style
            ?: UIPlacementTimelineStyle.Card
    }
    val inactiveChoices = remember(snapshot, adopted) {
        if (adopted) emptyList() else collectInactiveTimelineChoices(snapshot)
    }

    val coroutineScope = rememberCoroutineScope()
    var editing by remember(editor, form) { mutableStateOf<TimelineEditingTarget?>(null) }
    var pendingTakeover by remember(editor, form) { mutableStateOf<PendingTimelineTakeover?>(null) }
    var keepInactive by remember(pendingTakeover) { mutableStateOf(false) }
    var saving by remember(editor) { mutableStateOf(false) }
    var result by remember(editor) { mutableStateOf<UIPlacementEditResult?>(null) }
    val ready = state.access == UIPlacementAccess.Ready && !saving

    fun submitOperations(operations: List<UIPlacementOp>) {
        val preview = editor.state.value.snapshot ?: return
        if (!ready || saving || operations.isEmpty()) return
        saving = true
        result = null
        coroutineScope.launch {
            try {
                result = editor.edit(preview, UIPlacementBatchEdit(operations))
            } finally {
                saving = false
            }
        }
    }

    fun requestEdit(
        label: String,
        beforeLabel: String,
        afterLabel: String,
        operations: List<UIPlacementOp>,
    ) {
        if (!ready || operations.isEmpty()) return
        if (!adopted) {
            pendingTakeover = PendingTimelineTakeover(label, beforeLabel, afterLabel, operations)
        } else {
            submitOperations(operations)
        }
    }

    val resetOps = remember(snapshot, adopted, form) {
        if (!adopted) emptyList() else buildTimelineSectionResetOps(snapshot, form.clientScope)
    }

    Column {
        Text(
            stringResource(R.string.settings_layout_timeline_hint),
            style = PersonaTheme.type.callout,
            color = PersonaTheme.palette.ink2,
        )
        val status = when {
            saving || state.access == UIPlacementAccess.Saving -> R.string.settings_layout_saving
            state.access == UIPlacementAccess.Loading -> R.string.settings_layout_loading
            state.access == UIPlacementAccess.Unsupported -> R.string.settings_layout_unsupported
            state.access == UIPlacementAccess.ReadOnly -> R.string.settings_layout_read_only
            state.access == UIPlacementAccess.Unavailable -> R.string.settings_layout_unavailable
            result == UIPlacementEditResult.Conflict -> R.string.settings_layout_conflict
            result == UIPlacementEditResult.Failed -> R.string.settings_layout_failed
            else -> null
        }
        if (status != null) {
            Spacer(Modifier.height(Tokens.Space.s))
            val feedback = Modifier.semantics { liveRegion = LiveRegionMode.Polite }
            if (status == R.string.settings_layout_unavailable) {
                JNotice(
                    stringResource(status),
                    feedback,
                    status = Status.Offline,
                    actionLabel = stringResource(R.string.settings_retry_read),
                    onAction = editor::refresh,
                )
            } else {
                Text(stringResource(status), feedback, style = PersonaTheme.type.callout, color = PersonaTheme.palette.ink2)
            }
        }

        val stacked = LocalDensity.current.fontScale >= 1.3f
        val sceneRows = buildList {
            if (disclosures.isNotEmpty()) add(TimelineEditingTarget.Disclosure)
            if (groupings.isNotEmpty()) add(TimelineEditingTarget.Grouping)
            if (styles.isNotEmpty()) add(TimelineEditingTarget.Style)
        }
        val totalRows = sceneRows.size + catalog.size + if (resetOps.isNotEmpty()) 1 else 0
        if (totalRows > 0) Spacer(Modifier.height(Tokens.Space.s))

        var rowIndex = 0
        sceneRows.forEach { target ->
            val currentIndex = rowIndex++
            val rowTitle = when (target) {
                TimelineEditingTarget.Disclosure -> stringResource(R.string.settings_layout_timeline_leaf_disclosure)
                TimelineEditingTarget.Grouping -> stringResource(R.string.settings_layout_timeline_leaf_grouping)
                TimelineEditingTarget.Style -> stringResource(R.string.settings_layout_timeline_leaf_style)
                is TimelineEditingTarget.ClassPosition -> ""
            }
            val rowValue = when (target) {
                TimelineEditingTarget.Disclosure -> timelineDisclosureLabel(effectiveDisclosure)
                TimelineEditingTarget.Grouping -> timelineGroupingLabel(effectiveGrouping)
                TimelineEditingTarget.Style -> timelineStyleLabel(effectiveStyle)
                is TimelineEditingTarget.ClassPosition -> ""
            }
            JGroupItem(GroupPosition.of(currentIndex, totalRows)) {
                JRow(
                    rowTitle,
                    value = rowValue.takeUnless { stacked },
                    subtitle = rowValue.takeIf { stacked },
                    titleLines = Int.MAX_VALUE,
                    enabled = ready,
                    onClick = { editing = target },
                )
            }
        }

        catalog.forEach { entry ->
            val currentIndex = rowIndex++
            key(entry.classId.raw) {
                val position = effectivePositions[entry.classId] ?: entry.defaultPosition
                val rowTitle = timelineEditableClassLabel(entry.classId)
                val rowValue = timelineEditablePositionLabel(position)
                JGroupItem(GroupPosition.of(currentIndex, totalRows)) {
                    JRow(
                        rowTitle,
                        value = rowValue.takeUnless { stacked },
                        subtitle = rowValue.takeIf { stacked },
                        titleLines = Int.MAX_VALUE,
                        enabled = ready,
                        onClick = { editing = TimelineEditingTarget.ClassPosition(entry.classId) },
                    )
                }
            }
        }

        if (resetOps.isNotEmpty()) {
            JGroupItem(GroupPosition.of(rowIndex, totalRows)) {
                JRow(
                    stringResource(R.string.settings_layout_restore_section),
                    titleLines = 2,
                    enabled = ready,
                    chevron = false,
                    onClick = { submitOperations(resetOps) },
                )
            }
        }
    }

    val activeTarget = editing
    if (activeTarget != null && ready) {
        when (activeTarget) {
            is TimelineEditingTarget.ClassPosition -> {
                val classId = activeTarget.classId
                val classTitle = timelineEditableClassLabel(classId)
                val currentPosition = effectivePositions[classId] ?: UIPlacementTimelinePosition.Outside
                val currentLabel = timelineEditablePositionLabel(currentPosition)
                val overrideScopes = timelinePositionOverrideScopes(snapshot, classId)
                val insideLabel = timelineEditablePositionLabel(UIPlacementTimelinePosition.Inside)
                val outsideLabel = timelineEditablePositionLabel(UIPlacementTimelinePosition.Outside)
                JActionSheet(
                    title = classTitle,
                    onDismiss = { editing = null },
                    multilineActions = true,
                    actions = buildList {
                        for ((choice, label) in listOf(
                            UIPlacementTimelinePosition.Inside to insideLabel,
                            UIPlacementTimelinePosition.Outside to outsideLabel,
                        )) {
                            add(
                                JAction(
                                    label,
                                    checked = currentPosition == choice,
                                    enabled = currentPosition != choice || (adopted && overrideScopes.isNotEmpty()),
                                    onClick = {
                                        val ops = buildTimelinePositionOps(snapshot, classId, choice)
                                        requestEdit(classTitle, currentLabel, label, ops)
                                    },
                                ),
                            )
                        }
                        if (adopted) {
                            add(
                                JAction(
                                    stringResource(R.string.settings_layout_restore),
                                    enabled = overrideScopes.isNotEmpty(),
                                    separatorBefore = true,
                                    onClick = {
                                        val clears = overrideScopes.map { scope ->
                                            UIPlacementClearTimelineOverride(
                                                scope = scope,
                                                leaf = UIPlacementTimelineLeaf.Position,
                                                classId = classId,
                                            )
                                        }
                                        submitOperations(clears)
                                    },
                                ),
                            )
                        }
                    },
                )
            }

            TimelineEditingTarget.Disclosure -> {
                val sheetTitle = stringResource(R.string.settings_layout_timeline_leaf_disclosure)
                val currentLabel = timelineDisclosureLabel(effectiveDisclosure)
                val hasOverride = hasTimelineSceneOverride(snapshot, form.clientScope, UIPlacementTimelineLeaf.InitialDisclosure)
                val choiceLabels = disclosures.map { it to timelineDisclosureLabel(it) }
                JActionSheet(
                    title = sheetTitle,
                    onDismiss = { editing = null },
                    multilineActions = true,
                    actions = buildList {
                        choiceLabels.forEach { (choice, label) ->
                            add(
                                JAction(
                                    label,
                                    checked = effectiveDisclosure == choice,
                                    enabled = effectiveDisclosure != choice || (adopted && hasOverride),
                                    onClick = {
                                        val op = UIPlacementSetTimelineScene(
                                            scope = form.clientScope,
                                            initialDisclosure = choice,
                                        )
                                        requestEdit(sheetTitle, currentLabel, label, listOf(op))
                                    },
                                ),
                            )
                        }
                        if (adopted) {
                            add(
                                JAction(
                                    stringResource(R.string.settings_layout_restore),
                                    enabled = hasOverride,
                                    separatorBefore = true,
                                    onClick = {
                                        submitOperations(
                                            listOf(
                                                UIPlacementClearTimelineOverride(
                                                    scope = form.clientScope,
                                                    leaf = UIPlacementTimelineLeaf.InitialDisclosure,
                                                ),
                                            ),
                                        )
                                    },
                                ),
                            )
                        }
                    },
                )
            }

            TimelineEditingTarget.Grouping -> {
                val sheetTitle = stringResource(R.string.settings_layout_timeline_leaf_grouping)
                val currentLabel = timelineGroupingLabel(effectiveGrouping)
                val hasOverride = hasTimelineSceneOverride(snapshot, form.clientScope, UIPlacementTimelineLeaf.Grouping)
                val choiceLabels = groupings.map { it to timelineGroupingLabel(it) }
                JActionSheet(
                    title = sheetTitle,
                    onDismiss = { editing = null },
                    multilineActions = true,
                    actions = buildList {
                        choiceLabels.forEach { (choice, label) ->
                            add(
                                JAction(
                                    label,
                                    checked = effectiveGrouping == choice,
                                    enabled = effectiveGrouping != choice || (adopted && hasOverride),
                                    onClick = {
                                        val op = UIPlacementSetTimelineScene(
                                            scope = form.clientScope,
                                            grouping = choice,
                                        )
                                        requestEdit(sheetTitle, currentLabel, label, listOf(op))
                                    },
                                ),
                            )
                        }
                        if (adopted) {
                            add(
                                JAction(
                                    stringResource(R.string.settings_layout_restore),
                                    enabled = hasOverride,
                                    separatorBefore = true,
                                    onClick = {
                                        submitOperations(
                                            listOf(
                                                UIPlacementClearTimelineOverride(
                                                    scope = form.clientScope,
                                                    leaf = UIPlacementTimelineLeaf.Grouping,
                                                ),
                                            ),
                                        )
                                    },
                                ),
                            )
                        }
                    },
                )
            }

            TimelineEditingTarget.Style -> {
                val sheetTitle = stringResource(R.string.settings_layout_timeline_leaf_style)
                val currentLabel = timelineStyleLabel(effectiveStyle)
                val hasOverride = hasTimelineSceneOverride(snapshot, form.clientScope, UIPlacementTimelineLeaf.Style)
                val choiceLabels = styles.map { it to timelineStyleLabel(it) }
                JActionSheet(
                    title = sheetTitle,
                    onDismiss = { editing = null },
                    multilineActions = true,
                    actions = buildList {
                        choiceLabels.forEach { (choice, label) ->
                            add(
                                JAction(
                                    label,
                                    checked = effectiveStyle == choice,
                                    enabled = effectiveStyle != choice || (adopted && hasOverride),
                                    onClick = {
                                        val op = UIPlacementSetTimelineScene(
                                            scope = form.clientScope,
                                            style = choice,
                                        )
                                        requestEdit(sheetTitle, currentLabel, label, listOf(op))
                                    },
                                ),
                            )
                        }
                        if (adopted) {
                            add(
                                JAction(
                                    stringResource(R.string.settings_layout_restore),
                                    enabled = hasOverride,
                                    separatorBefore = true,
                                    onClick = {
                                        submitOperations(
                                            listOf(
                                                UIPlacementClearTimelineOverride(
                                                    scope = form.clientScope,
                                                    leaf = UIPlacementTimelineLeaf.Style,
                                                ),
                                            ),
                                        )
                                    },
                                ),
                            )
                        }
                    },
                )
            }
        }
    }

    val pending = pendingTakeover
    if (pending != null) {
        JDialog(
            onDismiss = { if (!saving) pendingTakeover = null },
            title = stringResource(R.string.settings_layout_timeline_takeover_title),
            text = stringResource(R.string.settings_layout_timeline_takeover_body),
            content = {
                Column(
                    Modifier.fillMaxWidth().heightIn(max = Tokens.Size.box280)
                        .verticalScroll(rememberScrollState()),
                ) {
                    Text(
                        stringResource(
                            R.string.settings_layout_timeline_takeover_preview,
                            pending.title,
                            pending.beforeLabel,
                            pending.afterLabel,
                        ),
                        style = PersonaTheme.type.callout,
                        color = PersonaTheme.palette.ink,
                    )
                    if (inactiveChoices.isNotEmpty()) {
                        Spacer(Modifier.height(Tokens.Space.m))
                        Text(
                            stringResource(
                                R.string.settings_layout_timeline_takeover_inactive_heading,
                                inactiveChoices.size,
                            ),
                            style = PersonaTheme.type.callout,
                            color = PersonaTheme.palette.ink2,
                        )
                        Spacer(Modifier.height(Tokens.Space.s))
                        inactiveChoices.forEach { item ->
                            val summary = inactiveChoiceSummary(item)
                            Text(
                                summary,
                                style = PersonaTheme.type.callout,
                                color = PersonaTheme.palette.ink2,
                            )
                        }
                        Spacer(Modifier.height(Tokens.Space.s))
                        JGroupItem(GroupPosition.Single) {
                            JRow(
                                stringResource(R.string.settings_layout_timeline_takeover_keep_inactive),
                                modifier = Modifier.testTag("timeline-keep-inactive-row"),
                                titleLines = 2,
                                chevron = false,
                                role = Role.Checkbox,
                                enabled = !saving,
                                onClick = { if (!saving) keepInactive = !keepInactive },
                                trailing = {
                                    JCheckbox(
                                        keepInactive,
                                        null,
                                        enabled = !saving,
                                        modifier = Modifier.testTag("timeline-keep-inactive-checkbox"),
                                    )
                                },
                            )
                        }
                    }
                }
            },
            confirm = stringResource(R.string.settings_layout_timeline_takeover_confirm) to {
                val preview = editor.state.value.snapshot
                if (preview != null && !saving) {
                    val takeover = UIPlacementTakeOverTimeline(
                        revision = preview.layout.revision,
                        recommendationDigest = preview.recommendation.digest,
                        keepInactiveChoices = if (inactiveChoices.isEmpty()) null else keepInactive,
                    )
                    val ops = listOf(takeover) + pending.operations
                    pendingTakeover = null
                    submitOperations(ops)
                }
            },
            confirmEnabled = !saving,
            confirmLoading = saving,
        )
    }
}

private fun resolveDisplayedPositions(
    snapshot: UIPlacementSnapshot,
    catalog: List<persona.core.contracts.generated.UIPlacementTimelineCatalogEntry>,
    effectiveBucket: UIPlacementTimelineBucket?,
): Map<UIPlacementTimelineClassID, UIPlacementTimelinePosition> {
    val result = LinkedHashMap<UIPlacementTimelineClassID, UIPlacementTimelinePosition>()
    for (item in catalog) {
        result[item.classId] = item.defaultPosition
    }
    for (entry in effectiveBucket?.entries.orEmpty()) {
        val position = entry.position
        if (position != null && position !is UIPlacementTimelinePosition.Unknown) {
            result[entry.classId] = position
        }
    }
    return result
}

private fun recommendedSceneBucket(
    snapshot: UIPlacementSnapshot,
    scopeChain: List<UIPlacementScope>,
): UIPlacementTimelineBucket? {
    val baseline = snapshot.recommendation.timeline?.baseline.orEmpty()
    for (scope in scopeChain) {
        val bucket = baseline.firstOrNull { it.scope == scope }
        if (bucket != null) return bucket
    }
    return null
}

private fun collectInactiveTimelineChoices(snapshot: UIPlacementSnapshot): List<InactiveTimelineChoice> {
    val overrides = snapshot.layout.timeline?.overrides.orEmpty()
    return buildList {
        for (bucket in overrides) {
            bucket.entries.orEmpty().forEach { entry ->
                val position = entry.position
                if (position != null && position !is UIPlacementTimelinePosition.Unknown) {
                    add(
                        InactiveTimelineChoice(
                            key = "${bucket.scope.raw}:${entry.classId.raw}",
                            classId = entry.classId,
                            position = position,
                        ),
                    )
                }
            }
            bucket.initialDisclosure?.takeIf { it !is UIPlacementTimelineDisclosure.Unknown }?.let {
                add(InactiveTimelineChoice(key = "${bucket.scope.raw}:disclosure", disclosure = it))
            }
            bucket.grouping?.takeIf { it !is UIPlacementTimelineGrouping.Unknown }?.let {
                add(InactiveTimelineChoice(key = "${bucket.scope.raw}:grouping", grouping = it))
            }
            bucket.style?.takeIf { it !is UIPlacementTimelineStyle.Unknown }?.let {
                add(InactiveTimelineChoice(key = "${bucket.scope.raw}:style", style = it))
            }
        }
    }
}

private fun timelinePositionOverrideScopes(
    snapshot: UIPlacementSnapshot,
    classId: UIPlacementTimelineClassID,
): List<UIPlacementScope> {
    val scopes = listOf(TimelineGlobalScope) + TimelineNarrowScopes
    return scopes.filter { scope ->
        snapshot.layout.timeline?.overrides.orEmpty().any { bucket ->
            bucket.scope == scope && bucket.entries.orEmpty().any { it.classId == classId && it.position != null }
        }
    }
}

private fun buildTimelinePositionOps(
    snapshot: UIPlacementSnapshot,
    classId: UIPlacementTimelineClassID,
    position: UIPlacementTimelinePosition,
): List<UIPlacementOp> = buildList {
    add(
        UIPlacementSetTimelinePosition(
            scope = TimelineGlobalScope,
            classId = classId,
            position = position,
        ),
    )
    // Clear any narrower per-form/per-client override so the global position takes effect immediately.
    for (scope in TimelineNarrowScopes) {
        val hasShadow = snapshot.layout.timeline?.overrides.orEmpty().any { bucket ->
            bucket.scope == scope && bucket.entries.orEmpty().any { it.classId == classId && it.position != null }
        }
        if (hasShadow) {
            add(
                UIPlacementClearTimelineOverride(
                    scope = scope,
                    leaf = UIPlacementTimelineLeaf.Position,
                    classId = classId,
                ),
            )
        }
    }
}

private fun hasTimelineSceneOverride(
    snapshot: UIPlacementSnapshot,
    scope: UIPlacementScope,
    leaf: UIPlacementTimelineLeaf,
): Boolean {
    val bucket = snapshot.layout.timeline?.overrides.orEmpty().firstOrNull { it.scope == scope } ?: return false
    return when (leaf) {
        UIPlacementTimelineLeaf.InitialDisclosure -> bucket.initialDisclosure != null
        UIPlacementTimelineLeaf.Grouping -> bucket.grouping != null
        UIPlacementTimelineLeaf.Style -> bucket.style != null
        else -> false
    }
}

private fun buildTimelineSectionResetOps(
    snapshot: UIPlacementSnapshot,
    clientScope: UIPlacementScope,
): List<UIPlacementOp> {
    val overrides = snapshot.layout.timeline?.overrides.orEmpty()
    val scopesToClear = listOf(TimelineGlobalScope, clientScope) + TimelineNarrowScopes
    val seen = LinkedHashSet<Triple<UIPlacementScope, UIPlacementTimelineLeaf, UIPlacementTimelineClassID?>>()
    return buildList {
        for (bucket in overrides) {
            if (bucket.scope !in scopesToClear) continue
            for (entry in bucket.entries.orEmpty()) {
                if (entry.position != null) {
                    val key = Triple(bucket.scope, UIPlacementTimelineLeaf.Position, entry.classId)
                    if (seen.add(key)) {
                        add(
                            UIPlacementClearTimelineOverride(
                                scope = bucket.scope,
                                leaf = UIPlacementTimelineLeaf.Position,
                                classId = entry.classId,
                            ),
                        )
                    }
                }
            }
            if (bucket.scope == clientScope) {
                if (bucket.initialDisclosure != null) {
                    val key = Triple(bucket.scope, UIPlacementTimelineLeaf.InitialDisclosure, null)
                    if (seen.add(key)) {
                        add(UIPlacementClearTimelineOverride(scope = bucket.scope, leaf = UIPlacementTimelineLeaf.InitialDisclosure))
                    }
                }
                if (bucket.grouping != null) {
                    val key = Triple(bucket.scope, UIPlacementTimelineLeaf.Grouping, null)
                    if (seen.add(key)) {
                        add(UIPlacementClearTimelineOverride(scope = bucket.scope, leaf = UIPlacementTimelineLeaf.Grouping))
                    }
                }
                if (bucket.style != null) {
                    val key = Triple(bucket.scope, UIPlacementTimelineLeaf.Style, null)
                    if (seen.add(key)) {
                        add(UIPlacementClearTimelineOverride(scope = bucket.scope, leaf = UIPlacementTimelineLeaf.Style))
                    }
                }
            }
        }
    }
}

@Composable
private fun inactiveChoiceSummary(item: InactiveTimelineChoice): String = when {
    item.classId != null && item.position != null ->
        "${timelineEditableClassLabel(item.classId)}: ${timelineEditablePositionLabel(item.position)}"
    item.disclosure != null ->
        "${stringResource(R.string.settings_layout_timeline_leaf_disclosure)}: ${timelineDisclosureLabel(item.disclosure)}"
    item.grouping != null ->
        "${stringResource(R.string.settings_layout_timeline_leaf_grouping)}: ${timelineGroupingLabel(item.grouping)}"
    item.style != null ->
        "${stringResource(R.string.settings_layout_timeline_leaf_style)}: ${timelineStyleLabel(item.style)}"
    else -> item.key
}

@Composable
private fun timelineEditablePositionLabel(position: UIPlacementTimelinePosition): String = when (position) {
    UIPlacementTimelinePosition.Inside -> stringResource(R.string.settings_layout_timeline_position_inside)
    UIPlacementTimelinePosition.Outside -> stringResource(R.string.settings_layout_timeline_position_outside)
    is UIPlacementTimelinePosition.Unknown -> position.raw
}

@Composable
private fun timelineDisclosureLabel(value: UIPlacementTimelineDisclosure): String = when (value) {
    UIPlacementTimelineDisclosure.Collapsed -> stringResource(R.string.settings_layout_timeline_disclosure_collapsed)
    UIPlacementTimelineDisclosure.Expanded -> stringResource(R.string.settings_layout_timeline_disclosure_expanded)
    is UIPlacementTimelineDisclosure.Unknown -> value.raw
}

@Composable
private fun timelineGroupingLabel(value: UIPlacementTimelineGrouping): String = when (value) {
    UIPlacementTimelineGrouping.Adjacent -> stringResource(R.string.settings_layout_timeline_grouping_adjacent)
    UIPlacementTimelineGrouping.SameClass -> stringResource(R.string.settings_layout_timeline_grouping_same_class)
    UIPlacementTimelineGrouping.Single -> stringResource(R.string.settings_layout_timeline_grouping_single)
    is UIPlacementTimelineGrouping.Unknown -> value.raw
}

@Composable
private fun timelineStyleLabel(value: UIPlacementTimelineStyle): String = when (value) {
    UIPlacementTimelineStyle.Compact -> stringResource(R.string.settings_layout_timeline_style_compact)
    UIPlacementTimelineStyle.Card -> stringResource(R.string.settings_layout_timeline_style_card)
    is UIPlacementTimelineStyle.Unknown -> value.raw
}

@Composable
private fun timelineEditableClassLabel(classId: UIPlacementTimelineClassID): String {
    val res = when (classId) {
        UIPlacementTimelineClassID.Supervision -> R.string.settings_layout_timeline_class_supervision
        UIPlacementTimelineClassID.ConversationRelay -> R.string.settings_layout_timeline_class_conversation_relay
        UIPlacementTimelineClassID.PatrolFollowup -> R.string.settings_layout_timeline_class_patrol_followup
        UIPlacementTimelineClassID.ScheduledTask -> R.string.settings_layout_timeline_class_scheduled_task
        UIPlacementTimelineClassID.SettledDispatch -> R.string.settings_layout_timeline_class_settled_dispatch
        UIPlacementTimelineClassID.SettledApproval -> R.string.settings_layout_timeline_class_settled_approval
        UIPlacementTimelineClassID.InboxAutoForward -> R.string.settings_layout_timeline_class_inbox_auto_forward
        UIPlacementTimelineClassID.ExtensionInfo -> R.string.settings_layout_timeline_class_extension_info
        UIPlacementTimelineClassID.TaskDoneNotice -> R.string.settings_layout_timeline_class_task_done_notice
        UIPlacementTimelineClassID.AutoRollover -> R.string.settings_layout_timeline_class_auto_rollover
        UIPlacementTimelineClassID.TodayBriefing -> R.string.settings_layout_timeline_class_today_briefing
        UIPlacementTimelineClassID.ActiveTaskCard -> R.string.settings_layout_timeline_class_active_task_card
        UIPlacementTimelineClassID.AnsweredReceipt -> R.string.settings_layout_timeline_class_answered_receipt
        UIPlacementTimelineClassID.DraftSuggestion -> R.string.settings_layout_timeline_class_draft_suggestion
        UIPlacementTimelineClassID.DynamicViewReport -> R.string.settings_layout_timeline_class_dynamic_view_report
        UIPlacementTimelineClassID.CompactionRecap -> R.string.settings_layout_timeline_class_compaction_recap
        UIPlacementTimelineClassID.ModeChange -> R.string.settings_layout_timeline_class_mode_change
        UIPlacementTimelineClassID.DeviceHandoff -> R.string.settings_layout_timeline_class_device_handoff
        is UIPlacementTimelineClassID.Unknown -> null
    }
    return if (res != null) {
        stringResource(res)
    } else {
        classId.raw.split('_', '-').joinToString(" ") { part ->
            part.replaceFirstChar { character ->
                if (character.isLowerCase()) character.titlecase() else character.toString()
            }
        }
    }
}
