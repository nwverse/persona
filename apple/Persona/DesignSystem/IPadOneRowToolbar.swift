import Foundation

/// iPadOS 26 puts the tab bar in a floating row at the top. The regular-width Persona/Agents `TabView` can put a split
/// detail's controls in system toolbar items, which iPadOS lays out beside that tab bar instead of adding a second row.
///
/// The same rule gates the sidebar's system toolbar head, so its first row stays on the detail column's line. Compact
/// widths, the merged Sidebar root (which has no `TabView`), iPhones (including the open Duo) and older iPadOS versions
/// keep the custom bars they had.
nonisolated enum IPadOneRowToolbar {
    enum Root: Equatable {
        /// `RootTabs`: Persona and Agents in the system `TabView`.
        case personaAgentsTabs
        /// `SidebarRoot`: one merged sidebar and page, with no system tab bar.
        case mergedSidebar
        /// The compact shell, used when the window is not a regular-width iPad.
        case shell
    }

    static func uses(isPad: Bool, isRegularWidth: Bool, root: Root,
                     tabBarAtTop: Bool = systemTabBarAtTop) -> Bool {
        isPad && isRegularWidth && root == .personaAgentsTabs && tabBarAtTop
    }

    static var systemTabBarAtTop: Bool {
        if #available(iOS 26.0, *) { true } else { false }
    }
}
