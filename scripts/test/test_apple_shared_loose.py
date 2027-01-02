#!/usr/bin/env python3
"""Code that moved out of the Apple host into a Swift package does not flow back (#7891, #7895, #49263, #49264, #50042, #49348, #49349, #51112, #50641).

Each group of files that moves adds its names here: the file may not reappear in its original directory,
and no Swift file in the app or extensions may define the moved types again.

  python3 scripts/test/test_apple_shared_loose.py
"""
from pathlib import Path
import re
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parent))
from test_apple_module_refs import blank  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]
APPLE = ROOT / "apple"

# (package, target) -> (original directory, files and directories that left it, types the target now owns)
MOVED = {
    ("PersonaAppCore", "PersonaAppCore"): (
        "Persona/App",
        ["CoalescedRefresh.swift", "HintWindow.swift"],
        [],
        ["CoalescedRefresh", "HintWindow"],
    ),
    ("PersonaAssistant", "PersonaAssistant"): (
        "Persona/Views/Assistant",
        ["AssistantStartDecision.swift", "ConversationOrder.swift"],
        [],
        ["AssistantStartDecision", "ConversationOrder"],
    ),
    ("PersonaAssistant", "PersonaAssistantUI"): (
        "Persona/Views/Assistant",
        ["ConversationRowLabel.swift"],
        [],
        ["ConversationRowLabel", "ConversationRowPresentation"],
    ),
    ("PersonaChat", "PersonaChat"): (
        "Persona/Views/Chat",
        ["ComposerBannerCoordinator.swift"],
        [],
        ["ComposerBannerCoordinator", "ComposerAdvisoryBanner"],
    ),
    ("PersonaClientInfo", "PersonaClientInfo"): (
        "Shared",
        ["AppVersion.swift", "RequestClientMetadata.swift"],
        [],
        ["AppVersion", "RequestClientMetadata"],
    ),
    # The host keeps the file as an adapter, not the value type (#50991).
    ("PersonaDesign", "PersonaDesign"): ("Shared/Design", [], [], ["SidebarMetrics"]),
    ("PersonaSettings", "PersonaSettings"): (
        "Persona/Views/Settings",
        ["ExtensionFieldValues.swift", "ExtensionChartGeometry.swift"],
        [],
        ["ExtensionFieldValues", "ExtensionChartGeometry"],
    ),
    ("PersonaWire", "PersonaWire"): (
        "Shared",
        ["JSONValue.swift", "AppClock.swift", "AssistantCardText.swift", "AssistantViewBlocks.swift", "BrowserCookies.swift", "ChatUserInputIndex.swift", "CloudflareAccess.swift", "ExtensionOperation.swift", "RetryIDs.swift", "SecretReference.swift", "TaskBrief.swift", "TextMemo.swift", "UsageWindows.swift", "TokenUsage.swift", "ModelID.swift", "Closeout.swift", "ExtensionAuthState.swift", "HubTransport.swift", "Keychain.swift", "MachineMetrics.swift", "StateCache.swift", "HubFanOut.swift", "SessionIdentity.swift"],
        ["Generated"],
        ["JSONValue", "JSON", "AppClock", "AssistantCardText", "AssistantViewBlocks", "BrowserCookie", "BrowserCookies", "BrowserCookieSite", "BrowserSiteList", "ChatUserInputIndex", "CloudflareAccess", "CloudflareAccessError", "CookieFile", "CookieFileSite", "ExtensionOperation", "ExtensionOperationStep", "HubAccess", "HubRedirects", "MachineUsageSeries", "MemoScope", "ModelID", "RetryIDs", "SecretReference", "TaskBrief", "TextMemo", "TokenFormat", "UsageAccount", "UsageCard", "UsageKind", "UsagePoint", "UsageRange", "UsageShare", "UsageTokens", "UsageWindow", "UsageWindows", "ClaimState", "Closeout", "Debouncer", "ExtensionAuth", "HubFanOut", "HubTransport", "InAppTunnelRoute", "Keychain", "KeychainAccess", "LocalProxyRoute", "MachineMetrics", "MachineRef", "MachineSystem", "MetricAlert", "MetricFormat", "MetricLevel", "MetricPoint", "MetricRange", "MetricSample", "OSFamily", "SSHRoute", "SessionKey", "StateCache", "Throttle", "WorkArtifact"],
    ),
    ("PersonaWire", "PersonaExtensionWire"): (
        "Shared",
        ["ExtensionActionValues.swift", "ExtensionStreamJSON.swift"],
        [],
        ["ExtensionActionInputError", "ExtensionActionValues", "ExtensionStreamSchema"],
    ),
}


