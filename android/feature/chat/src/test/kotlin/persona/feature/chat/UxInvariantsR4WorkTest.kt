package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.Item

/**
 * Wave 1 B4c (#40625) Android R4 coverage: main-thread work is bounded and does not grow with chat size or history
 * length. Drives the real [MarkdownPrewarm] split cache from [ChatLiveItems] revisions on a 5000-item history with an
 * instrumented base list: incremental tail streaming must take the history-independent `split(revision)`/`splitLast`
 * path without reading any preceding item, while non-tail changes and revision mismatches still fall back to a full
 * split matching a fresh prewarm.
 */
class UxInvariantsR4WorkTest {
    /**
     * A base list that records every indexed read, so a linear prefix scan cannot pass unnoticed. The history is
     * 5000 preceding items plus the streaming last reply.
     */
    private class InstrumentedItems(private val inner: List<Item>) : AbstractList<Item>() {
        var prefixReads = 0
        var lastReads = 0
        var totalReads = 0

        override val size: Int get() = inner.size

        override fun get(index: Int): Item {
            totalReads++
            if (index == inner.size - 1) lastReads++ else prefixReads++
            return inner[index]
        }

        fun resetReads() {
            prefixReads = 0
            lastReads = 0
            totalReads = 0
        }
    }

    private fun history(): MutableList<Item> = buildList {
        for (i in 1..5000) {
            if (i % 5 == 0) add(Item("u$i", i, role = "user", kind = "text", text = "Question $i"))
            else add(Item("a$i", i, role = "assistant", kind = "text", text = "Reply $i with **markdown** and `code`."))
        }
        add(Item("a-last", 5001, role = "assistant", kind = "text", text = "Streaming reply"))
    }.toMutableList()

    @Test fun tailStreamingThroughRevisionRevisionsReadsNoPrefixItems() {
        val base = InstrumentedItems(history())
        val live = ChatLiveItems(base)
        val prewarm = MarkdownPrewarm(limit = 80)
        val firstRevision = live.revisions.value
        assertTrue("the first revision is structural", firstRevision.structural)

        val first = prewarm.split(firstRevision)
        val firstAll = first.first + first.second
        assertTrue("prewarm is bounded by the reply limit", firstAll.size <= 80)
        assertEquals("Streaming reply", firstAll.first { it.key.startsWith("a-last/") }.text)

        // Each delta is a text-only revision of the last item: split(revision) must use splitLast, whose contract
        // relies on the structural generation proving every earlier item unchanged. A full split(items) would scan
        // all 5000 preceding items, so zero prefix reads is a deterministic work bound no timing or size helps.
        var expectedText = "Streaming reply"
        repeat(5) { delta ->
            expectedText += " and delta ${delta + 1}"
            live.updateText("a-last", ChatTextUpdate(expectedText, streaming = true))
            val revision = live.revisions.value
            assertTrue("delta ${delta + 1} is text-only on the last item", revision.lastTextOnly)
            assertEquals("delta ${delta + 1} keeps the structural generation", firstRevision.structureGeneration, revision.structureGeneration)
            base.resetReads()
            val next = prewarm.split(revision)
            assertEquals("delta ${delta + 1} skips the 5000-item prefix", 0, base.prefixReads)
            assertTrue("delta ${delta + 1} reads only a bounded number of base items: ${base.totalReads}", base.totalReads <= 4)
            assertTrue("delta ${delta + 1} still reads the tail", base.lastReads > 0)
            val nextAll = next.first + next.second
            assertEquals("delta ${delta + 1} keeps the reply set", firstAll.size, nextAll.size)
            assertEquals("delta ${delta + 1} text", expectedText, nextAll.first { it.key.startsWith("a-last/") }.text)
            val firstOthers = firstAll.filterNot { it.key.startsWith("a-last/") }
            val nextOthers = nextAll.filterNot { it.key.startsWith("a-last/") }
            assertEquals(firstOthers.size, nextOthers.size)
            for (i in firstOthers.indices) assertSame("delta ${delta + 1}: unchanged reply $i is not re-split", firstOthers[i], nextOthers[i])
        }

        // Non-tail change: the revision is not lastTextOnly, so split(revision) falls back to split(items). The result
        // must match a fresh prewarm of the current complete-text items (the changed earlier reply is re-split).
        live.updateText("a4998", ChatTextUpdate("Edited earlier reply with **markdown** and `code`.", streaming = false))
        val nonTailRevision = live.revisions.value
        assertTrue("a non-tail change is not lastTextOnly", !nonTailRevision.lastTextOnly)
        base.resetReads()
        val afterNonTail = prewarm.split(nonTailRevision)
        assertTrue("non-tail fallback compares the prefix", base.prefixReads > 0)
        val currentAfterNonTail = live.currentItems()
        assertEquals(
            "non-tail fallback matches a fresh split",
            splitAfresh(currentAfterNonTail, 80).let { it.first.map(MarkdownText::text) + it.second.map(MarkdownText::text) to it.first.map(MarkdownText::key) + it.second.map(MarkdownText::key) },
            afterNonTail.let { it.first.map(MarkdownText::text) + it.second.map(MarkdownText::text) to it.first.map(MarkdownText::key) + it.second.map(MarkdownText::key) },
        )
        val nonTailAll = afterNonTail.first + afterNonTail.second
        assertEquals("Edited earlier reply with **markdown** and `code`.", nonTailAll.first { it.key.startsWith("a4998/") }.text)

        // Revision mismatch: a consumer that has not processed this structural generation cannot take splitLast, even
        // though the revision itself is a text-only tail revision. It must fall back to split(items) and match fresh.
        live.updateText("a-last", ChatTextUpdate("${expectedText} final", streaming = true))
        val latestRevision = live.revisions.value
        assertTrue("the latest delta is still text-only", latestRevision.lastTextOnly)
        base.resetReads()
        val cold = MarkdownPrewarm(limit = 80)
        val coldSplit = cold.split(latestRevision)
        assertTrue("a cold consumer falls back to the prefix scan", base.prefixReads > 0)
        val current = live.currentItems()
        assertEquals(
            "revision-mismatch fallback matches a fresh split",
            splitAfresh(current, 80).let { it.first.map(MarkdownText::text) + it.second.map(MarkdownText::text) },
            coldSplit.let { it.first.map(MarkdownText::text) + it.second.map(MarkdownText::text) },
        )

        // Structural reset bumps the generation, so the warm prewarm falls back to a full split as well.
        val withNewReply = current + Item("a-new", 5002, role = "assistant", kind = "text", text = "New reply")
        live.reset(withNewReply, emptySet())
        val resetRevision = live.revisions.value
        val afterReset = prewarm.split(resetRevision)
        val resetAll = afterReset.first + afterReset.second
        assertTrue("the structural reset reply is prewarmed", resetAll.any { it.key.startsWith("a-new/") && it.text == "New reply" })
        assertEquals(
            "structural-reset fallback matches a fresh split",
            splitAfresh(withNewReply, 80).let { it.first.map(MarkdownText::text) + it.second.map(MarkdownText::text) },
            resetAll.map(MarkdownText::text),
        )
    }
}
