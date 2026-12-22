package persona.linkprobe

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.io.File

class LinkProbeTest {
    private val pin = "A".repeat(43)

    @Test fun pairingLinkUsesTheHubsTlsPortAndIsFoundInACommand() {
        val link = PairLink.parse("persona-link pair 'persona://link?url=http%3A%2F%2Fhub.example.com%3A18660&token=jp_x&fp=$pin&tls=18662" +
            "&alt=https%3A%2F%2F192.0.2.1%3A18662&machine=phone'")!!
        assertEquals("phone", link.machine)
        assertEquals("jp_x", link.code)
        assertEquals(listOf("https://hub.example.com:18662", "https://192.0.2.1:18662"), link.endpoints)
        assertEquals(listOf(pin), link.pins)
    }

    @Test fun refusesPlaintextAndAppPairingLinks() {
        assertNull(PairLink.parse("persona://link?url=http%3A%2F%2Fhub.example.com&token=jp_x&machine=phone"))
        assertNull(PairLink.parse("persona://pair?url=https%3A%2F%2Fhub.example.com&token=jp_x"))
        assertNull(PairLink.parse("hello"))
    }

    @Test fun configSurvivesStorageAndNeverPrintsItsCredential() {
        val config = LinkConfig("phone", "jd_secret", listOf("https://hub.example.com"), listOf(pin), "Hub")
        assertEquals(config, LinkConfig.decode(config.encode()))
        assertFalse(config.toString().contains("secret"))
    }

    @Test fun nodeAnswersOnlyWhatItMust() {
        val node = NodeResponder("Phone", "arm64", "uid")
        assertEquals("""{"id":"1","result":{}}""", node.answer("""{"id":"1","method":"ping"}"""))
        assertEquals("""{"id":"2","result":{"sessions":[]}}""", node.answer("""{"id":"2","method":"sessions.list","params":{}}"""))
        assertTrue(node.answer("""{"id":"3","method":"node.info"}""")!!.contains(""""os":"android""""))
        for (method in listOf("session.start", "file.read", "machine.exec", "node.update.begin"))
            assertTrue(node.answer("""{"id":"4","method":"$method"}""")!!.contains(""""error""""))
        assertNull(node.answer("""{"event":"ping"}"""))
        assertNull(node.answer("not json"))
    }

    @Test fun linesAreJoinedAcrossMessagesAndBounded() {
        val seen = mutableListOf<String>()
        val lines = LineBuffer(limit = 8) { seen += it }
        assertTrue(lines.accept("ab".encodeToByteArray()))
        assertTrue(lines.accept("c\nde\nf".encodeToByteArray()))
        assertEquals(listOf("abc", "de"), seen)
        assertFalse(lines.accept("123456789".encodeToByteArray()))
    }

    @Test fun backoffStaysBetweenHalfASecondAndAMinute() {
        val backoff = Backoff()
        repeat(12) { step ->
            val full = minOf(1_000L shl step, 60_000L)
            assertTrue(backoff.next() in full / 2..full)
        }
        backoff.reset()
        assertTrue(backoff.next() <= 1_000)
    }

    @Test fun summaryMeasuresFromLeavingTheAppToTheFirstDrop() {
        val s = Summary.of(listOf(Entry(0, Mark.START), Entry(1_000, Mark.CONNECTED), Entry(10_000, Mark.BACKGROUND),
            Entry(16_000, Mark.LOST), Entry(20_000, Mark.CONNECTED), Entry(30_000, Mark.LOST), Entry(60_000, Mark.CONNECTED),
            Entry(100_000, Mark.STOP)), now = 999_999)!!
        assertEquals(Summary(100_000, 65_000, 0, 2, 30_000, 6_000, 0), s)
    }

    @Test fun suspendedTimeIsNotCountedAsConnectedAndAKillIsADrop() {
        val s = Summary.of(listOf(Entry(0, Mark.START), Entry(0, Mark.CONNECTED), Entry(0, Mark.BACKGROUND),
            Entry(100_000, Mark.FROZEN, "60000"), Entry(120_000, Mark.KILLED, "low memory")), now = 200_000)!!
        assertEquals(Summary(200_000, 60_000, 60_000, 1, 80_000, 120_000, 1), s)
    }

    @Test fun logSurvivesANewReaderAndStartsOverWithEachSession() {
        val file = File.createTempFile("probe", ".log").apply { deleteOnExit() }
        ProbeLog(file).add(Entry(1, Mark.START, "a\tb\nc"))
        ProbeLog(file).add(Entry(2, Mark.CONNECTED))
        assertEquals(listOf(Entry(1, Mark.START, "a b c"), Entry(2, Mark.CONNECTED)), ProbeLog(file).read())
        ProbeLog(file).add(Entry(3, Mark.START))
        assertEquals(listOf(Entry(3, Mark.START)), ProbeLog(file).read())
    }
}
