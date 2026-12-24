import PersonaMacKit
import XCTest

final class WindowChromeTests: XCTestCase {
    func testOnlyAPageUnderTheTrafficLightsMakesRoomForThem() {
        let shown = WindowChrome(sidebarHidden: false, fullScreen: false)
        XCTAssertEqual([shown.pageInset, shown.sidebarInset], [0, 22])

        let hidden = WindowChrome(sidebarHidden: true, fullScreen: false)
        XCTAssertEqual(hidden.pageInset, 28)

        let full = WindowChrome(sidebarHidden: true, fullScreen: true)
        XCTAssertEqual([full.pageInset, full.sidebarInset], [0, 0])
    }

    func testADoubleClickDoesWhatTheSystemIsSetTo() {
        XCTAssertEqual(TitleBarDoubleClick(setting: nil), .zoom)
        XCTAssertEqual(TitleBarDoubleClick(setting: "Maximize"), .zoom)
        XCTAssertEqual(TitleBarDoubleClick(setting: "Fill"), .zoom)
        XCTAssertEqual(TitleBarDoubleClick(setting: "Minimize"), .minimize)
        XCTAssertEqual(TitleBarDoubleClick(setting: "None"), .nothing)
    }
}
