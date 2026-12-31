import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona
import PersonaWire

/// Cards only another app takes the answer to (`terminal_only: true`, `answer_in: "orca"`, #41220): verifies readable
/// layout, enabled reading disclosures, Orca guidance line, and absence of answer buttons in light & dark appearance.
/// Writes PNGs to `PERSONA_SHOTS` when that environment variable is set.
@MainActor @Suite(.serialized)
struct CardToReadShotTests {
    private static let orcaLine = String(localized: "This version of \("Orca") takes the answer only in \("Orca") itself, on the computer or in its phone app.")

    @Test(arguments: [ColorScheme.light, .dark])
    func planCardToRead(scheme: ColorScheme) async throws {
        // i18n-ignore
        let plan = """
        # 发布前迁移与回滚方案

        将旧版同步接口切换为游标分页，保证升级期间客户端不丢消息。

        ## 1. 数据库变更
        - 新增 `events_cursor_idx (session_id, seq DESC)` 联合索引，使用 `CONCURRENTLY` 在线建索引。
        - 保留旧偏移量字段一个发布周期，便于灰度期间零停机回滚。

        ## 2. 服务端切换
        - 优先响应 `cursor` 参数，缺失时按旧 `offset` 兜底。
        - 增加慢查询日志与 P99 延迟看板，超过 200ms 自动告警。

        ## 3. 验证与回滚
        - 预发环境回放最近 24 小时流量，核对顺序与去重结果。
        - 若错误率上升，关闭功能开关即可在 30 秒内切回旧路径。
        """
        let card = try makeCard(id: "shot-plan", kind: "plan", extra: ["plan": plan])
        let elements = try await renderCard(card, scheme: scheme, shotName: "card-to-read-plan-\(scheme == .dark ? "dark" : "light")",
                                            expectText: "发布前迁移与回滚方案")
        #expect(elements.contains { $0.label.contains(Self.orcaLine) })
        #expect(elements.contains { $0.traits.contains(.button) && ($0.id == "card-plan.expand" || $0.label == String(localized: "View plan full screen")) })
        assertNoAnswerButtons(elements)
    }

    @Test(arguments: [ColorScheme.light, .dark])
    func multiQuestionCardToRead(scheme: ColorScheme) async throws {
        // i18n-ignore
        let flattened = """
        1. 这次修复要合进哪个分支？
        • release (Recommended) — 同时回溯到当前发布分支，下个灰度版本生效
        • main — 只保留在主干，跟随下周常规发版

        2. 合并前要跑哪组回归测试？
        • 完整集成测试 — 约 8 分钟，覆盖历史同步与断线重连
        • 快速核心测试 — 约 2 分钟，仅覆盖改动模块

        3. 发布说明里要写这条改动吗？
        • 写入更新日志 — 面向用户简要说明行为变化
        • 仅内部记录 — 不出现在面向用户的更新说明中
        """
        let card = try makeCard(id: "shot-questions", kind: "question",
                                extra: ["questions": [["question": flattened, "options": [] as [[String: Any]]]]])
        let elements = try await renderCard(card, scheme: scheme, shotName: "card-to-read-questions-\(scheme == .dark ? "dark" : "light")",
                                            expectText: "这次修复要合进哪个分支")
        #expect(elements.contains { $0.label.contains(Self.orcaLine) })
        #expect(elements.contains { $0.label.contains(String(localized: "The Agent Has Several Questions")) })
        #expect(elements.contains { $0.traits.contains(.button) && $0.id == "card-to-read.details" })
        assertNoAnswerButtons(elements)
    }

    @Test(arguments: [ColorScheme.light, .dark])
    func longCommandCardToRead(scheme: ColorScheme) async throws {
        let command = [
            "set -euo pipefail",
            "git fetch origin main",
            "git diff --stat origin/main...HEAD",
            "go test ./server/internal/proto/... ./server/internal/node/agentexec/termhost/orcahost/...",
            "python3 scripts/privacy_check.py --range origin/main..HEAD",
            "python3 scripts/test/test_apple_l10n.py",
            "python3 scripts/test/test_apple_design_rules.py",
            "python3 scripts/test/test_apple_perf_patterns.py",
            "python3 scripts/test/test_apple_reading_content.py",
            "python3 scripts/ci/changed_ratchets.py --base origin/main --head HEAD",
            "echo 'All checks finished cleanly'",
        ].joined(separator: "\n")
        let card = try makeCard(id: "shot-command", kind: "permission",
                                extra: ["tool_name": "Bash", "summary": command, "tool_input": ["command": command]])
        let elements = try await renderCard(card, scheme: scheme, shotName: "card-to-read-command-\(scheme == .dark ? "dark" : "light")",
                                            expectText: "set -euo pipefail")
        #expect(elements.contains { $0.label.contains(Self.orcaLine) })
        #expect(elements.contains { $0.traits.contains(.button) && $0.id == "permission-command.expand" })
        assertNoAnswerButtons(elements)
    }

