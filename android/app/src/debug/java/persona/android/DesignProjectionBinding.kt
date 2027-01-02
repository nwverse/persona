package persona.android

import persona.core.data.ProjectionAdapters
import persona.core.designsystem.DesignProjections
import persona.core.designsystem.designProjections

internal fun installDesignProjections() {
    designProjections = DesignProjections(ProjectionAdapters::starPrompt, ProjectionAdapters::sessionName)
}
