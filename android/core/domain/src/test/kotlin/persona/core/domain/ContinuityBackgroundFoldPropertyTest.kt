package persona.core.domain

import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Fold
import persona.core.contracts.FoldCategoryCount
import persona.core.contracts.Injected
import persona.core.contracts.Item
import persona.core.contracts.MessageSource
import persona.core.contracts.ModelRefusal
import persona.core.domain.lines.FoldCategory
import persona.core.domain.lines.LineItem
import persona.core.domain.lines.LineStore
import persona.core.domain.tasks.BackgroundFoldCategories
import persona.core.domain.tasks.canHideBackgroundReplay
import persona.core.domain.tasks.realOwnerBoundaries
import kotlin.random.Random

/**
 * Bounded deterministic multi-seed state-machine property tests for [ContinuityReducer.merge] and [LineStore.merge]
 * covering `scope="background"` fold replacement, closed-fold bare-tail replay protection, protected-item retention,
 * inner work-fold absorption, opening-input `seq` matching, real owner-boundary protection, and idempotency
 * (REVIEW.md New-FSM anti-rot).
 */
class ContinuityBackgroundFoldPropertyTest {
    private data class TransitionCoverage(
        var closedBgDroppedRoutineTail: Int = 0,
        var closedBgDroppedInnerWorkFold: Int = 0,
        var closedBgPreservedErrorTail: Int = 0,
        var closedBgPreservedRefusalTail: Int = 0,
        var closedBgPreservedAskUserTail: Int = 0,
        var closedBgPreservedPromotedTail: Int = 0,
        var openingExpandedBgFold: Int = 0,
        var mismatchedSeqKeptFoldClosed: Int = 0,
        var incomingBgAbsorbedInnerWorkFold: Int = 0,
        var incomingBgProtectedOwnerBoundary: Int = 0,
        var closedBgClippedTailAtOwnerBoundary: Int = 0,
    )

    @Test
    fun boundedSeededBackgroundFoldMergeInvariantsHoldForReducerAndLineStore() {
        val coverage = TransitionCoverage()
        for (seed in 1..200) {
            runSeed(seed, steps = 32, coverage = coverage)
        }
        // Anti-vacuity transition coverage gates: every state transition must be exercised across the seeded suite.
        assertTrue("Expected closedBgDroppedRoutineTail > 0", coverage.closedBgDroppedRoutineTail > 0)
        assertTrue("Expected closedBgDroppedInnerWorkFold > 0", coverage.closedBgDroppedInnerWorkFold > 0)
        assertTrue("Expected closedBgPreservedErrorTail > 0", coverage.closedBgPreservedErrorTail > 0)
        assertTrue("Expected closedBgPreservedRefusalTail > 0", coverage.closedBgPreservedRefusalTail > 0)
        assertTrue("Expected closedBgPreservedAskUserTail > 0", coverage.closedBgPreservedAskUserTail > 0)
        assertTrue("Expected closedBgPreservedPromotedTail > 0", coverage.closedBgPreservedPromotedTail > 0)
        assertTrue("Expected openingExpandedBgFold > 0", coverage.openingExpandedBgFold > 0)
        assertTrue("Expected mismatchedSeqKeptFoldClosed > 0", coverage.mismatchedSeqKeptFoldClosed > 0)
        assertTrue("Expected incomingBgAbsorbedInnerWorkFold > 0", coverage.incomingBgAbsorbedInnerWorkFold > 0)
        assertTrue("Expected incomingBgProtectedOwnerBoundary > 0", coverage.incomingBgProtectedOwnerBoundary > 0)
        assertTrue("Expected closedBgClippedTailAtOwnerBoundary > 0", coverage.closedBgClippedTailAtOwnerBoundary > 0)
    }

