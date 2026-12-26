package persona.core.contracts

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** Stack-safety, linear-time and quote-aware matching for internal tag stripping on untrusted text. */
class ProtocolCompatibilityTagSafetyTest {
    @Test fun quotedAttributeTagMatchingIsStackSafeForLargeInputs() {
        val longUnclosed = "<persona-supervision " + "\"a\" ".repeat(7000) + "note=\"unclosed /> owner prose"
        assertTrue(longUnclosed.length >= 24 * 1024)
        assertEquals(longUnclosed, ProtocolCompatibility.stripInternalTags(longUnclosed, ""))
        assertEquals(longUnclosed, ProtocolCompatibility.stripSupervisionTags(longUnclosed, ""))

        val longClosed = "A <persona-supervision " + "k=\"v\" ".repeat(4500) + "/> B"
        assertTrue(longClosed.length >= 24 * 1024)
        val stripped = ProtocolCompatibility.stripInternalTags(longClosed, "")
        assertEquals("A  B", stripped)
        assertFalse(stripped.contains("persona-supervision"))

        val paired = "A <persona-supervision note=\"a > b\">body</persona-supervision> B"
        val strippedPaired = ProtocolCompatibility.stripInternalTags(paired, "")
        assertEquals("A  B", strippedPaired)
        assertFalse(strippedPaired.contains("body"))
        assertEquals("A  B", ProtocolCompatibility.stripInternalTags("A <persona-supervision note='a > b' /> B", ""))
        assertEquals("A  B", ProtocolCompatibility.stripInternalTags("A <persona-supervision note=\"it's > fine\" /> B", ""))
        assertEquals("A  B", ProtocolCompatibility.stripInternalTags("A <persona-supervision/> B", ""))
    }

    @Test(timeout = 2_000) fun repeatedTagsAndUnclosedQuotesUpTo128KiBFinishLinearly() {
        val unit = "<persona-supervision>"
        val repeatedOpen = unit.repeat((128 * 1024) / unit.length)
        assertEquals("", ProtocolCompatibility.stripInternalTags(repeatedOpen, ""))
        assertEquals("", ProtocolCompatibility.stripSupervisionTags(repeatedOpen, ""))

        val unclosedUnit = "<persona-supervision a=\""
        val repeatedUnclosed = unclosedUnit.repeat((128 * 1024) / unclosedUnit.length)
        assertEquals(repeatedUnclosed, ProtocolCompatibility.stripInternalTags(repeatedUnclosed, ""))
        assertEquals(repeatedUnclosed, ProtocolCompatibility.stripSupervisionTags(repeatedUnclosed, ""))

        val oddQuotes = "<persona-supervision a=\"" +
            unclosedUnit.repeat(((128 * 1024) / unclosedUnit.length) - 1) + ">"
        val oddResult = ProtocolCompatibility.stripInternalTags(oddQuotes, "")
        assertTrue(oddResult.length <= oddQuotes.length)
    }

    @Test(timeout = 3_000) fun repeatedOpenTagsScaleLinearlyFrom64To256KiB() {
        val unit = "<persona-supervision>"
        for (kb in listOf(64, 128, 256)) {
            val text = unit.repeat((kb * 1024) / unit.length)
            val started = System.nanoTime()
            val stripped = ProtocolCompatibility.stripInternalTags(text, "")
            val elapsedMs = (System.nanoTime() - started) / 1_000_000
            assertEquals("", stripped)
            println("internal tag scan ${kb}KiB: ${elapsedMs}ms")
            assertTrue("${kb}KiB scan took ${elapsedMs}ms", elapsedMs < 1_500)
        }
    }

    @Test fun selfClosingTagNeverPairsWithLaterClosingTag() {
        val text = "A <persona-supervision /> OWNER PROSE <persona-supervision>BLOCK_BODY</persona-supervision> B"
        val stripped = ProtocolCompatibility.stripInternalTags(text, "")
        assertTrue("OWNER PROSE stays", "OWNER PROSE" in stripped)
        assertFalse("block body is removed", "BLOCK_BODY" in stripped)
        assertFalse("no marker remains", "persona-supervision" in stripped)
        val orphan = "A <persona-supervision /> B </persona-supervision> C"
        val cleanedOrphan = ProtocolCompatibility.stripInternalTags(orphan, "")
        assertFalse("orphan closing tag is stripped", "persona-supervision" in cleanedOrphan)
        assertTrue("A", "A" in cleanedOrphan)
        assertTrue("B", "B" in cleanedOrphan)
        assertTrue("C", "C" in cleanedOrphan)
    }
}
