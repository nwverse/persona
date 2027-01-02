package persona.core.domain

import persona.core.contracts.Item
import persona.core.domain.tasks.canHideBackgroundReplay
import persona.core.domain.tasks.realOwnerBoundaries

/**
 * iOS continuity rules from spec/fixtures/continuity and ChatStore.apply/merge/replace.
 *
 * [covered] starts at zero (not -1). A push continuing from zero establishes a baseline;
 * a later push without a baseline waits for backlog, then requests reload if [loadedOnce].
 * Cache restoration does not count as backlog. Only backlog sets [loadedOnce]; [replace]
 * deliberately preserves it. A changed history clears items, coverage and pagination before
 * accepting a self-contained page or requesting reload for a continuing batch.
 *
 * A repeated full item replaces the old copy as on iOS; changed folds replace the work they cover.
 * Opened-fold and promotion retention matches `ChatStore.opened` and `ChatStore.retainingPromotion`.
 * Callers serialize access and execute effects outside this reducer (see [ContinuitySync]).
 */
class ContinuityReducer {
    enum class Gap { None, Fill, Reload }

    data class PushResult(
        val reloadLatest: Boolean = false,
        val fillGap: Boolean = false,
        val moreAfter: Boolean = false,
    )

    private val byId = LinkedHashMap<String, Item>()
    private val backgroundFoldIds = HashSet<String>()
    private val cachedPromotionIds = mutableSetOf<String>()
    private val opened = mutableMapOf<String, Item>()
    private var ordered: List<Item>? = null
    var history: String? = null
        private set
    var covered: Int = 0
        private set
    /**
     * Stable persisted watermark when a live synthetic projection inflated [covered] (`to_seq`) past durable history.
     * Always strictly less than [covered] when present; null means [covered] itself is committed.
     */
    var committedToSeq: Int? = null
        private set
    /**
     * End of the last capped page of an incremental re-read that started at or below [committedToSeq]: the next page
     * continuing from it still re-reads the uncommitted tail.
     */
    private var rereadThrough: Int? = null
    /** Cursor safe for incremental catch-up (`after_seq`) and reconnect (`since_seq`). */
    val stableCovered: Int get() = committedToSeq?.coerceAtMost(covered) ?: covered
    /** Null means no accepted pagination information, including after a history reset. */
    var hasMore: Boolean? = null
        private set
    var loadedOnce: Boolean = false
        private set
    val firstSeq: Int? get() = byId.values.minOfOrNull { it.seq }
    val items: List<Item>
        get() = ordered ?: byId.values.sortedWith(compareBy<Item> { it.seq }.thenBy { part(it.id) }).also { ordered = it }

    /** Restores cached state without treating the cache as a received backlog. */
    fun restore(items: List<Item>, history: String?, covered: Int, hasMore: Boolean? = null, loadedOnce: Boolean = false) {
        byId.clear()
        backgroundFoldIds.clear()
        opened.clear()
        ordered = null
        cachedPromotionIds.clear()
        for (item in items) {
            if (item.supervisionUser == true) cachedPromotionIds += item.id
            byId[item.id] = item
            if (item.isBackgroundFold()) backgroundFoldIds += item.id else backgroundFoldIds -= item.id
        }
        this.history = history
        this.covered = covered.coerceAtLeast(0)
        this.committedToSeq = null
        this.rereadThrough = null
        this.hasMore = hasMore
        this.loadedOnce = loadedOnce
    }

    private fun updateCommitted(committed: Int?, authoritativeTail: Boolean) {
        committedToSeq = when {
            committed != null && committed >= 0 && committed < covered -> committed
            committed != null -> null
            authoritativeTail -> null
            else -> committedToSeq?.takeIf { it < covered }
        }
        if (committedToSeq == null) rereadThrough = null
    }

    private fun dropUncommittedTail(committedFloor: Int, upperInclusive: Int?) {
        val it = byId.entries.iterator()
        while (it.hasNext()) {
            val item = it.next().value
            if (item.seq > committedFloor && (upperInclusive == null || item.seq <= upperInclusive)) {
                it.remove()
                backgroundFoldIds.remove(item.id)
                ordered = null
            }
        }
        val openedIt = opened.entries.iterator()
        while (openedIt.hasNext()) {
            val fold = openedIt.next().value
            val foldEnd = fold.fold?.throughSeq ?: fold.seq
            if (foldEnd > committedFloor && (upperInclusive == null || fold.seq <= upperInclusive)) {
                openedIt.remove()
            }
        }
    }