    // MARK: Helpers

    private func makeCard(id: String, kind: String, extra: [String: Any]) throws -> Interaction {
        var payload: [String: Any] = [
            "id": id,
            "machine_id": "m",
            "session_id": "s1",
            "kind": kind,
            "terminal_only": true,
            "answer_in": "orca",
        ]
        for (k, v) in extra { payload[k] = v }
        let data = try JSONSerialization.data(withJSONObject: payload)
        return try JSON.decoder.decode(Interaction.self, from: data)
    }

    private func renderCard(_ fixture: Interaction, scheme: ColorScheme, shotName: String, expectText: String) async throws -> [RuntimeCLI.Element] {
        let folder = FileManager.default.temporaryDirectory.appending(path: "card-to-read-shot-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: folder) }
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.forgetRestoredForTests()
        model.replaceInteractions("", [fixture])
        let card = try #require(model.interactions(for: fixture.sessionKey).first)
        let block = try #require(card.answerBlock(session: nil))

        try automation(true)
        defer { try? automation(false) }
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        defer { window.isHidden = true }
        window.frame = CGRect(x: 0, y: 0, width: 390, height: 640)
        window.overrideUserInterfaceStyle = scheme == .dark ? .dark : .light

        let margin = Theme.Space.l
        let cardView = VStack(alignment: .leading, spacing: Theme.Space.s) {
            InteractionPanel(interaction: card, locked: true)
            CardBlockedLine(block: block, key: card.sessionKey)
        }
        let host = UIHostingController(rootView: cardView
            .environment(model)
            .environment(\.cardRoom, 844)
            .environment(\.cardArea, 500)
            .environment(\.colorScheme, scheme)
            .dynamicTypeSize(.large)
            .padding(margin)
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
            .background(Theme.pageBackground))
        host.safeAreaRegions = []
        window.rootViewController = host
        window.isHidden = false
        window.layoutIfNeeded()

        var elements: [RuntimeCLI.Element] = []
        for _ in 0..<30 {
            try await Task.sleep(for: .milliseconds(100))
            elements = RuntimeCLI.elements(matching: [:]).filter { RuntimeCLI.view(of: $0.object)?.window === window }
            if elements.contains(where: { $0.label.contains(Self.orcaLine) && !$0.frame.isEmpty }),
               elements.contains(where: { $0.label.contains(expectText) }) {
                break
            }
        }
        try shot(window, shotName)
        return elements
    }

    private func assertNoAnswerButtons(_ elements: [RuntimeCLI.Element]) {
        let forbidden = [
            String(localized: "Allow [Notification Actions ce7ef2]"),
            String(localized: "Approve [Interaction Views 905819]"),
            String(localized: "Approve & Auto-Run"),
            String(localized: "Auto-Accept Edits"),
            String(localized: "Deny"),
            String(localized: "Send Back [Notification Actions a20f13]"),
            String(localized: "Submit"),
            String(localized: "Skip [Question Card]"),
            String(localized: "Hand Back to Computer"),
        ]
        for label in forbidden {
            #expect(!elements.contains { $0.traits.contains(.button) && $0.label == label }, "Unexpected answer button: \(label)")
        }
        #expect(!elements.contains { $0.id == "interaction-handback" || $0.id == "interaction-menu" })
    }

    private func shot(_ window: UIWindow, _ name: String) throws {
        guard let directory = ProcessInfo.processInfo.environment["PERSONA_SHOTS"], !directory.isEmpty else { return }
        let folder = URL(fileURLWithPath: directory, isDirectory: true)
        let image = UIGraphicsImageRenderer(bounds: window.bounds).image { _ in
            #expect(window.drawHierarchy(in: window.bounds, afterScreenUpdates: true))
        }
        let png = try #require(image.pngData())
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
        try png.write(to: folder.appending(path: name + ".png"))
    }

    private func automation(_ on: Bool) throws {
        let handle = try #require(dlopen("/usr/lib/libAccessibility.dylib", RTLD_NOW))
        defer { dlclose(handle) }
        let set = try #require(dlsym(handle, "_AXSSetAutomationEnabled"))
        typealias Enable = @convention(c) (Int32) -> Void
        unsafeBitCast(set, to: Enable.self)(on ? 1 : 0)
    }
}
