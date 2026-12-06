import XCTest
@testable import PersonaMacKit

final class RouteTests: XCTestCase {
    func testWebPathsMapToTheWebRouteNames() {
        let cases: [(String, String, [String: String])] = [
            ("/", "persona", [:]),
            ("/s/laptop/s-1", "session", ["mid": "laptop", "sid": "s-1"]),
            ("/persona/new", "persona-new", [:]),
            ("/persona/c-1", "persona", ["sid": "c-1"]),
            ("/j/c-1", "persona", ["sid": "c-1"]),
            ("/j/new", "persona-new", [:]),
            ("/overview", "home", [:]),
            ("/agents", "agent-list", [:]),
            ("/agents/archived", "agent-archives", [:]),
            ("/machines/laptop", "machine", ["mid": "laptop"]),
            ("/terminal/laptop/t1", "terminal", ["mid": "laptop", "id": "t1"]),
            ("/kb/projects/p1", "kb", ["kind": "projects", "id": "p1"]),
            ("/todos/t9", "todos", ["id": "t9"]),
            ("/mail", "module", ["module": "mail"]),
        ]
        for (path, name, params) in cases {
            let route = AppRoute.parse(path: path)
            XCTAssertEqual(route.name, name, path)
            XCTAssertEqual(route.params, params, path)
        }
        XCTAssertEqual(AppRoute.parse(path: "/tasks", query: "id=x").params, ["id": "x"])
        // the web reads `persona` and the legacy `j` as the assistant (compatibility.ts assistantPath), never `c`
        XCTAssertNotEqual(AppRoute.parse(path: "/c/c-1").name, "persona")
    }

    func testDeepLinks() {
        XCTAssertEqual(AppRoute.deepLink(URL(string: "persona://open/todos")!)?.name, "todos")
        XCTAssertEqual(AppRoute.deepLink(URL(string: "persona://open?machine=m&session=s")!)?.params, ["mid": "m", "sid": "s"])
        XCTAssertNil(AppRoute.deepLink(URL(string: "https://example.com/todos")!))
        // an id written as one escaped segment stays one id (docs/protocol/deep-links.md)
        let kb = AppRoute.deepLink(URL(string: "persona://open/kb/projects/a%2Fb")!)
        XCTAssertEqual(kb?.name, "kb")
        XCTAssertEqual(kb?.params, ["kind": "projects", "id": "a/b"])
        XCTAssertEqual(AppRoute.deepLink(URL(string: "persona://open/s/m%201/s%2F2")!)?.params, ["mid": "m 1", "sid": "s/2"])
    }

    func testShortcutsDoNotClash() {
        XCTAssertEqual(Shortcuts.conflicts(), [])
        XCTAssertEqual(Shortcuts.conflicts([Shortcut("1", [.command], .route("a"), title: "A"), Shortcut("1", [.command], .route("b"), title: "B")]).count, 1)
    }
}

final class IslandTests: XCTestCase {
    func testMostUrgentFirst() {
        let model = IslandModel.make(needsYou: 2, working: 3, unread: 1)
        XCTAssertEqual(model.left?.category, "needs_you")
        XCTAssertEqual(model.right?.category, "working")
        XCTAssertEqual(model.badge, 2)
        XCTAssertTrue(IslandModel.make(needsYou: 0, working: 0, unread: 0).isHidden)
        XCTAssertEqual(IslandModel.make(needsYou: 0, working: 0, unread: 4).left?.category, "unread")
    }

    func testCountsBookKeepsTheNewestViewPerManager() {
        var book = CountsBook()
        func event(_ rev: Int, _ n: Int, epoch: String = "e1") -> Data {
            Data("{\"type\":\"counts\",\"manager\":\"hub\",\"view\":{\"epoch\":\"\(epoch)\",\"rev\":\(rev),\"as_of\":0,\"build\":\"b\",\"counts\":{\"agents_needs_you\":{\"n\":\(n)},\"todos_needs_you\":{\"n\":1}}}}".utf8)
        }
        XCTAssertTrue(book.take(event: event(2, 3)))
        XCTAssertEqual(book.needsYou, 4)
        XCTAssertFalse(book.take(event: event(1, 9)), "an older rev is ignored")
        XCTAssertTrue(book.take(event: event(1, 0, epoch: "e2")), "a new epoch replaces")
        XCTAssertEqual(book.needsYou, 1)
    }
}