    /**
     * Initial backlog: merges adjacent/overlapping pages, replaces distant cache, marks loaded.
     * Reload callers must use [replace] to discard a hole while retaining overtaking pushes.
     */
    fun latest(items: List<Item>, history: String?, toSeq: Int?, hasMore: Boolean? = null, committedToSeq: Int? = null) {
        applyInner(items, history, toSeq = toSeq, backlog = true, hasMore = hasMore,
            committedToSeq = committedToSeq, authoritativeTail = true)
    }

    /**
     * Source-compatible push adapter. Pass backlog and nullable hasMore from the envelope.
     * moreAfter is actionable only when the resulting gap is Fill; before the first backlog
     * it cannot bypass the baseline gate, and a legacy capped batch requests reload instead.
     */
    fun push(items: List<Item>, history: String?, fromSeq: Int?, toSeq: Int?, moreAfter: Boolean,
             backlog: Boolean = false, hasMore: Boolean? = null, committedToSeq: Int? = null): PushResult {
        val gap = apply(items, history, fromSeq, toSeq, backlog, hasMore, moreAfter, committedToSeq)
        return PushResult(gap == Gap.Reload, gap == Gap.Fill, moreAfter && gap == Gap.Fill)
    }

    /**
     * Source-compatible catch-up adapter; omitted fromSeq assumes a request after current covered.
     * False means reload. New callers should use [apply] to retain the full gap decision and
     * pass the response's actual fromSeq, including null for legacy hubs.
     */
    fun newer(items: List<Item>, history: String?, toSeq: Int?, fromSeq: Int? = stableCovered,
              moreAfter: Boolean = false, committedToSeq: Int? = null): Boolean =
        apply(items, history, fromSeq, toSeq, moreAfter = moreAfter, committedToSeq = committedToSeq) != Gap.Reload

    fun apply(items: List<Item>, history: String? = null, fromSeq: Int? = null, toSeq: Int? = null,
              backlog: Boolean = false, hasMore: Boolean? = null, moreAfter: Boolean = false,
              committedToSeq: Int? = null): Gap =
        applyInner(items, history, fromSeq, toSeq, backlog, hasMore, moreAfter, committedToSeq, authoritativeTail = false)

    private fun applyInner(
        items: List<Item>,
        history: String? = null,
        fromSeq: Int? = null,
        toSeq: Int? = null,
        backlog: Boolean = false,
        hasMore: Boolean? = null,
        moreAfter: Boolean = false,
        committedToSeq: Int? = null,
        authoritativeTail: Boolean = false,
    ): Gap {
        if (history != null && this.history != null && history != this.history) {
            restore(emptyList(), history, 0)
            if (fromSeq != null && fromSeq > 0) return Gap.Reload
        }
        if (history != null) this.history = history
        if (toSeq == null) {
            merge(items, backlog, hasMore)
            covered = maxOf(covered, byId.values.maxOfOrNull { it.seq } ?: 0)
            updateCommitted(committedToSeq, authoritativeTail)
            return if (moreAfter) Gap.Reload else Gap.None
        }
        if (fromSeq != null) {
            // Incremental read anchored at or before an uncommitted synthetic watermark whose complete answer
            // ends below the inflated covered means the live tail shrank on persistence: reload cleanly.
            val prevCommitted = this.committedToSeq
            if (prevCommitted != null && fromSeq <= prevCommitted && !moreAfter && toSeq < covered) {
                return Gap.Reload
            }
            // A read that starts at or below the uncommitted watermark (or continues such a read page by page) is the
            // complete answer for (fromSeq, toSeq]. Synthetic items in that range that it no longer carries were
            // replaced on persistence, often by the same line under a new id: drop them before merging by id, or the
            // old projection stays beside the persisted copy.
            val reread = prevCommitted?.takeIf { (fromSeq <= it || rereadThrough == fromSeq) && items.isNotEmpty() }
            if (reread != null) dropUncommittedTail(maxOf(reread, fromSeq), toSeq)
            merge(items, backlog, hasMore)
            if (covered == 0 && fromSeq > 0) return if (loadedOnce) Gap.Reload else Gap.None
            if (fromSeq > covered) return Gap.Fill
            covered = maxOf(covered, toSeq)
            if (reread != null) rereadThrough = if (moreAfter) toSeq else null
            // A complete re-read reaching the tip settles the watermark: what it says about committed_to_seq
            // (including saying nothing, which means the tail is persisted) replaces the old one.
            val settles = reread != null && !moreAfter && toSeq >= covered
            updateCommitted(committedToSeq, authoritativeTail || settles)
            return if (moreAfter) Gap.Fill else Gap.None
        }
        if (covered > 0 && items.firstOrNull()?.seq?.let { it.toLong() > covered.toLong() + 1 } == true) {
            replace(items, history, toSeq, hasMore ?: true, committedToSeq)
            if (backlog) loadedOnce = true
            return Gap.None
        }
        val prevCommitted = this.committedToSeq
        if (authoritativeTail && prevCommitted != null) {
            val disjoint = toSeq < prevCommitted || items.firstOrNull()?.seq?.let { it.toLong() > prevCommitted.toLong() + 1 } == true
            if (disjoint) {
                replace(items, history, toSeq, hasMore ?: true, committedToSeq)
                if (backlog) loadedOnce = true
                return Gap.None
            }
            val shrank = toSeq < covered
            if (items.isNotEmpty() || toSeq <= prevCommitted) {
                dropUncommittedTail(prevCommitted, if (shrank) null else toSeq)
            }
            merge(items, backlog, hasMore)
            covered = if (shrank) toSeq else maxOf(covered, toSeq)
            updateCommitted(committedToSeq, authoritativeTail = true)
            return Gap.None
        }
        merge(items, backlog, hasMore)
        covered = maxOf(covered, toSeq)
        updateCommitted(committedToSeq, authoritativeTail)
        return Gap.None
    }

