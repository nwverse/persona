package persona.feature.chat

import kotlin.random.Random
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import persona.core.contracts.SessionKey

/**
 * What opens by itself in the main chat, and what only the user's hand opens (#17100, #51926, #52029): cards that wait on entering or come
 * later, of which nothing says yet whether they belong here, until that is known one way or the other; cards that are answered; the user
 * who opens one, folds the stack, closes the tray, or leaves and comes back. Seeded sequences drive the tray's and the stack's own state
 * the way the page does. A failure prints its seed and a sequence cut down to the steps that matter.
 */
class NeedsYouOpeningModelTest {
    private enum class Op { Known, Unknown, Visible, Hidden, Answered, OpenOne, Fold, Tray, CloseTray, Enter }
    private data class Step(val op: Op, val pick: Int) { override fun toString() = "$op($pick)" }

    private class ShownCache : DecisionShownCache {
        val shown = ArrayList<String>()
        override fun unshown(session: SessionKey, ids: List<String>) = ids.filterNot(shown::contains)
        override fun markShown(session: SessionKey, ids: List<String>) { shown += ids }
    }

    private class Page(private val seen: MutableMap<String, Int>) {
        private val cache = ShownCache()
        /** The cards that wait, and whether it is known that they belong here. */
        private val cards = LinkedHashMap<String, Boolean>()
        private var number = 0

        private var tray = AssistantTrayState()
        private var stack = ToDecideState()
        private var auto = ToDecideAutoShow(MAIN, stack, cache)
        private val opened = HashSet<String>()
        private var heard: Pair<Set<String>, Boolean>? = null

        // What happened since the page was entered.
        /** Of the cards that waited then, those nothing was known of; null once it is decided about them. */
        private var awaited: Set<String>? = null
        private var openings = 0
        private var folded = false

        private val withheld get() = cards.filterValues { !it }.keys - opened
        private fun note(what: String) { seen.merge(what, 1, Int::plus) }
        private fun next(known: Boolean) { cards["c${++number}"] = known }

        /** Null, or what is wrong after [step]. */
        fun play(step: Step?): String? {
            val trayBefore = tray.expanded
            val openBefore = stack.isOpen(cards.keys.toList(), withheld)
            val shownBefore = cache.shown.toList()
            val unknown = cards.filterValues { !it }.keys.toList()
            var byHand = false
            val pick = step?.pick ?: 0
            when (step?.op) {
                null, Op.Enter -> {
                    tray = AssistantTrayState(); stack = ToDecideState(); auto = ToDecideAutoShow(MAIN, stack, cache)
                    opened.clear(); heard = null; openings = 0; folded = false
                    awaited = cards.filterValues { !it }.keys.toSet()
                }
                Op.Known -> next(true)
                Op.Unknown -> next(false)
                Op.Visible -> if (unknown.isNotEmpty()) cards[unknown[pick % unknown.size]] = true
                Op.Hidden -> if (unknown.isNotEmpty()) cards -= unknown[pick % unknown.size]
                Op.Answered -> if (cards.isNotEmpty()) cards -= cards.keys.elementAt(pick % cards.size)
                // As a row's Review does, and the folded card without words: the tray goes, the stack shows this one.
                Op.OpenOne -> if (cards.isNotEmpty()) cards.keys.elementAt(pick % cards.size).let {
                    tray.expanded = null; opened += it; stack.show(cards.keys.toList(), it); byHand = true; folded = false
                }
                Op.Fold -> if (cards.isNotEmpty()) { stack.collapse(cards.keys.toList()); folded = true }
                Op.Tray -> { tray.expanded = AssistantTray.NeedsYou; byHand = true }
                Op.CloseTray -> tray.expanded = null
            }
            val trayAsked = if (step == null || step.op == Op.Enter) null else tray.expanded
            // The page's two effects, run when what they look at has changed.
            val ids = cards.keys.toList()
            val now = withheld to opened.isNotEmpty()
            if (heard != now) { heard = now; tray.entered(autoOpen = true, needsCount = cards.size, asks = ids, withheld = withheld, byHand = opened.isNotEmpty()) }
            auto.onCards(ids, withheld)
            return wrongTray(step, trayAsked) ?: wrongStack(ids, openBefore && step?.op != Op.Enter, shownBefore, byHand).also { if (trayBefore != tray.expanded) note("the tray changed") }
        }