    private fun runSeed(seed: Int, steps: Int, coverage: TransitionCoverage) {
        val rng = Random(seed * 31_337 + 17)
        val reducer = ContinuityReducer()
        val store = LineStore()

        val initial = generateBatch(rng, existing = emptyList(), allowOwner = true)
        val initialToSeq = initial.maxOfOrNull { it.seq } ?: 0
        reducer.latest(initial, history = "h1", toSeq = initialToSeq, hasMore = true)
        store.merge(initial.map(::toLineItem))
        verifyCoreInvariants("seed=$seed init reducer", reducer.items)
        verifyCoreInvariants("seed=$seed init store", store.items.map { it.item })

        for (step in 1..steps) {
            val beforeReducer = reducer.items
            val beforeStore = store.items.map { it.item }
            val batch = generateBatch(rng, existing = beforeReducer, allowOwner = rng.nextInt(3) != 0)
            val batchById = LinkedHashMap<String, Item>(batch.size).apply { batch.forEach { put(it.id, it) } }
            val ownerIdsBeforeReducer = realOwnerBoundaries(beforeReducer).mapTo(HashSet()) { it.id }
            val ownerIdsBeforeStore = realOwnerBoundaries(beforeStore).mapTo(HashSet()) { it.id }

            val op = rng.nextInt(10)
            val maxSeq = maxOf(reducer.covered, batch.maxOfOrNull { it.seq } ?: 0)
            val mergedWithoutReset = when (op) {
                0, 1, 2, 3 -> {
                    reducer.push(batch, history = "h1", fromSeq = reducer.covered, toSeq = maxSeq, moreAfter = false)
                    store.merge(batch.map(::toLineItem))
                    true
                }
                4, 5, 6 -> {
                    reducer.older(batch, hasMore = rng.nextBoolean())
                    store.merge(batch.map(::toLineItem))
                    true
                }
                7 -> {
                    // Explicit unfold on an existing background or work fold when present.
                    val fold = beforeReducer.filter { it.kind == "fold" }.randomOrNull(rng)
                    if (fold != null) {
                        reducer.unfold(fold, batch)
                        store.unfold(fold.id, batch.map(::toLineItem))
                    } else {
                        reducer.older(batch, hasMore = true)
                        store.merge(batch.map(::toLineItem))
                    }
                    false
                }
                8 -> {
                    // Restore round-trip preserves background fold index and invariants.
                    reducer.restore(beforeReducer, history = "h1", covered = reducer.covered, hasMore = reducer.hasMore, loadedOnce = true)
                    reducer.push(batch, history = "h1", fromSeq = reducer.covered, toSeq = maxSeq, moreAfter = false)
                    store.merge(batch.map(::toLineItem))
                    true
                }
                else -> {
                    // Idempotency probe: LineStore.merge is strictly idempotent in one step; ContinuityReducer.older
                    // is strictly idempotent once single-hop supervisionUser propagation on existing items has settled.
                    val supBefore = beforeReducer.associate { it.id to (it.supervisionUser to it.fold?.supervisionUser) }
                    reducer.older(batch, hasMore = true)
                    val snapAfterFirst = reducer.items.map { it.id }
                    val supAfterFirst = reducer.items.associate { it.id to (it.supervisionUser to it.fold?.supervisionUser) }
                    reducer.older(batch, hasMore = true)
                    val supAfterSecond = reducer.items.associate { it.id to (it.supervisionUser to it.fold?.supervisionUser) }
                    if (supAfterFirst == supAfterSecond && supBefore.all { (k, v) -> supAfterFirst[k] == null || supAfterFirst[k] == v }) {
                        assertEquals(
                            "seed=$seed step=$step ContinuityReducer.older must be idempotent on repeated batch",
                            snapAfterFirst,
                            reducer.items.map { it.id },
                        )
                    }
                    store.merge(batch.map(::toLineItem))
                    val storeAfterFirst = store.items.map { it.id }
                    store.merge(batch.map(::toLineItem))
                    assertEquals(
                        "seed=$seed step=$step LineStore.merge must be idempotent on repeated batch",
                        storeAfterFirst,
                        store.items.map { it.id },
                    )
                    true
                }
            }

            val afterReducer = reducer.items
            val afterStore = store.items.map { it.item }
            val label = "seed=$seed step=$step op=$op"
            verifyCoreInvariants("$label reducer", afterReducer)
            verifyCoreInvariants("$label store", afterStore)

            if (mergedWithoutReset) {
                verifyMergeStepInvariants(
                    label = "$label reducer",
                    before = beforeReducer,
                    batchById = batchById,
                    after = afterReducer,
                    ownerIdsBefore = ownerIdsBeforeReducer,
                    coverage = coverage,
                )
                verifyMergeStepInvariants(
                    label = "$label store",
                    before = beforeStore,
                    batchById = batchById,
                    after = afterStore,
                    ownerIdsBefore = ownerIdsBeforeStore,
                    coverage = null,
                )
            }
        }
    }

