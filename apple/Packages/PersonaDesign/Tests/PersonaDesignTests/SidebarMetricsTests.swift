import PersonaDesign
import Testing

struct SidebarMetricsTests {
    @Test func rowIsTheSystemSidebarRow() {
        let metrics = SidebarMetrics()
        #expect(metrics.row == 44)
        #expect(metrics.padding == 4)
    }

    @Test func symbolsAndConversationMarksKeepTheirSizes() {
        let metrics = SidebarMetrics()
        #expect(metrics.glyph == 22)
        #expect(metrics.column == 24)
        #expect(metrics.gap == 16)
        #expect(metrics.mark == 32)
        #expect(metrics.radius == 10)
    }
}