def swift_files():
    for f in APPLE.rglob("*.swift"):
        parts = f.relative_to(APPLE).parts
        if parts[0] != "Packages" and "build" not in parts:  # other packages are separate modules
            yield f


class MovedCodeStaysMoved(unittest.TestCase):
    def test_packages_own_the_moved_files(self):
        for (package, target), (_, files, _, _) in MOVED.items():
            sources = APPLE / 'Packages' / package / 'Sources' / target
            for name in files:
                self.assertTrue((sources / name).is_file(), f"{package}/{target} is missing {name}")

    def test_files_do_not_reappear_in_the_host(self):
        for (_, target), (origin, files, dirs, _) in MOVED.items():
            for name in files + dirs:
                self.assertFalse((APPLE / origin / name).exists(), f"{name} lives in {target}")

    def test_settings_field_values_are_standalone(self):
        host = APPLE / 'Persona/Views/Settings'
        package = APPLE / 'Packages/PersonaSettings'
        self.assertFalse((host / 'ExtensionFieldValues.swift').exists())
        self.assertFalse((APPLE / 'PersonaTests/ExtensionFieldValuesTests.swift').exists())
        tests = package / 'Tests/PersonaSettingsTests/ExtensionFieldValuesTests.swift'
        for path in (tests, host / 'ExtensionFields.swift', host / 'ExtensionViewControlling.swift'):
            self.assertIn('import PersonaSettings', path.read_text().splitlines(), path)

    def test_settings_sources_stay_headless(self):
        # The host supplies the clock and the page's zone. Only chart geometry needs the wire product.
        for path in (APPLE / 'Packages/PersonaSettings/Sources').rglob('*.swift'):
            code = blank(path.read_text())
            imports = set(re.findall(r'\bimport\s+(\w+)', code))
            expected = 'PersonaExtensionWire' if path.name == 'ExtensionChartGeometry.swift' else 'Foundation'
            self.assertEqual(imports, {expected}, path)
            self.assertNotRegex(code, r'@_exported\b', path)
            self.assertNotRegex(code, r'\.(?:current|autoupdatingCurrent|now)\b|\bDate\(\)', path)

    def test_only_chart_geometry_moves_with_its_tests(self):
        host = APPLE / 'Persona/Views/Settings'
        package = APPLE / 'Packages/PersonaSettings'
        tests = package / 'Tests/PersonaSettingsTests/ExtensionChartGeometryTests.swift'
        self.assertFalse((APPLE / 'PersonaTests' / tests.name).exists())
        geometry_tests = blank(tests.read_text())
        self.assertIn('struct ExtensionChartGeometryTests', geometry_tests)
        self.assertEqual(set(re.findall(r'\bimport\s+(\w+)', geometry_tests)),
                         {'Foundation', 'PersonaExtensionWire', 'PersonaSettings', 'Testing'})
        self.assertNotRegex(geometry_tests, r'@_exported\b')
        for path in (tests, host / 'ExtensionChartV17.swift', host / 'ExtensionComponents.swift'):
            self.assertIn('import PersonaSettings', blank(path.read_text()).splitlines(), path)
        self.assertTrue((APPLE / 'Persona/DesignSystem/DataChart.swift').is_file())
        selection = APPLE / 'PersonaTests/DataChartSelectionTests.swift'
        selection_tests = blank(selection.read_text())
        self.assertIn('@testable import Persona', selection_tests.splitlines())
        self.assertIn('struct DataChartSelectionTests', selection_tests)
        self.assertFalse((tests.parent / selection.name).exists())

    def test_chat_composer_and_its_tests_use_the_package_directly(self):
        self.assertFalse((APPLE / 'Shared/ComposerBannerCoordinator.swift').exists())
        self.assertFalse((APPLE / 'PersonaTests/ComposerBannerCoordinatorTests.swift').exists())
        suite = APPLE / 'Packages/PersonaChat/Tests/PersonaChatTests/ComposerBannerCoordinatorTests.swift'
        code = blank(suite.read_text())
        self.assertRegex(code, r'(?m)^\s*(?:@testable\s+)?import\s+PersonaChat\s*$')
        self.assertNotRegex(code, r'\bimport\s+Persona\b')
        self.assertIn('struct ComposerBannerCoordinatorTests', code)
        host = blank((APPLE / 'Persona/Views/Chat/ChatComposerHost.swift').read_text())
        self.assertRegex(host, r'(?m)^\s*import\s+PersonaChat\s*$')
        self.assertIn('ComposerBannerCoordinator.advisory', host)

    def test_assistant_decisions_need_only_foundation(self):
        package = APPLE / 'Packages/PersonaAssistant'
        # Only the sibling UI target may use the package's design dependency.
        self.assertIn('.target(name: "PersonaAssistant")', (package / 'Package.swift').read_text())
        sources = sorted((package / 'Sources/PersonaAssistant').rglob('*.swift'))
        self.assertTrue(sources)
        for source in sources:
            code = blank(source.read_text())
            imports = set(re.findall(r'\bimport\s+`?(\w+)', code))
            self.assertFalse(imports - {'Foundation', 'Swift'}, f'{source.name} imports {imports}')
            self.assertNotRegex(code, r'\b(?:AppModel|PendingStart|Haptics|Session|APIClient|ConversationArrange)\b')
            self.assertNotRegex(code, r'@_exported\b')

    def test_only_the_label_leaves_the_movable_conversation_host(self):
        host = blank((APPLE / 'Persona/Views/Assistant/AutoConversationsView.swift').read_text())
        for marker in ('ForEach(shown) { s in row(s, among: ids)', 'ForEach(section.sessions)',
                       '.onMove { model.moveConversation(in: ids', 'guard section.movable else { return }',
                       'Button { open(s.key) } label:', 'ConversationRowLabel(', 'ConversationTitle(title)',
                       'titleFont: Theme.Font.body, detailFont: Theme.Font.label',
                       'rowSpacing: Theme.Space.m, lineSpacing: Theme.Space.xxs, markSpacing: Theme.Space.xs',
                       'AutoSourceMark(source: from, opener: opener)', 'RowStateMark(session: s)',
                       '.padding(.vertical, Theme.Space.xs)', '.contentShape(.rect)', '.sourceLabel([presentation.title]',
                       'source: filter == .all ? nil : from, opener: opener, [presentation.detail]',
                       '.moveDisabled(builtIn || among == nil)', '.contextMenu', '.swipeActions(',
                       'ConversationOrderMenu(id: s.sessionID, shown: among)'):
            self.assertIn(marker, host)
        sources = APPLE / 'Packages/PersonaAssistant/Sources/PersonaAssistantUI'
        label = blank((sources / 'ConversationRowLabel.swift').read_text())
        for marker in ('public nonisolated struct ConversationRowPresentation: Equatable, Sendable',
                       '#if canImport(SwiftUI)', 'public struct ConversationRowLabel<',
                       'HStack(spacing: rowSpacing)', 'VStack(alignment: .leading, spacing: lineSpacing)',
                       'HStack(spacing: markSpacing)', 'Spacer(minLength: markSpacing)'):
            self.assertIn(marker, label)
        self.assertEqual(label.count('.lineLimit(1)'), 2)
        for path in sources.rglob('*.swift'):
            self.assertNotRegex(blank(path.read_text()), r'@(?:State|Binding|Environment|AppStorage|escaping)\b'
                                r'|\b(?:AnyView|Button|NavigationLink|contextMenu|swipeActions|onMove|onTapGesture|List|ForEach)\b', path)

    def test_conversation_order_keeps_the_session_adapter_in_the_host(self):
        source = APPLE / 'Packages/PersonaAssistant/Sources/PersonaAssistant/ConversationOrder.swift'
        order = blank(source.read_text())
        self.assertIn('public nonisolated enum ConversationOrder', order)
        for method in ('sorted<Row>', 'afterMove', 'afterStep', 'move'):
            self.assertIn(f'public static func {method}(', order)
        self.assertIn('private static func keeping(', order)
        host = blank((APPLE / 'Persona/Views/Assistant/ConversationArrange.swift').read_text())
        self.assertIn('extension ConversationOrder', host)
        self.assertIn('static func sorted(_ rows: [Session], by order: [String]) -> [Session]', host)
        self.assertIn(r'sorted(rows, by: order, id: \.sessionID)', host)
        self.assertIn('class ConversationArrange', host)

    def test_conversation_order_tests_split_at_the_session_boundary(self):
        tests = APPLE / 'Packages/PersonaAssistant/Tests/PersonaAssistantTests/ConversationOrderTests.swift'
        pure = blank(tests.read_text())
        hosted = blank((APPLE / 'PersonaTests' / tests.name).read_text())
        self.assertIn('struct ConversationOrderTests', pure)
        self.assertEqual(set(re.findall(r'\bimport\s+(\w+)', pure)), {'Foundation', 'PersonaAssistant', 'Testing'})
        self.assertNotRegex(pure, r'@testable\b|@_exported\b|\b(?:Session|ConversationArrange|APIClient)\b')
        self.assertIn('@testable import Persona', hosted.splitlines())
        self.assertIn('struct ConversationOrderTests', hosted)
        self.assertIn('struct ConversationArrangeTests', hosted)
        self.assertIn('ConversationOrder.sorted(', hosted)
        for here, elsewhere, names in (
            (pure, hosted, ('noOrderLeavesTheActivityOrder', 'namedRowsComeFirstAndTheRestKeepTheirOrder',
                            'aMoveKeepsIdsAnotherDeviceListed', 'menuStepsUseTheSameRule',
                            'aStepInAFilteredListKeepsTheHiddenRowsInPlace', 'listOffsetsNameTheRowWhosePlaceItTakes')),
            (hosted, pure, ('savedOrderUsesSessionIDs', 'recentFollowsTheOrder', 'theOrderDecodesAndWritesAlone',
                            'aMoveShowsAtOnceAndKeepsTheHubsAnswer', 'aFailedWriteShowsTheHubsOrderAgain',
                            'anAnswerWithoutTheOrderIsAnOldHub', 'rapidMovesWriteOneAtATimeAndTheNewestStaysShown',
                            'anOlderFailedWriteLeavesTheNewerMoveShown')),
        ):
            for name in names:
                self.assertRegex(here, rf'@Test\s+func\s+{name}\(')
                self.assertNotIn(f'func {name}(', elsewhere)

    def test_assistant_callers_import_the_owner_directly(self):
        types = MOVED['PersonaAssistant', 'PersonaAssistant'][3]
        reference = re.compile(r'\b(?:' + '|'.join(types) + r')\b')
        for f in swift_files():
            text = f.read_text(encoding='utf-8')
            if 'PersonaAssistant' not in text and not any(name in text for name in types):
                continue
            code = blank(text)
            self.assertNotRegex(code, r'@_exported\s+import\s+PersonaAssistant\b', str(f))
            if reference.search(code):
                self.assertRegex(code, r'(?m)^import PersonaAssistant$', str(f))

    def test_sidebar_values_move_but_the_adapter_and_platform_checks_stay(self):
        package = APPLE / 'Packages/PersonaDesign'
        source = blank((package / 'Sources/PersonaDesign/SidebarMetrics.swift').read_text())
        self.assertIn('public nonisolated struct SidebarMetrics: Sendable', source)
        self.assertNotRegex(source, r'\bstatic\b|\bvar\b')
        adapter = blank((APPLE / 'Shared/Design/SidebarMetrics.swift').read_text())
        self.assertIn('import PersonaDesign', adapter.splitlines())
        self.assertIn('nonisolated enum Sidebar', adapter)
        self.assertIn('private static let metrics = SidebarMetrics()', adapter)
        self.assertNotRegex(adapter, r'\bstruct Metrics\b|@_exported\b')
        pure = blank((package / 'Tests/PersonaDesignTests/SidebarMetricsTests.swift').read_text())
        self.assertEqual(set(re.findall(r'\bimport\s+(\w+)', pure)), {'PersonaDesign', 'Testing'})
        self.assertIn('SidebarMetrics()', pure)
        hosted = (APPLE / 'PersonaTests/SidebarMetricsTests.swift').read_text()
        for marker in ('@testable import Persona', 'rowHeightsComeFromTheSidebarTokens', 'everyRowHasTheSidebarPadding',
                       'noLiteralSizesOrFontPoints', 'Theme.Sidebar.row >= Theme.Size.tapTarget', 'UIFont.preferredFont',
                       'PingFangSC-Regular', 'font.lineHeight <= room'):
            self.assertIn(marker, hosted)

    def test_types_are_not_defined_again(self):
        owners = {t: target for (_, target), (_, _, _, types) in MOVED.items() for t in types}
        names = '|'.join(map(re.escape, owners))
        declaration = re.compile(rf"^\s*(?:@?\w+\s+)*(?:enum|struct|class|actor)\s+({names})\b", re.M)
        for f in swift_files():
            text = f.read_text(encoding="utf-8")
            for t in declaration.findall(text):
                self.fail(f"{f.relative_to(ROOT).as_posix()} defines {t}, which {owners[t]} owns")

    def test_only_value_identity_tests_move_out_of_the_host(self):
        tests = APPLE / 'Packages/PersonaWire/Tests/PersonaWireTests/SessionIdentityTests.swift'
        pure = blank(tests.read_text())
        self.assertEqual(set(re.findall(r'\bimport\s+(\w+)', pure)), {'Foundation', 'PersonaWire', 'Testing'})
        self.assertIn('import PersonaWire', pure.splitlines())  # Exercise the public API.
        self.assertIn('func oldCacheKeysStillFindTheDefaultGroupOnly(', pure)
        self.assertIn('func anotherGroupsKeysCarryIt(', pure)
        self.assertIn('func defaultGroupKeysAreWhatTheyWere(', pure)
        self.assertFalse((APPLE / 'PersonaTests' / tests.name).exists())
        for suite, case in (
            ('MultiHubTests', 'onlyExternalPathsLookUpTheOwningGroup'),
            ('MultiHubTests', 'coldUnqualifiedChatFollowsItsOwningHub'),
            ('AgentsTabNavigationTests', 'explicitSelectionCancelsAnAgentOpenAndItsRestoreMarker'),
            ('PhoneChatsTests', 'newChatAndTargetedOpensBeatStaleRestoration'),
            ('Sync/SyncCacheIsolationTests', 'defaultCacheRetainsItsPathAndFormat'),
        ):
            hosted = blank((APPLE / 'PersonaTests' / f'{suite}.swift').read_text())
            self.assertIn('@testable import Persona', hosted.splitlines(), suite)
            self.assertIn(f'func {case}(', hosted, suite)

    def test_only_the_pure_refresh_suite_moved_to_the_package(self):
        host = APPLE / 'PersonaTests'
        package = APPLE / 'Packages/PersonaAppCore/Tests/PersonaAppCoreTests'
        self.assertFalse((host / 'CoalescedRefreshTests.swift').exists())
        pure = (package / 'CoalescedRefreshTests.swift').read_text()
        self.assertIn('import PersonaAppCore\n', pure)
        self.assertIn('struct CoalescedRefreshTests', pure)
        self.assertNotRegex(pure, r'\bimport\s+Persona\b')
        # Other hosted suites still call the bounded drain that used to live in the pure test file.
        self.assertIn('func waitForRefreshTest(', (host / 'RefreshTestSupport.swift').read_text())
        for suite in ('SessionRefreshTests', 'SessionHintsInSightTests'):
            text = (host / f'{suite}.swift').read_text()
            self.assertIn('@testable import Persona\n', text)
            self.assertIn('import PersonaAppCore\n', text)
            self.assertIn('SessionListModel<', text)


if __name__ == "__main__":
    unittest.main()
