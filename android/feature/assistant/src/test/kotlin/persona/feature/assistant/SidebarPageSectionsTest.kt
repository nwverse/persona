package persona.feature.assistant

import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.test.assertCountEquals
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onAllNodesWithTag
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithTag
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.SidebarPageGroup
import persona.core.contracts.api.SidebarPrefs
import persona.core.designsystem.NavItem
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.icons.PersonaIcons

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class SidebarPageSectionsTest {
    @get:Rule val rule = createComposeRule()

    @Test fun hidesPagesAndOverflowExtensionsUnderCollapsibleMore() {
        var opened: String? = null
        var moreExpanded by mutableStateOf(false)
        val extensions = (1..4).map { i ->
            NavItem("extension:ext/p$i", "Ext $i", PersonaIcons.skills, badge = if (i == 4) 2 else 0)
        }
        val prefs = SidebarPrefs(hidden = listOf("routines"))
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                val entries = buildSidebarPageEntries(
                    onInbox = { opened = "inbox" },
                    inboxCount = 1,
                    showTodos = true,
                    onTodos = { opened = "todos" },
                    todoCount = 0,
                    showSchedule = true,
                    showKnowledge = true,
                    onHealth = null,
                    onInfo = { opened = it.name },
                    pages = extensions,
                    onPage = { opened = it },
                    shadedPlace = null,
                )
                LazyColumn {
                    sidebarPageSections(
                        entries = entries,
                        extraEntries = emptyList(),
                        prefs = prefs,
                        drawer = true,
                        merged = false,
                        moreExpanded = moreExpanded,
                        onToggleMore = { moreExpanded = !moreExpanded },
                    )
                }
            }
        }
        // Visible: inbox, todos, kb, Ext 1..3 + More toggle. Hidden: routines & Ext 4.
        rule.onNodeWithText("Inbox").assertExists()
        rule.onNodeWithText("Ext 3").assertExists()
        rule.onNodeWithTag("sidebar-more-toggle").assertExists()
        rule.onAllNodesWithText("Ext 4").assertCountEquals(0)
        rule.onAllNodesWithTag("sidebar-more-item-routines").assertCountEquals(0)

        // Expanding More reveals hidden & overflow items and dispatches clicks.
        rule.onNodeWithTag("sidebar-more-toggle").performClick()
        rule.onNodeWithTag("sidebar-more-item-routines").assertExists()
        rule.onNodeWithTag("sidebar-more-item-p:ext/p4").assertExists().performClick()
        assertEquals("extension:ext/p4", opened)

        // Collapsing hides them again.
        rule.onNodeWithTag("sidebar-more-toggle").performClick()
        rule.onAllNodesWithTag("sidebar-more-item-p:ext/p4").assertCountEquals(0)
    }

    @Test fun rendersCustomAndExtensionGroupsWithHeadings() {
        val prefs = SidebarPrefs(
            groups = listOf(
                SidebarPageGroup("u:daily", "Daily"),
                SidebarPageGroup(""),
            ),
            assign = mapOf("inbox" to "u:daily"),
        )
        val ext = listOf(
            NavItem("extension:fin/budget", "Budget", PersonaIcons.skills, groupId = "finance", groupTitle = "Finance"),
        )
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                val entries = buildSidebarPageEntries(
                    onInbox = {},
                    inboxCount = 0,
                    showTodos = true,
                    onTodos = {},
                    todoCount = 0,
                    showSchedule = false,
                    showKnowledge = false,
                    onHealth = null,
                    onInfo = {},
                    pages = ext,
                    onPage = {},
                    shadedPlace = null,
                )
                LazyColumn {
                    sidebarPageSections(
                        entries = entries,
                        extraEntries = emptyList(),
                        prefs = prefs,
                        drawer = true,
                        merged = false,
                        moreExpanded = false,
                        onToggleMore = {},
                    )
                }
            }
        }
        rule.onNodeWithText("Daily").assertExists()
        rule.onNodeWithText("Pages").assertExists()
        rule.onNodeWithText("Finance").assertExists()
        rule.onNodeWithText("Budget").assertExists()
        rule.onAllNodesWithTag("sidebar-more-toggle").assertCountEquals(0)
    }
}