    private fun verifyCoreInvariants(label: String, items: List<Item>) {
        // 1. Unique IDs and strict (seq, part) monotonicity.
        val ids = HashSet<String>(items.size)
        for (i in items.indices) {
            val cur = items[i]
            assertTrue("$label duplicate id ${cur.id}", ids.add(cur.id))
            if (i > 0) {
                val prev = items[i - 1]
                assertTrue(
                    "$label out of order: ${prev.id}@${prev.seq} before ${cur.id}@${cur.seq}",
                    comparePos(prev, cur) <= 0,
                )
            }
        }
        // 2. A closed scope="background" fold fold:<id> never coexists with its own opening input at the same seq.
        val byId = items.associateBy { it.id }
        for (item in items) {
            if (item.isBgFold() && item.id.startsWith("fold:")) {
                val opening = byId[item.id.removePrefix("fold:")]
                if (opening != null && !isOwnMessage(opening)) {
                    assertTrue(
                        "$label closed bg fold ${item.id}@${item.seq} must not coexist with same-seq opening ${opening.id}@${opening.seq}",
                        opening.seq != item.seq,
                    )
                }
            }
        }
    }

    private fun verifyMergeStepInvariants(
        label: String,
        before: List<Item>,
        batchById: Map<String, Item>,
        after: List<Item>,
        ownerIdsBefore: Set<String>,
        coverage: TransitionCoverage?,
    ) {
        val afterById = after.associateBy { it.id }
        val beforeById = before.associateBy { it.id }
        val ownerBoundaries = realOwnerBoundaries(before + batchById.values)

        // 1. Real owner messages already present before a merge are NEVER deleted by any incoming background fold.
        for (ownerId in ownerIdsBefore) {
            val replacedByWithdrawn = batchById[ownerId]?.withdrawn == true
            if (!replacedByWithdrawn) {
                assertTrue("$label real owner message $ownerId was deleted", ownerId in afterById)
            }
        }

        // 2. Protected bare tails in the incoming batch are NEVER dropped by closed background folds.
        val closedBgAfter = after.filter { it.isBgFold() }
        for (incoming in batchById.values) {
            if (incoming.kind == "fold") continue
            val coveredByClosed = closedBgAfter.any { it.covers(incoming) }
            if (coveredByClosed && !canHideBackgroundReplay(incoming) && !incoming.isBgOpeningFor(closedBgAfter)) {
                val retained = incoming.id in afterById
                // Note: a plain background user input overwritten/covered by a safe incoming background fold in the
                // same batch may still be present if not a work tail; specifically assert protected tails stay present.
                if (incoming.isError == true || incoming.modelRefusal != null ||
                    incoming.supervisionUser == true || incoming.toolName?.endsWith("ask_user") == true ||
                    incoming.toolName?.endsWith("notify_user") == true || incoming.toolName?.endsWith("urgent_call") == true
                ) {
                    assertTrue("$label protected tail ${incoming.id} must not be dropped", retained)
                }
            }
        }

        // 3. Record transition coverage metrics (for anti-vacuity gates).
        if (coverage == null) return
        val existingBgBefore = before.filter { it.isBgFold() }
        val incomingBg = batchById.values.filter { it.isBgFold() }
        val incomingWorkFolds = batchById.values.filter { it.kind == "fold" && !it.isBgFold() }

        for (oldFold in existingBgBefore) {
            val openId = oldFold.id.removePrefix("fold:")
            val candidate = batchById[openId]
            if (oldFold.id.startsWith("fold:") && candidate != null) {
                if (candidate.seq == oldFold.seq && oldFold.id !in afterById && openId in afterById) {
                    coverage.openingExpandedBgFold++
                } else if (candidate.seq != oldFold.seq && oldFold.id in afterById) {
                    coverage.mismatchedSeqKeptFoldClosed++
                }
            }
        }
        for (bg in incomingBg) {
            if (before.any { it.kind == "fold" && !it.isBgFold() && bg.covers(it) && it.id !in afterById }) {
                coverage.incomingBgAbsorbedInnerWorkFold++
            }
            if (ownerBoundaries.any { bg.covers(it) && it.id in beforeById && it.id in afterById }) {
                coverage.incomingBgProtectedOwnerBoundary++
            }
        }
        for (wf in incomingWorkFolds) {
            if (closedBgAfter.any { it.id != wf.id && it.covers(wf) } && wf.id !in afterById) {
                coverage.closedBgDroppedInnerWorkFold++
            }
        }
        for (item in batchById.values) {
            if (item.kind == "fold") continue
            val coveringBg = closedBgAfter.firstOrNull { it.covers(item) } ?: continue
            if (canHideBackgroundReplay(item)) {
                val blockedByOwner = ownerBoundaries.any { u -> coveringBg.covers(u) && comparePos(u, item) <= 0 }
                if (blockedByOwner && item.id in afterById) {
                    coverage.closedBgClippedTailAtOwnerBoundary++
                } else if (!blockedByOwner && item.id !in afterById) {
                    coverage.closedBgDroppedRoutineTail++
                }
            } else if (item.id in afterById) {
                when {
                    item.isError == true -> coverage.closedBgPreservedErrorTail++
                    item.modelRefusal != null -> coverage.closedBgPreservedRefusalTail++
                    item.toolName?.endsWith("ask_user") == true -> coverage.closedBgPreservedAskUserTail++
                    item.supervisionUser == true -> coverage.closedBgPreservedPromotedTail++
                }
            }
        }
    }