    /**
     * Reload completion keeps same-history pushes strictly past toSeq, but does not claim
     * coverage through them. Unlike [latest], this does not change [loadedOnce].
     */
    fun replace(items: List<Item>, history: String?, toSeq: Int?, hasMore: Boolean, committedToSeq: Int? = null) {
        val sameHistory = history == null || history == this.history
        val syntheticShrank = this.committedToSeq != null && toSeq != null && toSeq < covered
        val keep = if (sameHistory && !syntheticShrank)
            byId.values.filter { toSeq != null && it.seq > toSeq } else emptyList()
        byId.clear()
        backgroundFoldIds.clear()
        opened.clear()
        ordered = null
        rereadThrough = null
        this.hasMore = hasMore
        if (history != null) this.history = history
        merge(items)
        merge(keep)
        covered = toSeq ?: (byId.values.maxOfOrNull { it.seq } ?: 0)
        updateCommitted(committedToSeq, authoritativeTail = true)
    }

    /** Older pages set pagination directly without changing history, coverage or loadedOnce. */
    fun older(items: List<Item>, hasMore: Boolean? = null) {
        if (hasMore != null) this.hasMore = hasMore
        merge(items)
    }

    /** Publish accumulated range pages together, discarding fold placeholders in the response. */
    fun unfold(fold: Item, work: List<Item>) {
        val retained = byId.remove(fold.id) ?: return
        backgroundFoldIds.remove(fold.id)
        opened[fold.id] = retained
        ordered = null
        merge(work.filter { it.kind != "fold" })
    }

    private fun Item.promoted(): Item {
        val f = fold
        // Already promoted: the same value, without a copy of every promoted item on every merge.
        if (supervisionUser == true && (f == null || f.supervisionUser == true)) return this
        return copy(supervisionUser = true, fold = f?.copy(supervisionUser = true))
    }

    /**
     * Keeps at most [limit] of the newest items, for a chat nobody is looking at (#21189). Older items go as if never
     * loaded: [hasMore] becomes true, so paging back reads them again, while history, coverage and [loadedOnce] stay and
     * pushes and catch-up continue where they were. The cut never splits items sharing a seq (one transcript line) and
     * never falls inside a fold's range, collapsed or opened, so a page read back joins the window without a hole and an
     * opened fold's work stays whole. Returns whether anything was dropped.
     */
    fun trimOlder(limit: Int): Boolean {
        require(limit > 0)
        if (byId.size <= limit) return false
        val sorted = items
        var start = sorted.size - limit
        while (true) {
            while (start > 0 && sorted[start - 1].seq == sorted[start].seq) start--
            if (start == 0) return false
            val first = sorted[start]
            // A fold before the cut whose range reaches the first kept item, still in the list or opened.
            val spanning = (0 until start).firstOrNull { sorted[it].folds(first) }
                ?: opened.values.filter { it.folds(first) }.minOfOrNull { fold -> sorted.indexOfFirst { !it.before(fold) } }
                    ?.takeIf { it in 0 until start }
                ?: break
            start = spanning
        }
        val first = sorted[start]
        for (index in 0 until start) {
            val droppedId = sorted[index].id
            byId.remove(droppedId)
            backgroundFoldIds.remove(droppedId)
        }
        // An opened fold wholly before the cut lost its work: a page that brings it back shows it folded again.
        opened.values.removeAll { it.before(first) && !it.folds(first) }
        ordered = null
        hasMore = true
        return true
    }

