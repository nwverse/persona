package persona.feature.settings

import persona.core.data.ObservedSidebar
import persona.core.data.ProjectionAdapters

// Map the organizer's two immutable lists only after the worker admits this observation.
internal fun observeSidebarVisibility(pages: List<SidebarOrganizerPage>, enabled: Set<String>, omitted: Set<String>,
    hidden: List<SidebarOrganizerPage>, submit: (Int, Set<String>, Set<String>, () -> ObservedSidebar) -> Unit =
        ProjectionAdapters::sidebarVisibility) {
    submit(pages.size, enabled, omitted) {
        ObservedSidebar(pages.map { it.key }, hidden.map { it.key })
    }
}