    private fun generateBatch(rng: Random, existing: List<Item>, allowOwner: Boolean): List<Item> {
        val count = rng.nextInt(1, 9)
        val out = ArrayList<Item>(count)
        val existingBg = existing.filter { it.isBgFold() }
        repeat(count) {
            val pick = rng.nextInt(20)
            val seq = rng.nextInt(1, 24)
            val part = rng.nextInt(0, 3)
            val baseId = if (part == 0) "m$seq" else "m$seq#$part"
            val item = when {
                // Deliberately target an existing background fold (either matching opening, mismatched seq, inner work fold, or bare tail)
                existingBg.isNotEmpty() && pick in 0..7 -> {
                    val target = existingBg.random(rng)
                    val endSeq = target.fold!!.throughSeq
                    val tailSeq = if (endSeq > target.seq) rng.nextInt(target.seq + 1, endSeq + 1) else target.seq
                    val openId = target.id.removePrefix("fold:")
                    when (pick) {
                        0 -> Item(
                            openId, target.seq, role = "user", kind = "text", text = "Scheduled run $openId",
                            source = MessageSource("scheduled_task", title = "Digest"),
                        )
                        1 -> Item(
                            openId, target.seq + 1, role = "user", kind = "text", text = "Mismatched seq $openId",
                            source = MessageSource("scheduled_task", title = "Digest"),
                        )
                        2 -> Item("tail-a-$tailSeq", tailSeq, role = "assistant", kind = "text", text = "Routine reply")
                        3 -> Item("tail-t-$tailSeq", tailSeq, role = "assistant", kind = "tool_use", toolUseId = "tu$tailSeq", toolName = "Read")
                        4 -> Item(
                            "fold:w$tailSeq", tailSeq, role = "assistant", kind = "fold",
                            fold = Fold(items = 2, tools = 1, throughSeq = endSeq, throughId = target.fold!!.throughId),
                        )
                        5 -> Item("tail-err-$tailSeq", tailSeq, role = "assistant", kind = "text", text = "Failed", isError = true)
                        6 -> when (rng.nextInt(3)) {
                            0 -> Item(
                                "tail-ref-$tailSeq", tailSeq, role = "assistant", kind = "text", text = "Refused",
                                modelRefusal = ModelRefusal(subtype = "policy", category = "safety", explanation = "blocked"),
                            )
                            1 -> Item(
                                "tail-ask-$tailSeq", tailSeq, role = "assistant", kind = "tool_use",
                                toolUseId = "ask$tailSeq", toolName = if (rng.nextBoolean()) "mcp__persona__ask_user" else "ask_user",
                            )
                            else -> Item("tail-sup-$tailSeq", tailSeq, role = "assistant", kind = "text", text = "Promoted", supervisionUser = true)
                        }
                        else -> if (allowOwner) {
                            Item("own-$tailSeq", tailSeq, role = "user", kind = "text", text = "Real owner follow-up")
                        } else {
                            Item("tail-th-$tailSeq", tailSeq, role = "assistant", kind = "thinking", text = "thought")
                        }
                    }
                }
                // Background fold covering a range of seqs (may overlap existing work folds or real owner messages)
                pick in 8..11 -> {
                    val startSeq = rng.nextInt(1, 20)
                    val endSeq = startSeq + rng.nextInt(1, 6)
                    val openId = "bg$startSeq"
                    Item(
                        "fold:$openId", startSeq, role = "assistant", kind = "fold",
                        fold = Fold(
                            items = endSeq - startSeq + 1,
                            throughSeq = endSeq,
                            throughId = "z$endSeq#9",
                            scope = "background",
                            rounds = 1,
                            categories = listOf(FoldCategoryCount(BackgroundFoldCategories.SCHEDULED_TASK, 1)),
                        ),
                    )
                }
                // Ordinary work fold
                pick in 12..13 -> {
                    val endSeq = seq + rng.nextInt(0, 4)
                    Item(
                        "fold:work$seq", seq, role = "assistant", kind = "fold",
                        fold = Fold(items = 2, tools = 1, throughSeq = endSeq, throughId = "z$endSeq#9"),
                    )
                }
                // Real owner message
                pick in 14..15 && allowOwner ->
                    Item("own-$seq", seq, role = "user", kind = "text", text = "Owner question $seq")
                // Background opening input
                pick == 16 ->
                    Item(
                        "bg$seq", seq, role = "user", kind = "text", text = "Background input $seq",
                        source = if (rng.nextBoolean()) MessageSource("scheduled_task", title = "Digest") else null,
                        injected = if (rng.nextBoolean()) Injected("task_notice", "done", "Task") else null,
                    )
                // Assistant reply or work
                pick == 17 ->
                    Item(baseId, seq, role = "assistant", kind = "text", text = "Answer $seq")
                pick == 18 ->
                    Item(baseId, seq, role = "assistant", kind = "tool_use", toolUseId = "tu$seq", toolName = "Read")
                else ->
                    Item(baseId, seq, role = "user", kind = "tool_result", toolUseId = "tu$seq", text = "ok")
            }
            out += item
        }
        return out
    }