    private fun Item.before(other: Item): Boolean = seq < other.seq || seq == other.seq && part(id) < part(other.id)

    /**
     * Runs on every page and push, so it never copies the whole chat: a long session holds thousands of items and a copy
     * per fold or work item of a batch ran the heap out (#21189). The effect is the same as copying, promoting and
     * filtering in place: [retain] never changes an id or seq, and the two removal passes remove disjoint kinds.
     */
    private fun merge(new: List<Item>, backlog: Boolean = false, hasMore: Boolean? = null) {
        val paging = hasMore != null && backlog
        val firstBefore = if (paging) byId.values.minOfOrNull { it.seq } else null
        // Promotion evidence from every copy (kept, opened and new); an id the cache marked is promoted once more.
        val promotedIDs = HashSet<String>(cachedPromotionIds)
        cachedPromotionIds.clear()
        val promotedFolds = ArrayList<Item>()
        val promotedWork = ArrayList<Item>()
        fun note(item: Item) {
            if (item.supervisionUser != true && item.fold?.supervisionUser != true) return
            if (item.supervisionUser == true) promotedIDs += item.id
            if (item.fold != null) promotedFolds += item
            if (item.isWork() && !item.isBackgroundFold()) promotedWork += item
        }
        byId.values.forEach(::note)
        opened.values.forEach(::note)
        new.forEach(::note)
        val promoting = promotedIDs.isNotEmpty() || promotedFolds.isNotEmpty() || promotedWork.isNotEmpty()
        fun retain(item: Item): Item {
            if (!promoting) return item
            val keep = promotedIDs.contains(item.id) ||
                item.isWork() && !item.isBackgroundFold() && promotedFolds.any { it.folds(item) } ||
                item.kind == "fold" && promotedWork.any { item.folds(it) }
            return if (keep) item.promoted() else item
        }
        if (promoting) for (entry in byId.entries) entry.setValue(retain(entry.value))
        val promoted = LinkedHashMap<String, Item>()
        new.forEach { promoted[it.id] = retain(it) }
        val fresh = promoted.values
        fun isStillOpen(item: Item): Boolean {
            if (item.kind != "fold") return false
            val previous = opened[item.id]?.fold ?: return false
            val current = item.fold ?: return false
            return current.throughSeq < previous.throughSeq ||
                current.throughSeq == previous.throughSeq && part(current.throughId) <= part(previous.throughId)
        }
        val batchWork = fresh.filter { it.isWork() && it.kind != "fold" }
        val hasBgFolds = backgroundFoldIds.isNotEmpty() || fresh.any { it.isBackgroundFold() }
        val ownerBoundaries = if (hasBgFolds) realOwnerBoundaries(byId.values + fresh) else emptyList()
        fun Item.isSafeBgFold(): Boolean = isBackgroundFold() && ownerBoundaries.none { folds(it) }
        val safeIncomingBg = if (hasBgFolds) {
            fresh.filter { item ->
                item.isSafeBgFold() && !isStillOpen(item) && !item.hasOpeningIn(promoted::get) &&
                    byId[item.id]?.fold != item.fold
            }
        } else emptyList()
        fun Item.hasSurvivingOldOpening(): Boolean {
            if (!id.startsWith("fold:")) return false
            val opening = byId[id.removePrefix("fold:")] ?: return false
            return opening.seq == seq && safeIncomingBg.none { it.folds(opening) }
        }
        fun Item.canKeepIncomingBgFold(): Boolean =
            !hasOpeningIn(promoted::get) && (isSafeBgFold() || !hasSurvivingOldOpening())
        // The server names a background fold after its opening input (web turns.ts mergeBatch). A bare tail replay
        // without that opening input is not an expansion: keep the background fold closed and drop the covered tail so
        // it never becomes an orphan reply to the preceding turn.
        val closedIncomingBg = fresh.filter { item ->
            item.isBackgroundFold() && !isStillOpen(item) && item.canKeepIncomingBgFold()
        }
        val closedExistingBg = if (backgroundFoldIds.isEmpty()) emptyList() else backgroundFoldIds.mapNotNull { id ->
            val old = byId[id] ?: return@mapNotNull null
            if (!old.hasOpeningIn(promoted::get) && closedIncomingBg.none { it.id == old.id }) old else null
        }
        val closedBg = if (closedIncomingBg.isEmpty()) closedExistingBg
        else if (closedExistingBg.isEmpty()) closedIncomingBg
        else closedIncomingBg + closedExistingBg
        fun Item.clipsBeforeOwner(target: Item): Boolean =
            folds(target) && ownerBoundaries.none { u -> folds(u) && comparePos(u, target) <= 0 }
        val incoming = fresh.filter { item ->
            if (isStillOpen(item)) return@filter false
            if (item.kind == "fold") {
                if (item.isBackgroundFold()) item.canKeepIncomingBgFold()
                else batchWork.none { item.folds(it) } &&
                    closedBg.none { it.id != item.id && it.coversFold(item) && it.clipsBeforeOwner(item) }
            } else {
                !(closedBg.isNotEmpty() && closedBg.any { it.clipsBeforeOwner(item) } && canHideBackgroundReplay(item))
            }
        }
        val incomingWork = incoming.filter { it.isWork() && it.kind != "fold" }
        val folds = incoming.filter { it.kind == "fold" && byId[it.id]?.fold != it.fold }
        // Mirror Web withoutFolded: a background fold spanning a real owner user boundary never discards kept items.
        val safeBgFolds = if (hasBgFolds) folds.filter { it.isSafeBgFold() } else emptyList()
        val hasOpeningExpansion = backgroundFoldIds.isNotEmpty() && backgroundFoldIds.any { id ->
            byId[id]?.hasOpeningIn(promoted::get) == true
        }
        // Changed folds replace the work they cover, and new work replaces the folds covering it: one pass, no copy.
        if (folds.isNotEmpty() || incomingWork.isNotEmpty() || hasOpeningExpansion) {
            val olds = byId.values.iterator()
            while (olds.hasNext()) {
                val old = olds.next()
                val covered = if (old.kind == "fold") {
                    if (old.isBackgroundFold()) {
                        old.hasOpeningIn(promoted::get) ||
                            safeBgFolds.any { it.id != old.id && it.coversFold(old) }
                    } else {
                        incomingWork.any { old.folds(it) } ||
                            safeBgFolds.any { it.id != old.id && it.coversFold(old) }
                    }
                } else {
                    folds.any { fold -> !fold.isBackgroundFold() && fold.folds(old) && old.isWork() } ||
                        safeBgFolds.any { fold -> fold.folds(old) }
                }
                if (covered) {
                    olds.remove()
                    backgroundFoldIds.remove(old.id)
                    ordered = null
                }
            }
        }
        for (item in incoming) {
            if (byId[item.id] != item) ordered = null
            byId[item.id] = item
            if (item.isBackgroundFold()) backgroundFoldIds += item.id else backgroundFoldIds -= item.id
        }
        if (paging) {
            val existingFirst = firstBefore ?: incoming.firstOrNull()?.seq
            val reachesStart = incoming.minOfOrNull { it.seq }?.let { it <= (existingFirst ?: it) } ?: false
            if ((!loadedOnce || byId.size <= new.size) && (hasMore == true || reachesStart)) this.hasMore = hasMore
        }
        if (backlog) loadedOnce = true
    }

