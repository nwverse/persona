import Foundation
import Testing
@testable import Persona
import PersonaWire

/// RFC #51834 Stage 5: the machine page's Browser section follows Machine.os, so Windows, Linux and
/// unknown computers never show macOS-only copy. CJK terms use Unicode escapes to keep this file ASCII.
@MainActor
struct BrowserOSTests {
    private static let zhApple = "\u{82F9}\u{679C}"
    private static let zhNotarization = "\u{516C}\u{8BC1}"
    private static let zhApplications = "\u{5E94}\u{7528}\u{7A0B}\u{5E8F}"
    private static let zhTouchIDPattern = "\\u89E6\\u63A7\\s*ID"
    private static let zhKeychain = "\u{94A5}\u{5319}\u{4E32}"
    private static let zhScreenSharing = "\u{5C4F}\u{5E55}\u{5171}\u{4EAB}"
    private static let zhUnlocked = "\u{5DF2}\u{89E3}\u{9501}"
    private static let zhSignIns = "\u{6D4F}\u{89C8}\u{5668}\u{767B}\u{5F55}"
    private static let zhThisComputer = "\u{8FD9}\u{53F0}\u{7535}\u{8111}"
    private static let zhThatComputer = "\u{90A3}\u{53F0}\u{7535}\u{8111}"
    private static let zhReady = "\u{5C31}\u{7EEA}"
    private static let zhBrowser = "\u{6D4F}\u{89C8}\u{5668}"
    private static let jaApple = "\u{30A2}\u{30C3}\u{30D7}\u{30EB}"
    private static let jaNotarization = "\u{516C}\u{8A3C}"
    private static let jaApplications = "\u{30A2}\u{30D7}\u{30EA}\u{30B1}\u{30FC}\u{30B7}\u{30E7}\u{30F3}"
    private static let jaKeychain = "\u{30AD}\u{30FC}\u{30C1}\u{30A7}\u{30FC}\u{30F3}"
    private static let jaScreenSharing = "\u{753B}\u{9762}\u{5171}\u{6709}"
    private static let jaUnlocked = "\u{30ED}\u{30C3}\u{30AF}\u{3092}\u{89E3}\u{9664}"
    private static let jaSignIns = "\u{30D6}\u{30E9}\u{30A6}\u{30B6}\u{306E}\u{30ED}\u{30B0}\u{30A4}\u{30F3}"
    private static let jaThisComputer = "\u{3053}\u{306E}\u{30B3}\u{30F3}\u{30D4}\u{30E5}\u{30FC}\u{30BF}\u{30FC}"
    private static let jaThatComputer = "\u{305D}\u{306E}\u{30B3}\u{30F3}\u{30D4}\u{30E5}\u{30FC}\u{30BF}\u{30FC}"
    private static let jaReady = "\u{6E96}\u{5099}\u{5B8C}\u{4E86}"
    private static let jaBrowser = "\u{30D6}\u{30E9}\u{30A6}\u{30B6}\u{30FC}"

