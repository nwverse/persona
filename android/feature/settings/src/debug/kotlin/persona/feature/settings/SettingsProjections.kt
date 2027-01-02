package persona.feature.settings

import persona.core.contracts.generated.ExtensionGraphComponent
import persona.core.data.ObservedGraphLayout
import persona.core.data.ObservedSidebar
import persona.core.data.ProjectionAdapters

// The data worker knows the wire graph, not the renderer or its point and frame types.
internal fun observeGraphLayout(graph: ExtensionGraphComponent, folded: Set<String>?, local: ExtensionGraphLayoutResult,
    submit: (ExtensionGraphComponent, Set<String>?, () -> ObservedGraphLayout) -> Unit = ProjectionAdapters::graphLayout) {
    submit(graph, folded) {
        ObservedGraphLayout(local.at.mapValues { (_, p) -> p.x to p.y }, local.size.width to local.size.height,
            local.edges, local.order, local.depth, local.folds, local.frames.map { it.group to it.members })
    }
}

// Map the organizer's two immutable lists only after the worker admits this observation.
internal fun observeSidebarVisibility(pages: List<SidebarOrganizerPage>, enabled: Set<String>, omitted: Set<String>,
    hidden: List<SidebarOrganizerPage>, submit: (Int, Set<String>, Set<String>, () -> ObservedSidebar) -> Unit =
        ProjectionAdapters::sidebarVisibility) {
    submit(pages.size, enabled, omitted) {
        ObservedSidebar(pages.map { it.key }, hidden.map { it.key })
    }
}