        private fun wrongTray(step: Step?, before: AssistantTray?): String? {
            val opens = before == null && tray.expanded == AssistantTray.NeedsYou
            val entering = step == null || step.op == Op.Enter
            // On entering it opens for any card that is known to belong here, else for the first of the unknown ones to be known to.
            val waiting = awaited
            val wants = when {
                waiting == null || opened.isNotEmpty() -> false
                entering -> cards.values.any { it }
                else -> before == null && waiting.any { cards[it] == true }
            }
            val done = waiting == null || opened.isNotEmpty() || (if (entering) cards.values.any { it } || waiting.isEmpty() else waiting.any { cards[it] == true } || waiting.none { it in cards })
            if (done) awaited = null
            if (opens) { openings++; note(if (entering) "opens on entering" else "opens once it is known") }
            return when {
                opens != wants -> "the tray ${if (opens) "opens" else "stays closed"}"
                openings > 1 -> "the tray opened $openings times since the page was entered"
                else -> null
            }
        }

        private fun wrongStack(ids: List<String>, openBefore: Boolean, shownBefore: List<String>, byHand: Boolean): String? {
            val settled = ids - withheld
            val fresh = settled - shownBefore.toSet()
            val open = ids.isNotEmpty() && stack.isOpen(ids, withheld)
            if (open && !openBefore && !byHand) note("the stack opens")
            if (withheld.isNotEmpty() && !open) note("closed over a card nothing is known of")
            if (folded && fresh.isEmpty()) note("stays folded")
            if (fresh.isNotEmpty()) folded = false
            return when {
                // One the user opened has been shown, also when the page is entered again and nothing is known of it still.
                (cache.shown - shownBefore.toSet()).any { it in withheld } -> "a card counts as shown that nothing is known of"
                !cache.shown.containsAll(settled) -> "a card that belongs here never had its opening: ${settled - cache.shown.toSet()}"
                cache.shown.size != cache.shown.toSet().size -> "a card had two openings"
                fresh.isNotEmpty() && !open -> "the stack stays closed for $fresh"
                open && !openBefore && !byHand && fresh.isEmpty() && settled.isEmpty() -> "the stack opens for cards nothing is known of"
                open && folded -> "the stack opens again after it was folded"
                else -> null
            }
        }
    }

    private fun Random.steps() = List(30) { Step(Op.entries.random(this), nextInt(1_000)) }

    private fun play(steps: List<Step>, seen: MutableMap<String, Int> = HashMap()): String? {
        val page = Page(seen)
        page.play(null)?.let { return "at the start: $it" }
        steps.forEachIndexed { index, step -> page.play(step)?.let { return "after ${index + 1}, $step: $it" } }
        return null
    }

    private fun cutDown(steps: List<Step>): List<Step> {
        var left = steps
        var at = 0
        while (at < left.size) {
            val without = left.filterIndexed { index, _ -> index != at }
            if (play(without) != null) left = without else at++
        }
        return left
    }

    @Test fun onlyWhatIsKnownToBelongHereOpensByItselfAndOnlyOnce() {
        val seen = HashMap<String, Int>()
        for (seed in 1..5_000) {
            val steps = Random(seed).steps()
            val wrong = play(steps, seen) ?: continue
            val short = cutDown(steps)
            fail("seed $seed, $wrong\n$short: ${play(short)}")
        }
        for (what in listOf("opens on entering", "opens once it is known", "the stack opens", "closed over a card nothing is known of", "stays folded", "the tray changed"))
            assertTrue("hardly ever: $what, of $seen", (seen[what] ?: 0) >= 100)
    }

    /** The one that waited alone is known to belong here only after the user went to it: nothing opens over that, then or later. */
    @Test fun aCardOpenedByHandIsNotOpenedForAgain() {
        val tray = AssistantTrayState()
        tray.entered(autoOpen = true, needsCount = 1, asks = listOf("a"), withheld = setOf("a"), byHand = false)
        tray.entered(autoOpen = true, needsCount = 1, asks = listOf("a"), withheld = emptySet(), byHand = true)
        tray.entered(autoOpen = true, needsCount = 2, asks = listOf("a", "b"), withheld = emptySet(), byHand = false)
        assertEquals(null, tray.expanded)
    }

    private companion object { val MAIN = SessionKey("hub", "main") }
}