    /// macOS-only wording, including the zh-Hans and ja equivalents, that must not appear for other OSes.
    private static let macOSPhrases: [(String, String)] = [
        ("Mac/macOS", #"(?i)(?<![A-Za-z])mac(?:os|book)?(?![a-z])"#),
        ("Apple", #"(?i)(?<![A-Za-z])apple(?![a-z])"#),
        ("notarized", #"(?i)notari[sz]"#),
        ("Applications", #"/Applications|(?<![A-Za-z])Applications(?![A-Za-z])"#),
        ("Touch ID", #"(?i)touch\s*id"#),
        ("Keychain", #"(?i)keychain"#),
        ("Screen Sharing", #"(?i)screen\s*sharing"#),
        ("Chinese Apple", zhApple),
        ("Chinese notarization", zhNotarization),
        ("Chinese Applications", zhApplications),
        ("Chinese Touch ID", zhTouchIDPattern),
        ("Chinese Keychain", zhKeychain),
        ("Chinese Screen Sharing", zhScreenSharing),
        ("Japanese Apple", jaApple),
        ("Japanese notarization", jaNotarization),
        ("Japanese Applications", jaApplications),
        ("Japanese Keychain", jaKeychain),
        ("Japanese Screen Sharing", jaScreenSharing),
    ]

    private func allStrings(os: BrowserOS, language: String) -> [String] {
        let locale = Locale(identifier: language)
        let c = BrowserCopy(os: os, locale: locale)
        var out = [
            c.allowDetail, c.installDetail, c.notInstalled, c.setupOpened, c.setupNeeded,
            c.notReady, c.ready, c.readySetup, c.readyImport, c.readyImportNone,
            c.analyticsOn, c.analyticsOff,
            c.installFailure(nil), c.installFailure("detail"),
            c.readyText(nil), c.readyText("1.0"),
        ]
        out += [c.unreadyHint, c.stepOpen, c.stepImport, c.stepFinish, c.stepRecheck, c.readyLinuxCDP].compactMap { $0 }
        out += BrowserGuide.setUpSteps(MachineBrowser(installed: true), os: os, locale: locale).map(\.text)
        let readyOn = MachineBrowser(installed: true, setUp: true, imported: false, analytics: "on", ready: true)
        let readyOff = MachineBrowser(installed: true, setUp: true, imported: true, analytics: "off", ready: true)
        out += BrowserGuide.readySteps(readyOn, os: os, locale: locale).map(\.text)
        out += BrowserGuide.readySteps(readyOff, os: os, locale: locale).map(\.text)
        return out
    }

    private func assertNoMacOSCopy(_ strings: [String], os: BrowserOS, language: String) {
        for text in strings {
            for (name, pattern) in Self.macOSPhrases {
                #expect(text.range(of: pattern, options: .regularExpression) == nil,
                        "\(os.rawValue)/\(language) leaked \(name): \(text)")
            }
        }
    }

    @Test func macOSPhrasePatternsAreValidRegularExpressions() throws {
        for (name, pattern) in Self.macOSPhrases {
            #expect(!name.isEmpty)
            _ = try NSRegularExpression(pattern: pattern)
        }
        let touchID = "\u{89E6}\u{63A7} ID"
        #expect(touchID.range(of: Self.zhTouchIDPattern, options: .regularExpression) != nil)
    }

    @Test func normalizesMachineOSLikeTheWeb() {
        #expect(BrowserOS.normalize("darwin") == .darwin)
        #expect(BrowserOS.normalize("macos") == .darwin)
        #expect(BrowserOS.normalize("mac") == .darwin)
        #expect(BrowserOS.normalize(" Darwin ") == .darwin)
        #expect(BrowserOS.normalize("macOS") == .darwin)
        #expect(BrowserOS.normalize("MAC") == .darwin)
        #expect(BrowserOS.normalize("linux") == .linux)
        #expect(BrowserOS.normalize(" LINUX ") == .linux)
        #expect(BrowserOS.normalize("linux-gnu") == .unknown)
        #expect(BrowserOS.normalize("windows") == .windows)
        #expect(BrowserOS.normalize("win32") == .windows)
        #expect(BrowserOS.normalize("WIN64") == .windows)
        #expect(BrowserOS.normalize("Windows 11") == .windows)
        #expect(BrowserOS.normalize("freebsd") == .unknown)
        #expect(BrowserOS.normalize("macosx") == .unknown)
        #expect(BrowserOS.normalize("") == .unknown)
        #expect(BrowserOS.normalize("   ") == .unknown)
        #expect(BrowserOS.normalize(nil) == .unknown)
    }

    @Test func sectionFallsBackToDarwinOnlyWhenOSIsAbsentOrBlank() {
        for os in [nil, "", "   ", "\n\t"] as [String?] {
            #expect(BrowserOS.forSection(os) == .darwin)
        }
        #expect(BrowserOS.forSection("freebsd") == .unknown)
        #expect(BrowserOS.forSection("unknown") == .unknown)
        #expect(BrowserOS.forSection("Unknown") == .unknown)
        #expect(BrowserOS.forSection(" debian ") == .unknown)
        #expect(BrowserOS.forSection("darwin") == .darwin)
        #expect(BrowserOS.forSection("macos") == .darwin)
        #expect(BrowserOS.forSection("mac") == .darwin)
        #expect(BrowserOS.forSection("linux") == .linux)
        #expect(BrowserOS.forSection("win32") == .windows)
    }

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func absentOrBlankOSKeepsMacOSCopyAndInlineVNC(_ language: String) {
        let locale = Locale(identifier: language)
        let darwin = BrowserCopy(os: .darwin, locale: locale)
        let sharing = MachineBrowser(screenSharing: true)
        for os in [nil, "", "   ", "\n\t"] as [String?] {
            let kind = BrowserOS.forSection(os)
            let c = BrowserCopy(os: kind, locale: locale)
            #expect(c.notInstalled == darwin.notInstalled)
            #expect(c.setupOpened == darwin.setupOpened)
            #expect(c.ready == darwin.ready && c.readyText("0.6.2") == darwin.readyText("0.6.2"))
            #expect(c.stepOpen == darwin.stepOpen && c.stepImport == darwin.stepImport)
            #expect(BrowserGuide.showsVNC(sharing, os: kind, liveScreenAvailable: true))
        }
    }

    @Test func inlineVNCOnlyOfferedForDarwin() {
        let sharing = MachineBrowser(screenSharing: true)
        #expect(BrowserGuide.showsVNC(sharing, os: .darwin, liveScreenAvailable: true))
        #expect(BrowserGuide.showsVNC(sharing, os: BrowserOS.forSection(nil), liveScreenAvailable: true))
        #expect(!BrowserGuide.showsVNC(sharing, os: .windows, liveScreenAvailable: true))
        #expect(!BrowserGuide.showsVNC(sharing, os: .linux, liveScreenAvailable: true))
        #expect(!BrowserGuide.showsVNC(sharing, os: .unknown, liveScreenAvailable: true))
        #expect(!BrowserGuide.showsVNC(sharing, os: BrowserOS.forSection("freebsd"), liveScreenAvailable: true))
        #expect(!BrowserGuide.showsVNC(sharing, os: .darwin, liveScreenAvailable: false))
        #expect(!BrowserGuide.showsVNC(MachineBrowser(screenSharing: false), os: .darwin, liveScreenAvailable: true))
    }

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func reportedUnknownOSValuesRenderGenericCopy(_ language: String) {
        let locale = Locale(identifier: language)
        let generic = BrowserCopy(os: .unknown, locale: locale)
        let darwin = BrowserCopy(os: .darwin, locale: locale)
        let computer = language == "zh-Hans" ? Self.zhThisComputer : language == "ja" ? Self.jaThisComputer : "this computer"
        let thatComputer = language == "zh-Hans" ? Self.zhThatComputer : language == "ja" ? Self.jaThatComputer : "that computer"
        for reported in ["freebsd", "unknown", "Unknown", "debian"] {
            let kind = BrowserOS.forSection(reported)
            #expect(kind == .unknown)
            let c = BrowserCopy(os: kind, locale: locale)
            #expect(c.allowDetail == generic.allowDetail && c.notReady == generic.notReady)
            #expect(c.readyText(nil) == generic.readyText(nil) && c.readyText("1.0") == generic.readyText("1.0"))
            #expect(c.unreadyHint == nil)
            #expect(c.notInstalled != darwin.notInstalled)
            #expect(c.allowDetail.contains(computer))
            #expect(c.installDetail.contains("https://lite.ego.app/"))
            assertNoMacOSCopy(allStrings(os: kind, language: language), os: kind, language: language)
            let steps = BrowserGuide.setUpSteps(MachineBrowser(installed: true), os: kind, locale: locale)
            #expect(steps.map(\.id) == ["open", "import", "finish", "recheck"])
            #expect(steps[0].text.contains(thatComputer))
        }
    }

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func windowsLinuxAndUnknownHaveNoMacOSCopy(_ language: String) {
        for os in [BrowserOS.windows, .linux, .unknown] {
            assertNoMacOSCopy(allStrings(os: os, language: language), os: os, language: language)
        }
    }

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func darwinPreservesExistingMacOSCopy(_ language: String) {
        let locale = Locale(identifier: language)
        let c = BrowserCopy(os: .darwin, locale: locale)
        switch language {
        case "en":
            #expect(c.notInstalled == "ego lite isn't installed on this Mac yet")
            #expect(c.ready == "Ready \u{00B7} the assistant can use this browser")
            #expect(c.readyText("0.6.2") == "Ready \u{00B7} the assistant can use this browser \u{00B7} ego lite 0.6.2")
            #expect(c.installDetail.contains("Apple's notarization"))
            #expect(c.stepOpen?.contains("Screen Sharing") == true)
            #expect(c.stepImport?.contains("keychain password") == true)
            #expect(c.analyticsOn.contains("that Mac"))
        case "zh-Hans":
            #expect(c.notInstalled.contains("Mac") && c.notInstalled.contains("ego lite"))
            #expect(c.ready.contains(Self.zhReady))
            #expect(c.readyText("0.6.2").contains("0.6.2") && c.readyText("0.6.2").contains("ego lite"))
            #expect(c.installDetail.contains(Self.zhNotarization))
            #expect(c.stepOpen?.contains(Self.zhScreenSharing) == true)
            #expect(c.stepImport?.contains(Self.zhKeychain) == true)
            #expect(c.analyticsOn.contains("Mac"))
        default:
            #expect(c.notInstalled.contains("Mac") && c.notInstalled.contains("ego lite"))
            #expect(c.ready.contains(Self.jaReady))
            #expect(c.readyText("0.6.2").contains("0.6.2") && c.readyText("0.6.2").contains("ego lite"))
            #expect(c.installDetail.contains(Self.jaNotarization))
            #expect(c.stepOpen?.contains(Self.jaScreenSharing) == true)
            #expect(c.stepImport?.contains(Self.jaKeychain) == true)
            #expect(c.analyticsOn.contains("Mac"))
        }
        #expect(c.unreadyHint == nil && c.readyLinuxCDP == nil)
        let setup = BrowserGuide.setUpSteps(MachineBrowser(installed: true), os: .darwin, locale: locale)
        #expect(setup.map(\.id) == ["open", "import", "finish", "recheck"])
        #expect(setup[0].text == c.stepOpen && setup[1].text == c.stepImport)
        let readyOn = BrowserGuide.readySteps(MachineBrowser(installed: true, setUp: true, imported: false, analytics: "on", ready: true),
                                              os: .darwin, locale: locale)
        #expect(readyOn.map(\.id) == ["setup", "import", "analytics"])
        #expect(readyOn[2].text == c.analyticsOn && !readyOn[2].done)
        let readyOff = BrowserGuide.readySteps(MachineBrowser(installed: true, setUp: true, imported: true, analytics: "off", ready: true),
                                               os: .darwin, locale: locale)
        #expect(readyOff.map(\.id) == ["setup", "import", "analytics"])
        #expect(readyOff.allSatisfy(\.done) && readyOff[1].text == c.readyImport)
    }

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func windowsGuidanceCoversEgoLiteInstallSetupAndTakeover(_ language: String) {
        let locale = Locale(identifier: language)
        let c = BrowserCopy(os: .windows, locale: locale)
        #expect(c.allowDetail.contains("Windows"))
        #expect(c.installDetail.contains("winget") && c.installDetail.contains("https://lite.ego.app/"))
        #expect(c.notInstalled.contains("Windows"))
        #expect(c.setupOpened.contains("Windows"))
        let setup = BrowserGuide.setUpSteps(MachineBrowser(installed: true), os: .windows, locale: locale)
        #expect(setup.map(\.id) == ["open", "import", "finish", "recheck"])
        let unlocked = language == "zh-Hans" ? Self.zhUnlocked : language == "ja" ? Self.jaUnlocked : "unlocked"
        #expect(setup[0].text.contains(unlocked))
        #expect(c.unreadyHint?.contains("Windows") == true)
        #expect(c.readyText("1.0").contains("Windows") && c.readyText("1.0").contains("ego lite 1.0"))
        #expect(c.analyticsOn.contains("Windows"))
    }

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func linuxGuidanceUsesLocalChromiumCDPWithoutInstallSteps(_ language: String) {
        let locale = Locale(identifier: language)
        let c = BrowserCopy(os: .linux, locale: locale)
        #expect(c.allowDetail.contains("Chromium") && !c.allowDetail.contains("ego lite"))
        #expect(c.notReady.contains("Chromium") && c.notReady.contains("CDP"))
        #expect(c.unreadyHint?.contains("--remote-debugging-port=<port>") == true)
        #expect(c.unreadyHint?.contains("PERSONA_BROWSER_CDP_PORT") == true)
        #expect(c.unreadyHint?.contains("PERSONA_BROWSER_CDP_URL") == true)
        let signIns = language == "zh-Hans" ? Self.zhSignIns : language == "ja" ? Self.jaSignIns : "Browser Sign-ins"
        #expect(c.unreadyHint?.contains(signIns) == true)
        #expect(BrowserGuide.setUpSteps(MachineBrowser(installed: true), os: .linux, locale: locale).isEmpty)
        let ready = BrowserGuide.readySteps(MachineBrowser(installed: true, setUp: true, imported: true, analytics: "on", ready: true),
                                            os: .linux, locale: locale)
        #expect(ready.map(\.id) == ["setup"] && ready[0].done)
        #expect(ready[0].text.contains("Chromium") && ready[0].text.contains("CDP"))
        #expect(c.readyText(nil).contains("Linux"))
        #expect(c.readyText("130.0").contains("Linux") && c.readyText("130.0").contains("130.0"))
        #expect(!c.readyText(nil).contains("ego lite") && !c.readyText("130.0").contains("ego lite"))
    }

    @Test(arguments: ["en", "zh-Hans", "ja"])
    func unknownGuidanceIsGenericWithoutMacOSTakeover(_ language: String) {
        let locale = Locale(identifier: language)
        let c = BrowserCopy(os: .unknown, locale: locale)
        let computer = language == "zh-Hans" ? Self.zhThisComputer : language == "ja" ? Self.jaThisComputer : "this computer"
        #expect(c.allowDetail.contains(computer))
        #expect(c.installDetail.contains("https://lite.ego.app/"))
        switch language {
        case "en":
            #expect(c.notReady == "The browser isn't working yet")
        case "zh-Hans":
            #expect(c.notReady.contains(Self.zhBrowser) && !c.notReady.contains("ego"))
        default:
            #expect(c.notReady.contains(Self.jaBrowser) && !c.notReady.contains("ego"))
        }
        #expect(c.unreadyHint == nil && c.readyLinuxCDP == nil)
        #expect(c.readyText(nil).contains(computer))
        let setup = BrowserGuide.setUpSteps(MachineBrowser(installed: true), os: .unknown, locale: locale)
        #expect(setup.map(\.id) == ["open", "import", "finish", "recheck"])
        let thatComputer = language == "zh-Hans" ? Self.zhThatComputer : language == "ja" ? Self.jaThatComputer : "that computer"
        #expect(setup[0].text.contains(thatComputer))
    }

    @Test func stateMachineFollowsTheOSFamily() {
        let missing = MachineBrowser(enabled: true, installed: false)
        #expect(BrowserGuide.view(missing, online: false, os: .windows) == BrowserView(os: .windows, phase: .offline))
        #expect(BrowserGuide.view(missing, online: true, os: .windows)
                == BrowserView(os: .windows, phase: .install(failed: false, error: nil, retry: false)))
        let failed = MachineBrowser(enabled: true, installed: false, job: ComputerJob(kind: "install", state: "failed", error: "winget failed"))
        #expect(BrowserGuide.view(failed, online: true, os: .windows)
                == BrowserView(os: .windows, phase: .install(failed: true, error: "winget failed", retry: true)))
        let running = MachineBrowser(enabled: true, installed: false, job: ComputerJob(kind: "install", state: "running", step: "Installing"))
        #expect(BrowserGuide.view(running, online: true, os: .windows)
                == BrowserView(os: .windows, phase: .installing(step: "Installing")))
        let setup = MachineBrowser(enabled: true, installed: true, setUp: false, job: ComputerJob(kind: "open", state: "running"))
        #expect(BrowserGuide.view(setup, online: true, os: .windows)
                == BrowserView(os: .windows, phase: .setup(opened: true, running: true)))
        let unready = MachineBrowser(enabled: true, installed: true, setUp: true, ready: false)
        #expect(BrowserGuide.view(unready, online: true, os: .unknown) == BrowserView(os: .unknown, phase: .unready(note: nil)))
        let ready = MachineBrowser(enabled: true, installed: true, version: "0.6.2", setUp: true, ready: true)
        #expect(BrowserGuide.view(ready, online: true, os: .darwin) == BrowserView(os: .darwin, phase: .ready(version: "0.6.2")))

        // Linux never offers ego lite install or first-run setup, even when the hub reports those fields false.
        let linuxUnconfigured = MachineBrowser(enabled: true, installed: false, setUp: false, ready: false, note: "CDP not configured")
        #expect(BrowserGuide.view(linuxUnconfigured, online: true, os: .linux)
                == BrowserView(os: .linux, phase: .unready(note: "CDP not configured")))
        let linuxReady = MachineBrowser(enabled: true, installed: false, version: "130.0", ready: true)
        #expect(BrowserGuide.view(linuxReady, online: true, os: .linux)
                == BrowserView(os: .linux, phase: .ready(version: "130.0")))
    }

    @Test func watchingFollowsTheOSFamilyAndVisibility() {
        let job = MachineBrowser(enabled: true, job: ComputerJob(kind: "install", state: "running"))
        #expect(BrowserGuide.watching(job, online: true, os: .darwin))
        #expect(BrowserGuide.watching(job, online: true, os: .windows))
        #expect(!BrowserGuide.watching(job, online: true, os: .linux))
        #expect(!BrowserGuide.watching(job, online: false, os: .darwin))
        #expect(!BrowserGuide.watching(MachineBrowser(enabled: false, job: ComputerJob(kind: "install", state: "running")), online: true, os: .windows))
        let opened = MachineBrowser(enabled: true, installed: true, setUp: false, job: ComputerJob(kind: "open", state: "done"))
        #expect(BrowserGuide.watching(opened, online: true, os: .unknown))
        #expect(!BrowserGuide.watching(opened, online: true, os: .linux))
    }
}
