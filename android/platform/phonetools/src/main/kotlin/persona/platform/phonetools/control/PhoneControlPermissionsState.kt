package persona.platform.phonetools.control

internal const val TOTAL_REMOTE_CONTROL_PERMISSIONS = 4

internal enum class ControlPermissionsPanelMode {
    Hidden,
    Expanded,
    CollapsedSummary,
}

internal data class ControlPermissionsPanelState(
    val mode: ControlPermissionsPanelMode,
    val grantedCount: Int,
    val totalCount: Int = TOTAL_REMOTE_CONTROL_PERMISSIONS,
) {
    val allGranted: Boolean get() = grantedCount >= totalCount
}

/**
 * Pure 3-state default visibility and collapse resolver for the embedded remote-control
 * permissions subsection:
 * 1. Master switch OFF -> Hidden (auto-collapsed, zero screen space).
 * 2. Master switch ON + missing any of the 4 permissions OR Safe Pause active -> Expanded by default.
 * 3. Master switch ON + all 4/4 permissions ready AND not Safe Paused -> CollapsedSummary by default.
 *
 * When [userExpandedOverride] is non-null while [remoteControlEnabled] is true, it overrides
 * Expanded <-> CollapsedSummary so the user can freely toggle the summary row.
 */
internal fun resolveControlPermissionsPanelState(
    remoteControlEnabled: Boolean,
    accessibilityGranted: Boolean,
    notificationListenerGranted: Boolean,
    overlayGranted: Boolean,
    postNotificationsGranted: Boolean,
    safePaused: Boolean,
    userExpandedOverride: Boolean? = null,
): ControlPermissionsPanelState {
    val grantedCount = listOf(
        accessibilityGranted,
        notificationListenerGranted,
        overlayGranted,
        postNotificationsGranted,
    ).count { it }
    if (!remoteControlEnabled) {
        return ControlPermissionsPanelState(
            mode = ControlPermissionsPanelMode.Hidden,
            grantedCount = grantedCount,
        )
    }
    val defaultExpanded = grantedCount < TOTAL_REMOTE_CONTROL_PERMISSIONS || safePaused
    val expanded = userExpandedOverride ?: defaultExpanded
    return ControlPermissionsPanelState(
        mode = if (expanded) ControlPermissionsPanelMode.Expanded else ControlPermissionsPanelMode.CollapsedSummary,
        grantedCount = grantedCount,
    )
}
