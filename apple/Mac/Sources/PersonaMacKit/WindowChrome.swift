import Foundation

/// What the top of the main window has to leave to the system's title bar, which is transparent and lies over the content:
/// the traffic lights sit over the sidebar while it is shown, over the page once it is hidden, and nowhere in full screen.
public struct WindowChrome: Equatable, Sendable {
    /// The height of the title bar.
    public static let titleBarHeight = 28
    /// What the sidebar's header leaves above itself for the traffic lights.
    public static let trafficLightInset = 22

    public var sidebarHidden: Bool
    public var fullScreen: Bool

    public init(sidebarHidden: Bool, fullScreen: Bool) {
        self.sidebarHidden = sidebarHidden
        self.fullScreen = fullScreen
    }

    /// How far down the page starts.
    public var pageInset: Int { sidebarHidden && !fullScreen ? Self.titleBarHeight : 0 }
    public var sidebarInset: Int { fullScreen ? 0 : Self.trafficLightInset }
}

/// What a double click on the title bar does: System Settings › Desktop & Dock.
public enum TitleBarDoubleClick: Equatable, Sendable {
    case zoom, minimize, nothing

    /// `setting`: the system's `AppleActionOnDoubleClick`, nil when it was never changed.
    public init(setting: String?) {
        switch setting {
        case "Minimize": self = .minimize
        case "None": self = .nothing
        default: self = .zoom
        }
    }
}
