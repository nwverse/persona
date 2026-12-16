import Foundation
import XCTest
@testable import PersonaLink

@MainActor
final class BrowserURLTests: XCTestCase {
    private func status(
        _ state: String = "connected",
        mode: String? = nil,
        address: String? = nil,
        webURL: String? = nil
    ) -> LinkStatus {
        var result = LinkStatus(state: state, mode: mode)
        result.address = address
        result.attention = webURL.map { LinkAttention(webURL: $0) }
        return result
    }

    func testDecodesLiveWebURL() throws {
        let data = Data("""
        {"state":"connected","attention":{"web_url":"https://hub.example.com/persona/"}}
        """.utf8)
        let decoded = try JSONDecoder().decode(LinkStatus.self, from: data)
        XCTAssertEqual(decoded.attention?.webURL, "https://hub.example.com/persona/")
    }

    func testLiveServerURLWinsAndKeepsProxyPath() {
        let live = status(address: "https://192.0.2.10:18662/other", webURL: "https://hub.example.com/persona/")
        let url = LinkModel.browserURL(
            status: live,
            paired: true,
            endpoints: [LinkEndpoint(url: "https://saved.example.com/wrong", kind: "lan")],
            passive: false
        )
        XCTAssertEqual(url?.absoluteString, "https://hub.example.com/persona/")
    }

    func testConfigDefaultsBrowserMenuOffAndDecodesExplicitChoice() throws {
        let old = try JSONDecoder().decode(LinkModel.Config.self, from: Data("{\"machine\":\"macbook\"}".utf8))
        XCTAssertFalse(old.showBrowserInMenu)
        let enabled = try JSONDecoder().decode(LinkModel.Config.self,
                                              from: Data("{\"machine\":\"macbook\",\"show_browser_in_menu\":true}".utf8))
        XCTAssertTrue(enabled.showBrowserInMenu)
    }

    func testConnectedAddressIsUsedWhenLiveMetadataHasNoURL() {
        let live = status(address: "https://user:secret@hub.example.com:8443/persona/?token=pair#credential")
        let url = LinkModel.browserURL(status: live, paired: true, endpoints: [], passive: false)
        XCTAssertEqual(url?.absoluteString, "https://hub.example.com:8443/persona/")
    }

    func testDisconnectedActiveModeUsesHighestRankedSavedURL() {
        let model = LinkModel()
        model.show(
            nil,
            running: false,
            endpoints: [
                LinkEndpoint(url: "https://name.example.com/wrong", kind: "name"),
                LinkEndpoint(url: "https://user:secret@192.0.2.10:8443/persona/?token=pair#credential", kind: "lan", manual: true),
            ],
            machine: "macbook",
            showBrowserInMenu: true
        )
        XCTAssertEqual(model.browserURL?.absoluteString, "https://192.0.2.10:8443/persona/")
        XCTAssertTrue(model.showsMenuPlacement(.openBrowser) && model.browserURL != nil)
    }

    func testConnectedSSHAddressFallsBackToSavedWebURL() {
        let live = status(address: "user@example.com")
        let url = LinkModel.browserURL(
            status: live,
            paired: true,
            endpoints: [LinkEndpoint(url: "https://hub.example.com/persona/", kind: "name")],
            passive: false
        )
        XCTAssertEqual(url?.absoluteString, "https://hub.example.com/persona/")
    }

    func testPassiveModeUsesOnlyTheCurrentServerURL() {
        let activeEndpoint = LinkEndpoint(url: "https://other.example.com/persona/", kind: "lan")
        let connectedURL = LinkModel.browserURL(
            status: status("listening", mode: "passive", webURL: "https://hub.example.com/persona/"),
            paired: true,
            endpoints: [activeEndpoint],
            passive: true
        )
        XCTAssertEqual(connectedURL?.absoluteString, "https://hub.example.com/persona/")

        let unknown = LinkModel.browserURL(status: status("listening", mode: "passive"), paired: true,
                                            endpoints: [activeEndpoint], passive: true)
        XCTAssertNil(unknown)
    }

    func testNoURLUnpairedAndInvalidURLsHideTheAction() {
        let saved = [LinkEndpoint(url: "https://hub.example.com/persona/", kind: "lan")]
        XCTAssertNil(LinkModel.browserURL(status: status("unpaired"), paired: true, endpoints: saved, passive: false))
        XCTAssertNil(LinkModel.browserURL(status: nil, paired: false, endpoints: saved, passive: false))
        XCTAssertNil(LinkModel.browserURL(status: status("connected", address: "wss://hub.example.com"),
                                          paired: false, endpoints: [], passive: false))
        XCTAssertNil(LinkModel.browserURL(status: status("connected", address: "user@example.com"),
                                          paired: false, endpoints: [], passive: false))
    }

    func testBrowserMenuActionRequiresExplicitEnablementAndKnownURLAcrossStates() {
        let model = LinkModel()
        let live = status(address: "https://192.0.2.10:8443/persona/", webURL: "https://hub.example.com/reverse-proxy/")
        model.show(live, endpoints: [], machine: "macbook")
        XCTAssertFalse(model.showsMenuPlacement(.openBrowser))
        XCTAssertNotNil(model.browserURL)

        model.show(live, endpoints: [], machine: "macbook", showBrowserInMenu: true)
        XCTAssertTrue(model.showsMenuPlacement(.openBrowser) && model.browserURL != nil)

        model.show(status("listening", mode: "passive"), endpoints: [], machine: nil,
                   passive: PassivePairing(paired: true), showBrowserInMenu: true)
        XCTAssertTrue(model.showBrowserInMenu)
        XCTAssertNil(model.browserURL)
        XCTAssertFalse(model.showsMenuPlacement(.openBrowser) && model.browserURL != nil)

        model.show(LinkStatus(state: "unpaired"), endpoints: [], machine: nil, showBrowserInMenu: true)
        XCTAssertFalse(model.paired)
        XCTAssertNil(model.browserURL)
    }

    func testBrowserMenuArgumentsOnlyChangeTheLocalPreference() {
        XCTAssertEqual(LinkModel.browserMenuArguments(true), ["browser-menu", "on"])
        XCTAssertEqual(LinkModel.browserMenuArguments(false), ["browser-menu", "off"])
        XCTAssertFalse(LinkModel.browserMenuArguments(true).contains("reconnect"))
    }

    func testSanitizerRejectsAmbiguousURLsAndRemovesSecrets() {
        XCTAssertEqual(
            LinkModel.sanitizedBrowserURL("https://user:pass@hub.example.com/%2Fproxy/" +
                                          "?token=secret#access_token=secret")?.absoluteString,
            "https://hub.example.com/%2Fproxy/"
        )
        XCTAssertEqual(LinkModel.sanitizedBrowserURL("http://127.0.0.1:18660/persona/")?.absoluteString,
                       "http://127.0.0.1:18660/persona/")
        for raw in [
            "https://hub.example.com/white space",
            "https://hub.example.com\\@other.example.com",
            "https://",
            "ftp://hub.example.com/persona/",
            "persona://link?token=secret",
        ] {
            XCTAssertNil(LinkModel.sanitizedBrowserURL(raw), raw)
        }
    }
}
