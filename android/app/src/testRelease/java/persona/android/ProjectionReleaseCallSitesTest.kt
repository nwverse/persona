package persona.android

import org.junit.Assert.assertFalse
import org.junit.Test

class ProjectionReleaseCallSitesTest {
    @Test fun unshrunkReleaseContainsNoCallsToObservers() {
        for (name in listOf("persona/core/data/AnsweredSessionsKt\$agentViewedSessions\$1",
            "persona/feature/assistant/AssistantFullSearchKt", "persona/feature/inbox/InboxScreenKt")) {
            val bytes = checkNotNull(javaClass.getResourceAsStream("/$name.class")) { name }.use { it.readBytes() }
            val code = bytes.toString(Charsets.ISO_8859_1)
            for (ref in listOf("persona/core/data/ProjectionAdapters", "persona/core/rustcore/RustCoreProjections")) {
                assertFalse("$name -> $ref", code.contains(ref))
            }
        }
    }
}
