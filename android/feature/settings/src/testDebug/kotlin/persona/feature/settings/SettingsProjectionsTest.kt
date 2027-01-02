package persona.feature.settings

import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Test
import persona.core.data.ObservedSidebar
import persona.core.designsystem.icons.PersonaIcons

class SettingsProjectionsTest {
    @Test fun onlyKeysAreReadAndConversionWaitsForAdmission() {
        val row = SidebarOrganizerPage("knowledge", "unrelated title", PersonaIcons.knowledge)
        var reads = 0
        val pages = object : AbstractList<SidebarOrganizerPage>() {
            override val size = 1
            override fun get(index: Int): SidebarOrganizerPage { reads++; return row }
        }
        val enabled = setOf("home")
        val omitted = setOf("kb")
        lateinit var sample: () -> ObservedSidebar
        observeSidebarVisibility(pages, enabled, omitted, pages) { count, optIn, mask, read ->
            assertEquals(1, count)
            assertSame(enabled, optIn)
            assertSame(omitted, mask)
            sample = read
        }
        assertEquals(0, reads)
        val result = sample()
        assertEquals(listOf("knowledge"), result.catalog)
        assertEquals(result.catalog, result.hidden)
        assertEquals(2, reads)
    }
}
