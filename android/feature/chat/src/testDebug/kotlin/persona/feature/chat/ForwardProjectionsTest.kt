package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import persona.core.data.ObservedForwardRead

class ForwardProjectionsTest {
    @Test fun originalBlockAndWholeParseReachTheWorkerWithoutComposerMetadata() {
        val ref = ChatLinkContext("forward", "title", "persona://session/m/s?at=a%233", "<persona-context>",
            msg = "a#3", extra = mapOf("custom" to "&", "role" to "user"), route = "private")
        val xml = ref.xml()
        observeForwardWrite(ref, xml) { sent, build ->
            assertEquals(xml, sent)
            val block = checkNotNull(build())
            assertEquals(ref.extra, block.attributes)
            assertEquals(ref.text, block.text)
            assertNull(block.origin)
        }
        val quote = ChatLinkContext.quote("quoted", "title", "q", "selection")
        val text = listOf(ref, ref, quote, ref).joinToString("\n") { it.xml() } + "\n\nnote"
        val parsed = ChatLinkContext.parse(text)
        val local = ForwardMessage.readAll(text)
        assertEquals(3, local.size)
        assertEquals(local.first().msg, ForwardMessage.read(text)?.msg)
        var deferred: (() -> ObservedForwardRead?)? = null
        observeForwardRead(text, parsed) { input, count, build ->
            assertEquals(text, input)
            assertEquals(4, count)
            deferred = build
        }
        val read = checkNotNull(deferred?.invoke())
        assertEquals(listOf(listOf(0, 1), listOf(3)), read.groups)
        assertEquals("selection", read.blocks[2].attributes["part"])
        assertEquals("note", read.rest)
        assertEquals("a#3", read.blocks[0].origin?.item)
        assertNull(read.blocks[2].origin)
        assertEquals(local.map { it.text }, read.blocks.filter { it.kind == "forward" }.map { it.text })
        observeForwardRead("plain", ChatLinkContext.parse("plain")) { _, _, _ -> error("no blocks") }
        observeForwardWrite(quote, quote.xml()) { _, _ -> error("not a forward") }
        observeForwardRead(text, List(31) { ref } to "") { _, _, _ -> error("oversized") }
    }
}
