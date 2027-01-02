package persona.feature.settings

import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Test
import persona.core.contracts.generated.ExtensionGraphComponent
import persona.core.contracts.generated.ExtensionGraphEdge
import persona.core.contracts.generated.ExtensionGraphNode
import persona.core.data.ObservedGraphLayout
import persona.core.data.ObservedSidebar
import persona.core.designsystem.icons.PersonaIcons

class SettingsProjectionsTest {
    @Test fun mapTheActualLayoutWithAnExplicitEmptyFoldOverride() {
        val graph = ExtensionGraphComponent(nodes = listOf(ExtensionGraphNode("root"), ExtensionGraphNode("leaf", group = "group")),
            edges = listOf(ExtensionGraphEdge("root", "leaf")), folded = listOf("root"))
        val folded = emptySet<String>()
        val layout = ExtensionGraphLayout.layout(graph, folded)
        lateinit var sample: () -> ObservedGraphLayout
        observeGraphLayout(graph, folded, layout) { input, active, read ->
            assertSame(graph, input)
            assertSame(folded, active)
            sample = read
        }
        val result = sample()
        assertEquals(mapOf("root" to (0.0 to 0.0), "leaf" to (1.0 to 0.0)), result.at)
        assertEquals(2.0 to 1.0, result.size)
        assertSame(layout.edges, result.edges)
        assertSame(layout.order, result.order)
        assertSame(layout.depth, result.depth)
        assertSame(layout.folds, result.folds)
        assertEquals(listOf("group" to listOf("leaf")), result.frames)
    }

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
