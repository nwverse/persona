package persona.android.ui

import persona.core.navigation.HubLinks

/** The constant-false branch in resolveHubRoute compiles out before shrinking. */
internal fun observeShellLink(link: String, profiles: List<HubLinks.Hub>, result: HubLinks.Result) = Unit
