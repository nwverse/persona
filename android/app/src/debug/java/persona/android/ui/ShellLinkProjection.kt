package persona.android.ui

import persona.core.data.ProjectionAdapters
import persona.core.navigation.HubLinks
import persona.core.navigation.shadowLinkDecision

/** Keep synthetic lambda bodies in Debug too. Only the worker reads the captured parse result and profiles. */
internal fun observeShellLink(link: String, profiles: List<HubLinks.Hub>, result: HubLinks.Result) {
    ProjectionAdapters.deepLinks(link, profiles.size,
        { profiles.map { it.id to it.addresses } }, { shadowLinkDecision(link, result) })
}
