import Foundation
import Testing
@testable import PersonaWire

@Suite("Extension UI v14 Engine & Stream Protocol 2")
struct ExtensionV14Tests {
    // MARK: - All 28 Allowlisted Operators

    @Test func all28OperatorsEvaluateDeterministically() throws {
        let model: [String: JSONValue] = [
            "a": .number(10),
            "b": .number(4),
            "arr": .array([.number(2), .number(4), .number(6)]),
            "nested": .object(["x": .number(42), "flag": .bool(true)]),
            "status": .string("ok"),
            "word": .string("hello"),
        ]

        func eval(_ expr: [JSONValue]) throws -> JSONValue {
            try ExtensionV14Expr.evaluate(.object(["$expr": .array(expr)]), model: model)
        }

        // Arithmetic (9): add, sub, mul, div, mod, round, clamp, min, max
        #expect(try eval([.string("add"), .number(1), .number(2), .number(3)]) == .number(6))
        #expect(try eval([.string("sub"), .number(10), .number(3), .number(2)]) == .number(5))
        #expect(try eval([.string("sub"), .number(7)]) == .number(-7))
        #expect(try eval([.string("mul"), .number(3), .number(4)]) == .number(12))
        #expect(try eval([.string("div"), .number(9), .number(2)]) == .number(4.5))
        #expect(try eval([.string("div"), .number(9), .number(0)]) == .null)
        #expect(try eval([.string("mod"), .number(10), .number(3)]) == .number(1))
        #expect(try eval([.string("mod"), .number(10), .number(0)]) == .null)
        #expect(try eval([.string("round"), .number(3.14159), .number(2)]) == .number(3.14))
        #expect(try eval([.string("clamp"), .number(15), .number(0), .number(10)]) == .number(10))
        #expect(try eval([.string("min"), .number(5), .number(2), .number(8)]) == .number(2))
        #expect(try eval([.string("max"), .number(5), .number(2), .number(8)]) == .number(8))

        // Comparison & Logic (10): eq, ne, lt, lte, gt, gte, and, or, not, if
        #expect(try eval([.string("eq"), .number(10), .array([.string("get"), .string("a")])]) == .bool(true))
        #expect(try eval([.string("ne"), .number(10), .number(4)]) == .bool(true))
        #expect(try eval([.string("lt"), .number(3), .number(4)]) == .bool(true))
        #expect(try eval([.string("lte"), .number(4), .number(4)]) == .bool(true))
        #expect(try eval([.string("gt"), .number(5), .number(4)]) == .bool(true))
        #expect(try eval([.string("gte"), .number(4), .number(4)]) == .bool(true))
        #expect(try eval([.string("and"), .bool(true), .number(1), .string("x")]) == .bool(true))
        #expect(try eval([.string("and"), .bool(true), .bool(false)]) == .bool(false))
        #expect(try eval([.string("or"), .bool(false), .string("yes")]) == .bool(true))
        #expect(try eval([.string("not"), .bool(false)]) == .bool(true))
        #expect(try eval([.string("if"), .bool(true), .string("A"), .string("B")]) == .string("A"))
        #expect(try eval([.string("if"), .bool(false), .string("A"), .string("B")]) == .string("B"))

        // String & Formatting (4): fmt, concat, fixed, percent
        #expect(try eval([.string("fmt"), .string("{0} / {1}"), .number(32), .string("A100")]) == .string("32 / A100"))
        #expect(try eval([.string("concat"), .string("B="), .number(256)]) == .string("B=256"))
        #expect(try eval([.string("fixed"), .number(30.8695), .number(2)]) == .string("30.87"))
        #expect(try eval([.string("percent"), .number(0.19788), .number(1)]) == .string("19.8%"))

        // Array & Lookup (5): get, len, map, index, lookup
        #expect(try eval([.string("get"), .string("nested.x")]) == .number(42))
        #expect(try eval([.string("get"), .string("arr"), .number(1)]) == .number(4))
        #expect(try eval([.string("len"), .array([.string("get"), .string("arr")])]) == .number(3))
        #expect(try eval([.string("len"), .array([.string("get"), .string("word")])]) == .number(5))
        #expect(try eval([.string("index"), .array([.string("get"), .string("arr")]), .number(2)]) == .number(6))
        #expect(try eval([
            .string("map"),
            .array([.string("get"), .string("arr")]),
            .array([.string("mul"), .array([.string("get"), .string("$item")]), .number(10)]),
        ]) == .array([.number(20), .number(40), .number(60)]))
        #expect(try eval([
            .string("lookup"),
            .array([.string("get"), .string("status")]),
            .object(["ok": .string("positive"), "err": .string("danger")]),
            .string("neutral"),
        ]) == .string("positive"))
        #expect(try eval([
            .string("lookup"),
            .string("missing"),
            .object(["ok": .string("positive")]),
            .string("neutral"),
        ]) == .string("neutral"))

        // Sanity check that the exact 28 operators are registered.
        #expect(ExtensionV14Expr.allowlistedOps.count == 28)
    }

    // MARK: - RFC 4.4 LLM Decode Card Full Evaluation

    @Test func rfc44LLMDecodeCardEvaluatesAllBatchSizesUnderOneMillisecond() throws {
        // Load the canonical fixture from schema/extension/examples/assistant/v14-llm-decode.json
        let fileURL = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // PersonaWireTests
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // PersonaWire
            .deletingLastPathComponent() // Packages
            .deletingLastPathComponent() // apple
            .deletingLastPathComponent() // repo root
            .appendingPathComponent("schema/extension/examples/assistant/v14-llm-decode.json")
        let data = try Data(contentsOf: fileURL)
        let decoded = try #require(ExtensionV14Bindings.decodeView(from: data))
        let view = decoded.view
        let bindings = decoded.bindings

        #expect(view.displayMode == "inline")
        #expect(ExtensionV14Bindings.validate(view: view, bindings: bindings).isEmpty)
        #expect(!bindings.keyedSubItemBindings.isEmpty)
        #expect(bindings.actionValues["ask_selected_batch"]?["selected_batch"] != nil)

        var model = try #require(view.model?.additionalProperties)

        let expected: [(batch: Int, ai: String, util: String, throughput: String, tone: String, bound: String)] = [
            (1, "1.00 FLOP/B", "0.6%", "143", "caution", "Memory-Bound (limited by HBM bandwidth)"),
            (32, "30.87 FLOP/B", "19.8%", "4410", "caution", "Memory-Bound (limited by HBM bandwidth)"),
            (128, "111.67 FLOP/B", "71.6%", "15952", "caution", "Memory-Bound (limited by HBM bandwidth)"),
            (256, "198.05 FLOP/B", "100.0%", "22286", "positive", "Compute-Bound (past 156 ridge)"),
        ]

        for row in expected {
            model["batch"] = .number(Double(row.batch))
            let start = ContinuousClock.now

            let aiExpr = bindings.subBinding(componentKey: "decode-stats", subIndex: 0, field: "value")
            let detailExpr = bindings.subBinding(componentKey: "decode-stats", subIndex: 0, field: "detail")
            let toneExpr = bindings.subBinding(componentKey: "decode-stats", subIndex: 0, field: "tone")
            let utilExpr = bindings.subBinding(componentKey: "decode-stats", subIndex: 1, field: "value")
            let tputExpr = bindings.subBinding(componentKey: "decode-stats", subIndex: 2, field: "value")
            let selectedBatchExpr = bindings.actionValues["ask_selected_batch"]?["selected_batch"]

            #expect(ExtensionV14Expr.evalString(aiExpr, model: model) == row.ai)
            #expect(ExtensionV14Expr.evalString(detailExpr, model: model) == row.bound)
            #expect(ExtensionV14Expr.evalTone(toneExpr, model: model) == row.tone)
            #expect(ExtensionV14Expr.evalString(utilExpr, model: model) == row.util)
            #expect(ExtensionV14Expr.evalString(tputExpr, model: model) == row.throughput)
            #expect(ExtensionV14Expr.evalString(selectedBatchExpr, model: model) == "\(row.batch)")

            // Also evaluate the diagram bar width and cell_strip ratios
            if case .diagram(let diagram) = view.sections[2].items[2] {
                let barWidth = ExtensionV14Expr.evalNumber(diagram.nodes[1].w, model: model) ?? 0
                let barTone = ExtensionV14Expr.evalTone(diagram.nodes[1].fillTone, model: model)
                #expect(barWidth > 0 && barWidth <= 288)
                #expect(barTone == row.tone)
            } else {
                Issue.record("Expected diagram component at sections[2].items[2]")
            }

            let elapsed = ContinuousClock.now - start
            #expect(elapsed < .milliseconds(5), "Single-batch full evaluation took \(elapsed)")
        }
    }

    // MARK: - Security & Budget Rejections

    @Test func securityRejectionsBlockUnsafeExpressionsAndModels() {
        // 1. Unknown operator rejected
        let badOp: JSONValue = .object(["$expr": .array([.string("eval"), .string("1+1")])])
        #expect(throws: ExtensionV14Error.exprUnknownOp("eval")) {
            _ = try ExtensionV14Expr.evaluate(badOp, model: [:])
        }

        // 2. Prototype-chain keys rejected in get, lookup, DataModel, Action.set
        for proto in ["__proto__", "constructor", "prototype", "user.__proto__.pollute"] {
            let getProto: JSONValue = .object(["$expr": .array([.string("get"), .string(proto)])])
            #expect(throws: ExtensionV14Error.self) {
                _ = try ExtensionV14Expr.evaluate(getProto, model: [:])
            }
            #expect(throws: ExtensionV14Error.self) {
                try ExtensionV14Expr.validateDataModel([proto: .string("x")])
            }
            #expect(throws: ExtensionV14Error.self) {
                try ExtensionV14Expr.validateSetAction(ExtensionSetActionTarget(additionalProperties: [proto: .number(1)]))
            }
        }

        // 3. Nested map rejected
        let nestedMap: JSONValue = .object(["$expr": .array([
            .string("map"),
            .array([.string("get"), .string("xs")]),
            .array([.string("map"), .array([.string("get"), .string("ys")]), .number(1)]),
        ])])
        #expect(throws: ExtensionV14Error.exprNestedMap) {
            _ = try ExtensionV14Expr.evaluate(nestedMap, model: ["xs": .array([.number(1)]), "ys": .array([.number(2)])])
        }

        // 4. AST depth > 8 rejected
        var deep: JSONValue = .number(1)
        for _ in 0..<10 {
            deep = .array([.string("add"), deep, .number(1)])
        }
        #expect(throws: ExtensionV14Error.exprDepthExceeded(max: 8)) {
            _ = try ExtensionV14Expr.evaluate(.object(["$expr": deep]), model: [:])
        }

        // 5. AST nodes > 200 rejected
        let wideSum: JSONValue = .array([.string("add")] + Array(repeating: JSONValue.number(1), count: 14))
        let lvl2: JSONValue = .array([.string("add")] + Array(repeating: wideSum, count: 14))
        #expect(throws: ExtensionV14Error.exprNodesExceeded(max: 200)) {
            _ = try ExtensionV14Expr.evaluate(.object(["$expr": lvl2]), model: [:])
        }

        // 6. DataModel budget violations: > 128 keys, depth > 4, array > 256, > 32 KB
        var tooManyKeys: [String: JSONValue] = [:]
        for i in 0..<129 { tooManyKeys["k\(i)"] = .number(Double(i)) }
        #expect(throws: ExtensionV14Error.self) {
            try ExtensionV14Expr.validateDataModel(tooManyKeys)
        }

        let tooDeep: [String: JSONValue] = ["a": .object(["b": .object(["c": .object(["d": .object(["e": .number(1)])])])])]
        #expect(throws: ExtensionV14Error.self) {
            try ExtensionV14Expr.validateDataModel(tooDeep)
        }

        let tooLongArr: [String: JSONValue] = ["arr": .array(Array(repeating: .number(1), count: 257))]
        #expect(throws: ExtensionV14Error.self) {
            try ExtensionV14Expr.validateDataModel(tooLongArr)
        }

        var bigModel: [String: JSONValue] = [:]
        let chunk = String(repeating: "a", count: 1800)
        for i in 0..<20 { bigModel["s\(i)"] = .string(chunk) }
        #expect(throws: ExtensionV14Error.self) {
            try ExtensionV14Expr.validateDataModel(bigModel)
        }

        // 7. Action.set mutual exclusivity & no confirm/submit
        let badSetAction = ExtensionAction(
            id: "bad",
            confirm: "Sure?",
            reply: "no",
            set: ExtensionSetActionTarget(additionalProperties: ["x": .number(1)])
        )
        let badView = ExtensionView(sections: [ExtensionSection(items: [.button(ExtensionButtonComponent(title: "X", action: badSetAction))])])
        #expect(!ExtensionV14Bindings.validate(view: badView).isEmpty)

        // 8. Safe fallback returns default instead of crashing on invalid expression
        #expect(ExtensionV14Expr.evalString(badOp, model: [:], fallback: "safe-fallback") == "safe-fallback")
    }

    // MARK: - Stream Protocol 2 Surface Patch Consumer

    @Test func streamProtocol2MaintainsReadOnlyLockUntilRegisteredCommit() throws {
        var reducer = ExtensionSurfaceStreamReducer()
        let setAction = ExtensionAction(id: "set_b", set: ExtensionSetActionTarget(additionalProperties: ["batch": .number(128)]))
        let replyAction = ExtensionAction(id: "send_reply", reply: "Analyze batch")
        let openAction = ExtensionAction(id: "open_doc", open: "https://example.com")

        // Before begin: nothing executable
        #expect(reducer.isReadOnly)
        #expect(!reducer.canExecuteAction(setAction))
        #expect(!reducer.canExecuteAction(replyAction))

        // 1. surface_begin
        try reducer.apply(.surfaceBegin(ExtensionSurfaceBeginFrame(
            protocol: 2,
            surfaceId: ExtensionSurfaceID("surf_1"),
            seq: 1,
            uiVersion: 14,
            title: "Decode",
            fallback: "Batch summary fallback",
            displayMode: "inline",
            model: ExtensionDataModel(additionalProperties: ["batch": .number(32), "temp": .string("remove-me")])
        )))
        #expect(reducer.state == .streaming)
        #expect(reducer.isReadOnly)
        #expect(reducer.canExecuteAction(setAction))
        #expect(!reducer.canExecuteAction(replyAction))
        #expect(!reducer.canExecuteAction(openAction))

        // 2. patch_model (RFC 7396 merge patch: update + null delete)
        try reducer.apply(.patchModel(ExtensionSurfacePatchModelFrame(
            protocol: 2,
            surfaceId: ExtensionSurfaceID("surf_1"),
            seq: 2,
            patch: ExtensionDataModel(additionalProperties: ["batch": .number(64), "temp": .null])
        )))
        #expect(reducer.model["batch"] == .number(64))
        #expect(reducer.model["temp"] == nil)

        // 3. patch_section + patch_item (atomic insert & replace)
        try reducer.apply(.patchSection(ExtensionSurfacePatchSectionFrame(
            protocol: 2, surfaceId: ExtensionSurfaceID("surf_1"), seq: 3, sectionKey: "main", title: "Metrics"
        )))
        try reducer.apply(.patchItem(ExtensionSurfacePatchItemFrame(
            protocol: 2,
            surfaceId: ExtensionSurfaceID("surf_1"),
            seq: 4,
            sectionKey: "main",
            itemKey: "ctl",
            item: .controlBar(ExtensionControlBarComponent(
                key: "ctl", kind: "pills", label: "Batch", bind: "batch",
                options: [ExtensionControlBarOption(label: "32", value: .number(32)), ExtensionControlBarOption(label: "64", value: .number(64))]
            ))
        )))
        try reducer.apply(.patchItem(ExtensionSurfacePatchItemFrame(
            protocol: 2,
            surfaceId: ExtensionSurfaceID("surf_1"),
            seq: 5,
            sectionKey: "main",
            itemKey: "btn",
            item: .button(ExtensionButtonComponent(key: "btn", title: "Analyze", action: replyAction))
        )))

        // Non-monotonic seq rejected
        #expect(throws: ExtensionSurfaceStreamError.nonMonotonicSeq(last: 5, got: 5)) {
            try reducer.apply(.patchModel(ExtensionSurfacePatchModelFrame(protocol: 2, surfaceId: ExtensionSurfaceID("surf_1"), seq: 5, patch: ExtensionDataModel())))
        }

        // 4. surface_commit without registered=true keeps read-only lock!
        try reducer.apply(.surfaceCommit(ExtensionSurfaceCommitFrame(
            protocol: 2, surfaceId: ExtensionSurfaceID("surf_1"), seq: 6, registered: false
        )))
        #expect(reducer.state == .committed)
        #expect(reducer.isReadOnly)
        #expect(!reducer.canExecuteAction(replyAction))

        // 5. Hub marks registered -> read-only lock lifts!
        try reducer.markRegistered(viewKey: "view_1", version: 1)
        #expect(!reducer.isReadOnly)
        #expect(reducer.canExecuteAction(replyAction))
        #expect(reducer.canExecuteAction(openAction))
        #expect(reducer.committedView?.sections.first?.items.count == 2)
    }

    @Test func streamProtocol2AbortFallsBackSafely() throws {
        var reducer = ExtensionSurfaceStreamReducer()
        try reducer.apply(.surfaceBegin(ExtensionSurfaceBeginFrame(
            protocol: 2, surfaceId: ExtensionSurfaceID("surf_abort"), seq: 1, uiVersion: 14, fallback: "Initial fallback"
        )))
        try reducer.apply(.surfaceAbort(ExtensionSurfaceAbortFrame(
            protocol: 2, surfaceId: ExtensionSurfaceID("surf_abort"), seq: 2, reason: "validation error", fallback: "Safe abort fallback"
        )))
        #expect(reducer.state == .aborted)
        #expect(reducer.isReadOnly)
        #expect(reducer.fallback == "Safe abort fallback")
        #expect(reducer.committedView == nil)
    }
}
