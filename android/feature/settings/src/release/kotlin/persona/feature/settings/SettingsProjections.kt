package persona.feature.settings

import persona.core.contracts.generated.ExtensionGraphComponent

internal fun observeGraphLayout(graph: ExtensionGraphComponent, folded: Set<String>?, local: ExtensionGraphLayoutResult) = Unit

internal fun observeSidebarVisibility(pages: List<SidebarOrganizerPage>, enabled: Set<String>, omitted: Set<String>,
    hidden: List<SidebarOrganizerPage>) = Unit
