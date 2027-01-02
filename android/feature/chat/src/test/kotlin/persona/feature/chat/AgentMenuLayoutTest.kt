package persona.feature.chat

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.designsystem.JAction

/** Pure unit tests for [partitionAgentMenu] invariants (DESIGN_SYSTEM.md §3.4, #13396). */
class AgentMenuLayoutTest {
    private fun entry(
        label: String,
        role: AgentMenuRole = AgentMenuRole.Other,
        destructive: Boolean = role == AgentMenuRole.Close || role == AgentMenuRole.Delete,
        enabled: Boolean = true,
        pinnedByUser: Boolean = false,
        movedToMoreByUser: Boolean = false,
    ) = AgentMenuEntry(
        action = JAction(label, destructive = destructive, enabled = enabled, onClick = {}),
        role = role,
        pinnedByUser = pinnedByUser,
        movedToMoreByUser = movedToMoreByUser,
    )

    @Test fun emptyInventoryProducesEmptyPartition() {
        val partition = partitionAgentMenu(emptyList())
        assertTrue(partition.isEmpty)
        assertEquals(0, partition.topLevelCount)
        assertNull(partition.last)
    }

    @Test fun fullInventoryCapsTopLevelAtSevenAndPreservesEveryActionOnce() {
        val entries = listOf(
            entry("Back to chat", AgentMenuRole.BackToChat),
            entry("Interrupt", AgentMenuRole.Interrupt),
            entry("Mark as seen", AgentMenuRole.MarkSeen),
            entry("Rename", AgentMenuRole.Rename),
            entry("Pin", AgentMenuRole.Pin),
            entry("Share conversation", AgentMenuRole.Share),
            entry("Files"),
            entry("Git"),
            entry("Terminal"),
            entry("Mute"),
            entry("Copy directory"),
            entry("Archive"),
            entry("Close agent", AgentMenuRole.Close),
            entry("Delete chat", AgentMenuRole.Delete),
        )
        val partition = partitionAgentMenu(entries)
        assertEquals(AGENT_MENU_TOP_LIMIT, partition.topLevelCount)
        assertEquals(listOf("Back to chat", "Interrupt", "Mark as seen", "Rename", "Pin"), partition.top.map { it.label })
        assertEquals("Close agent", partition.last?.label)
        assertEquals(
            listOf("Share conversation", "Files", "Git", "Terminal", "Mute", "Copy directory", "Archive", "Delete chat"),
            partition.more.map { it.label },
        )
        val drawn = partition.top.map { it.label } + partition.more.map { it.label } + listOfNotNull(partition.last?.label)
        assertEquals(entries.size, drawn.size)
        assertEquals(entries.map { it.action.label }.toSet(), drawn.toSet())
    }

    @Test fun disabledCloseDefersToEnabledDeleteAsLastDestructiveAction() {
        val entries = listOf(
            entry("Rename", AgentMenuRole.Rename),
            entry("Share conversation", AgentMenuRole.Share),
            entry("Close agent", AgentMenuRole.Close, enabled = false),
            entry("Delete chat", AgentMenuRole.Delete, enabled = true),
        )
        val partition = partitionAgentMenu(entries)
        assertEquals("Delete chat", partition.last?.label)
        assertEquals(listOf("Share conversation", "Close agent"), partition.more.map { it.label })
    }

    @Test fun manyUserPinnedEntriesNeverExceedSevenAndKeepOverflowReachableInMore() {
        val entries = listOf(
            entry("Interrupt", AgentMenuRole.Interrupt),
            entry("Rename", AgentMenuRole.Rename),
            entry("Share conversation", AgentMenuRole.Share, pinnedByUser = true),
            entry("Files", pinnedByUser = true),
            entry("Git", pinnedByUser = true),
            entry("Terminal", pinnedByUser = true),
            entry("Mute", pinnedByUser = true),
            entry("Copy directory"),
            entry("Close agent", AgentMenuRole.Close),
        )
        val partition = partitionAgentMenu(entries)
        assertEquals(AGENT_MENU_TOP_LIMIT, partition.topLevelCount)
        assertEquals(listOf("Interrupt", "Rename", "Share conversation", "Files", "Git"), partition.top.map { it.label })
        assertEquals(listOf("Terminal", "Mute", "Copy directory"), partition.more.map { it.label })
        assertEquals("Close agent", partition.last?.label)
    }

    @Test fun topSheetActionsSeparatesTrailingDestructiveAction() {
        val partition = partitionAgentMenu(
            listOf(
                entry("Interrupt", AgentMenuRole.Interrupt),
                entry("Share conversation", AgentMenuRole.Share),
                entry("Close agent", AgentMenuRole.Close),
            ),
        )
        val moreAction = JAction("More", onClick = {})
        val rendered = partition.topSheetActions(moreAction)
        assertEquals(listOf("Interrupt", "More", "Close agent"), rendered.map { it.label })
        assertFalse(rendered[0].separatorBefore)
        assertFalse(rendered[1].separatorBefore)
        assertTrue(rendered[2].separatorBefore)
    }

    @Test fun movedToMoreByUserRelegatesFrequentAndDestructiveEntriesIntoMore() {
        val entries = listOf(
            entry("Interrupt", AgentMenuRole.Interrupt),
            entry("Rename", AgentMenuRole.Rename, movedToMoreByUser = true),
            entry("Pin", AgentMenuRole.Pin),
            entry("Share conversation", AgentMenuRole.Share),
            entry("Archive session"),
            entry("Close agent", AgentMenuRole.Close, movedToMoreByUser = true),
            entry("Delete chat", AgentMenuRole.Delete),
        )
        val partition = partitionAgentMenu(entries)
        assertEquals(listOf("Interrupt", "Pin"), partition.top.map { it.label })
        assertEquals("Delete chat", partition.last?.label)
        assertEquals(
            listOf("Rename", "Share conversation", "Archive session", "Close agent"),
            partition.more.map { it.label },
        )
        assertFalse(partition.more[0].separatorBefore)
        assertFalse(partition.more[2].separatorBefore)
        assertTrue("Destructive item in More should be separated from non-destructive items", partition.more[3].separatorBefore)
    }
}