    private fun Item.isBackgroundFold(): Boolean = kind == "fold" && fold?.scope == "background"

    private fun Item.hasOpeningIn(lookup: (String) -> Item?): Boolean {
        if (!id.startsWith("fold:")) return false
        val opening = lookup(id.removePrefix("fold:")) ?: return false
        return opening.seq == seq
    }

    private fun comparePos(a: Item, b: Item): Int =
        if (a.seq == b.seq) part(a.id).compareTo(part(b.id)) else a.seq.compareTo(b.seq)

    private fun Item.isWork(): Boolean = when (kind) {
        "thinking", "tool_use", "tool_result", "fold" -> true
        // A fold range can contain Codex commentary; assistant text outside that range is the final answer.
        "text" -> role == "assistant"
        "image" -> toolUseId != null
        else -> false
    }

    private fun Item.folds(other: Item): Boolean {
        val range = fold ?: return false
        return (other.seq > seq || other.seq == seq && part(other.id) >= part(id)) &&
            (other.seq < range.throughSeq || other.seq == range.throughSeq && part(other.id) <= part(range.throughId))
    }

    private fun Item.coversFold(inner: Item): Boolean {
        val outerRange = fold ?: return false
        val innerRange = inner.fold ?: return false
        return comparePos(this, inner) <= 0 &&
            (outerRange.throughSeq > innerRange.throughSeq ||
                outerRange.throughSeq == innerRange.throughSeq && part(outerRange.throughId) >= part(innerRange.throughId))
    }

    private fun part(id: String): Int = id.substringAfterLast('#', "").toIntOrNull() ?: 0
}
