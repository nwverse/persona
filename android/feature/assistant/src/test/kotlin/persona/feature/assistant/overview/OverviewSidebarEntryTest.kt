package persona.feature.assistant.overview

import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.ui.test.junit4.createComposeRule
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import persona.core.contracts.api.SidebarPrefs
import persona.core.designsystem.PersonaTheme
import persona.feature.assistant.AssistantSidebarShade
import persona.feature.assistant.buildSidebarPageEntries
import persona.feature.assistant.sidebarNavGridSections
import persona.feature.assistant.sidebarPageSections

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], qualifiers = "en-w400dp-h900dp-xhdpi")
class OverviewSidebarEntryTest {
    @get:Rule val rule = createComposeRule()

    @Test fun overviewAppearsAsTopLevelEntryInRegularSidebar() {
        var clickedList = false
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                val listEntries = buildSidebarPageEntries(
                    onInbox = {},
                    inboxCount = 1,
                    showTodos = true,
                    onTodos = {},
                    todoCount = 0,
                    showSchedule = true,
                    showKnowledge = true,
                    onHealth = {},
                    onInfo = {},
                    pages = emptyList(),
                    onPage = {},
                    shadedPlace = AssistantSidebarShade.Overview,
                    onOverview = { clickedList = true },
                    overviewDot = true,
                )
                LazyColumn {
                    sidebarPageSections(
                        entries = listEntries,
                        prefs = SidebarPrefs.Empty,
                        drawer = false,
                        merged = false,
                        moreExpanded = false,
                        onToggleMore = {},
                    )
                }
            }
        }
        rule.onNodeWithText("Overview").assertExists().performClick()
        assertTrue(clickedList)
    }

    @Test fun overviewAppearsAsTopLevelEntryInPhoneDrawerGrid() {
        var clickedGrid = false
        rule.setContent {
            PersonaTheme(reduceMotion = true) {
                val gridEntries = buildSidebarPageEntries(
                    onInbox = {},
                    inboxCount = 0,
                    showTodos = true,
                    onTodos = {},
                    todoCount = 0,
                    showSchedule = false,
                    showKnowledge = false,
                    onHealth = null,
                    onInfo = {},
                    pages = emptyList(),
                    onPage = {},
                    shadedPlace = null,
                    onOverview = { clickedGrid = true },
                )
                LazyColumn {
                    sidebarNavGridSections(
                        entries = gridEntries,
                        prefs = SidebarPrefs.Empty,
                        moreExpanded = false,
                        onToggleMore = {},
                    )
                }
            }
        }
        rule.onNodeWithText("Overview").assertExists().performClick()
        assertTrue(clickedGrid)
    }
}
