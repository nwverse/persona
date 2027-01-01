package persona.android

import java.io.File
import java.net.JarURLConnection
import org.junit.Assert.assertFalse
import org.junit.Test

class ProjectionReleaseCallSitesTest {
    @Test fun unshrunkReleaseContainsNoCallsToObservers() {
        for (name in listOf("persona/core/data/AnsweredSessionsKt", "persona/feature/assistant/AssistantFullSearchKt",
            "persona/feature/agents/AgentHistoryKt", "persona/feature/chat/ChatPageStateKt", "persona/feature/chat/ChildSessionCardsKt",
            "persona/feature/chat/InteractionPanelKt", "persona/feature/chat/ChatModelPillKt", "persona/feature/chat/ReplyModelLabelKt",
            "persona/feature/inbox/InboxScreenKt", "persona/feature/chat/AssistantTraysKt", "persona/android/ui/ShellLinksKt")) {
            val root = checkNotNull(javaClass.getResource("/$name.class")) { name }
            // Suspend blocks, remembered calculations and Compose lambdas can move into generated siblings.
            val siblings = when (root.protocol) {
                "jar" -> (root.openConnection() as JarURLConnection).jarFile.entries().asSequence().map { it.name }
                "file" -> File(root.toURI()).parentFile.listFiles()!!.asSequence().map { "${name.substringBeforeLast('/')}/${it.name}" }
                else -> error("Unexpected classpath protocol")
            }
            val classes = siblings.filter { it == "$name.class" || (it.startsWith("$name\$") && it.endsWith(".class")) }.toList()
            check("$name.class" in classes)
            for (file in classes) {
                val code = checkNotNull(javaClass.getResourceAsStream("/$file")).use { it.readBytes().toString(Charsets.ISO_8859_1) }
                for (ref in listOf("persona/core/data/ProjectionAdapters", "persona/core/rustcore/RustCoreProjections",
                    "persona/core/data/ShadowEntriesAdapter", "persona/core/data/ShadowTriageAdapter",
                    "persona/core/data/ShadowDeepLinksAdapter", "persona/core/data/ShadowProjectionWorker",
                    "persona/core/data/ShadowSideFoldAdapter", "persona/core/data/ShadowCardActionsAdapter",
                    "persona/core/data/ShadowModelNamesAdapter", "projectSideFold", "projectCardActions", "projectModelNames",
                    "persona/core/navigation/ShadowLinkDecisionKt", "shadowLinkDecision",
                    "persona/android/ui/ShellLinkProjectionKt", "observeShellLink")) {
                    assertFalse("$file -> $ref", code.contains(ref))
                }
            }
        }
    }
}
