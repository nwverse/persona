package persona.android.ui

import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.res.stringResource
import persona.core.contracts.api.SidebarPageGroup
import persona.core.designsystem.NavItem
import persona.core.designsystem.icons.PersonaIcons
import persona.core.contracts.api.canonicalSidebarPageKey
import persona.core.domain.navigation.SIDEBAR_LOCKED_PAGE
import persona.feature.settings.ExtensionSlots
import persona.feature.settings.SettingsServices
import persona.feature.settings.SidebarOrganizerPage

@Composable
internal fun rememberShellSettingsServices(
    shellServices: SettingsServices,
    extensionSlots: ExtensionSlots?,
    session: ShellSession,
): SettingsServices = remember(shellServices, extensionSlots, session.preferences, session.sidebarNavigation) {
    shellServices.copy(
        extensionSlots = extensionSlots,
        agentsDisplay = session.preferences,
        sidebarNavigation = session.sidebarNavigation,
    )
}

internal fun SettingsServices.withSidebarOrganizerPages(pages: List<SidebarOrganizerPage>): SettingsServices =
    copy(sidebarOrganizerPages = pages)

/**
 * Builds the sidebar page list shown in Settings › Organize sidebar, mirroring the sidebar's own destinations
 * using canonical `/api/v1/navigation` page keys and locking Settings in the default Pages group.
 */
@Composable
internal fun shellSidebarOrganizerPages(
    sidebarPages: List<NavItem>,
    showTodos: Boolean,
    showSchedule: Boolean,
    showKnowledge: Boolean,
    showHealth: Boolean,
): List<SidebarOrganizerPage> = buildList {
    add(SidebarOrganizerPage(
        key = "inbox",
        label = stringResource(persona.feature.assistant.R.string.assistant_origin_inbox),
        icon = PersonaIcons.inbox,
    ))
    if (showTodos) {
        add(SidebarOrganizerPage(
            key = "todos",
            label = stringResource(persona.feature.assistant.R.string.assistant_todos),
            icon = PersonaIcons.todo,
        ))
    }
    if (showSchedule) {
        add(SidebarOrganizerPage(
            key = "routines",
            label = stringResource(persona.feature.assistant.R.string.assistant_info_schedule),
            icon = PersonaIcons.schedule,
        ))
    }
    if (showKnowledge) {
        add(SidebarOrganizerPage(
            key = "kb",
            label = stringResource(persona.feature.assistant.R.string.assistant_info_knowledge),
            icon = PersonaIcons.knowledge,
        ))
    }
    if (showHealth) {
        add(SidebarOrganizerPage(
            key = "health",
            label = stringResource(persona.feature.assistant.R.string.assistant_health),
            icon = PersonaIcons.health,
        ))
    }
    sidebarPages.forEach { page ->
        val group = page.groupId?.takeIf(String::isNotEmpty)?.let { id ->
            SidebarPageGroup(id = id, title = page.groupTitle?.takeIf(String::isNotEmpty))
        }
        add(SidebarOrganizerPage(
            key = canonicalSidebarPageKey(page.key),
            label = page.label,
            icon = page.icon,
            group = group,
        ))
    }
    add(SidebarOrganizerPage(
        key = SIDEBAR_LOCKED_PAGE,
        label = stringResource(persona.feature.settings.R.string.settings_title),
        icon = PersonaIcons.settings,
        locked = true,
    ))
}