    private fun toLineItem(item: Item): LineItem = LineItem(
        item = item,
        fold = item.fold?.let {
            persona.core.domain.lines.Fold(
                items = it.items,
                tools = it.tools,
                thoughts = it.thoughts,
                throughSeq = it.throughSeq,
                throughId = it.throughId,
                scope = it.scope,
                rounds = it.rounds,
                categories = it.categories.map { c -> FoldCategory(c.kind, c.count) },
            )
        },
    )

    private fun Item.isBgFold(): Boolean = kind == "fold" && fold?.scope == "background"

    private fun Item.isBgOpeningFor(bgFolds: List<Item>): Boolean =
        bgFolds.any { it.id == "fold:$id" && it.seq == seq }

    private fun Item.covers(other: Item): Boolean {
        val range = fold ?: return false
        return (other.seq > seq || (other.seq == seq && part(other.id) >= part(id))) &&
            (other.seq < range.throughSeq || (other.seq == range.throughSeq && part(other.id) <= part(range.throughId)))
    }

    private fun comparePos(a: Item, b: Item): Int =
        if (a.seq == b.seq) part(a.id).compareTo(part(b.id)) else a.seq.compareTo(b.seq)

    private fun part(id: String): Int = id.substringAfterLast('#', "").toIntOrNull() ?: 0
}
