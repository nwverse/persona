/// Sidebar dimensions in points, before the host scales a row for Dynamic Type.
public nonisolated struct SidebarMetrics: Sendable {
    public let row: Double = 44
    public let padding: Double = 4
    public let glyph: Double = 22
    public let column: Double = 24
    public let gap: Double = 16
    public let mark: Double = 32
    public let radius: Double = 10

    public init() {}
}
