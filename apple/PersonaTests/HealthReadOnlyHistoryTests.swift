import Foundation
import Testing
@testable import Persona
import PersonaWire

/// Permanent host-owned Health read-only history & export tests (#41753, part of #38391).
@MainActor
struct HealthReadOnlyHistoryTests {
    @Test func queryParametersNormalizeCursorLimitAndSampleTypes() {
        let intake = HealthHistory.queryParameters(
            for: .intake,
            query: .init(after: " 0 ", limit: 5000, types: ["steps", "sleep"])
        )
        #expect(intake == ["space": "health", "limit": "1000"])

        let lowLimit = HealthHistory.queryParameters(
            for: .strength,
            query: .init(after: "42", limit: 0, types: ["steps"])
        )
        #expect(lowLimit == ["space": "health", "after": "42", "limit": "1"])

        let invalidCursor = HealthHistory.queryParameters(
            for: .samples,
            query: .init(after: "-5", limit: 50, types: [" steps ", "", "heart_rate"])
        )
        #expect(invalidCursor == ["space": "health", "limit": "50", "types": "steps,heart_rate"])

        let manyTypes = (0..<250).map { "type_\($0)" }
        let capped = HealthHistory.queryParameters(for: .samples, query: .init(types: manyTypes))
        #expect(capped["types"]?.split(separator: ",").count == HealthHistory.maxSampleTypes)
    }

    @Test func effectiveManagerEnforcesStrictDefaultIsolation() {
        #expect(HealthHistory.effectiveManager(manager: nil, defaultManager: "mgr-default") == nil)
        #expect(HealthHistory.effectiveManager(manager: "   ", defaultManager: "mgr-default") == nil)
        #expect(HealthHistory.effectiveManager(manager: "mgr-default", defaultManager: "mgr-default") == nil)
        #expect(HealthHistory.effectiveManager(manager: "mgr-other", defaultManager: "mgr-default") == "mgr-other")
        #expect(HealthHistory.effectiveManager(manager: "mgr-other", defaultManager: nil) == "mgr-other")
    }

    @Test func parseExportFilenameSanitizesUntrustedHeaders() {
        #expect(HealthHistory.parseExportFilename(
            contentDisposition: #"attachment; filename="health-intake-2026.ndjson""#,
            dataset: .intake
        ) == "health-intake-2026.ndjson")
        #expect(HealthHistory.parseExportFilename(
            contentDisposition: "attachment; filename=custom-strength.ndjson; size=42",
            dataset: .strength
        ) == "custom-strength.ndjson")
        #expect(HealthHistory.parseExportFilename(
            contentDisposition: #"attachment; filename="../secret.ndjson""#,
            dataset: .samples
        ) == "health-samples-history.ndjson")
        #expect(HealthHistory.parseExportFilename(
            contentDisposition: #"attachment; filename="nested/path.ndjson""#,
            dataset: .intake
        ) == "health-intake-history.ndjson")
        #expect(HealthHistory.parseExportFilename(
            contentDisposition: "attachment; filename=\"bad\u{0000}name.ndjson\"",
            dataset: .intake
        ) == "health-intake-history.ndjson")
        #expect(HealthHistory.parseExportFilename(contentDisposition: nil, dataset: .strength) == "health-strength-history.ndjson")
    }

    @Test func apiClientReadsAllDatasetsWithStrictDefaultManagerIsolation() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/health/history/intake") { req in
            #expect(req.query["space"] == "health")
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(#"""
                {"changes":[{"id":"w1","kind":"water","amount":300,"at":"2026-12-24T08:00:00Z","note":"morning","seq":10,"created_at":"2026-12-24T08:00:00Z"}],
                 "next":"10","has_more":true}
                """#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/health/history/strength") { req in
            #expect(req.query["space"] == "health")
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(#"""
                {"changes":[{"id":"s1","exercise":"bench","exercise_name":"Bench Press","weight":80,"reps":8,"warmup":false,"at":"2026-12-24T09:00:00Z","seq":20,"created_at":"2026-12-24T09:00:00Z"}],
                 "next":"20","has_more":false}
                """#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/health/history/samples") { req in
            #expect(req.query["space"] == "health")
            #expect(req.query["types"] == "steps")
            #expect(req.headers[APIClient.managerHeader] == "mgr-explicit")
            return Data(#"""
                {"changes":[{"seq":30,"op":"upsert","uuid":"u1","revision":1,"type":"step_count","value":6400,"unit":"count","source_bundle_id":"com.apple.health","source_name":"Apple Watch","source_version":"11.0","generation":1}],
                 "next":"30","has_more":false,"high_water":"30"}
                """#.utf8)
        }

        // Even when the base client is scoped to a secondary assistant manager, default Health history omits X-Persona-Manager.
        let secondaryClient = hub.client.showing("mgr-secondary").manager("mgr-secondary")
        let intakePage = try await secondaryClient.healthIntakeHistory()
        #expect(intakePage.changes.count == 1)
        #expect(intakePage.changes[0].kind == "water")
        #expect(intakePage.next == "10")
        #expect(intakePage.hasMore == true)

        let strengthPage = try await secondaryClient.healthStrengthHistory()
        #expect(strengthPage.changes.first?.exerciseName == "Bench Press")
        #expect(strengthPage.hasMore == false)

        let samplePage = try await secondaryClient.healthSamplesHistory(
            query: .init(types: ["steps"], manager: "mgr-explicit", defaultManager: "mgr-default")
        )
        #expect(samplePage.changes.first?.uuid == "u1")
        #expect(samplePage.highWater == "30")
    }

    @Test func apiClientExportsNDJSONWithHeaderFilenameAndLineCount() async throws {
        let hub = FakeHub()
        let ndjson = """
        {"id":"w1","kind":"water","amount":250,"seq":1}
        {"id":"w2","kind":"protein","amount":30,"seq":2}

        """
        hub.on("GET", "/api/v1/assistant/health/history/intake/export") { req in
            #expect(req.query["space"] == "health")
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(ndjson.utf8)
        }

        var client = hub.client.showing("mgr-secondary")
        client.transportResponseHeaders = { path, _ in
            path == "/api/v1/assistant/health/history/intake/export"
                ? ["Content-Disposition": #"attachment; filename="health-intake-export.ndjson""#]
                : [:]
        }
        let exported = try await client.exportHealthHistory(.intake)
        #expect(exported.dataset == .intake)
        #expect(exported.filename == "health-intake-export.ndjson")
        #expect(exported.recordCount == 2)
        #expect(exported.data == Data(ndjson.utf8))
    }

    @Test func historyModelPaginatesDeduplicatesAndLoadsReadOnlyCompanions() async throws {
        let hub = FakeHub()
        hub.on("GET", "/api/v1/assistant/health/history/intake") { req in
            #expect(req.headers[APIClient.managerHeader] == nil)
            if req.query["after"] == "2" {
                return Data(#"""
                    {"changes":[
                      {"id":"w2","kind":"water","amount":300,"at":"2026-12-24T09:00:00Z","note":"","seq":2,"created_at":"2026-12-24T09:00:00Z"},
                      {"id":"w3","kind":"protein","amount":25,"at":"2026-12-24T10:00:00Z","note":"shake","seq":3,"created_at":"2026-12-24T10:00:00Z"}
                    ],"next":"3","has_more":false}
                    """#.utf8)
            }
            return Data(#"""
                {"changes":[
                  {"id":"w1","kind":"water","amount":250,"at":"2026-12-24T08:00:00Z","note":"","seq":1,"created_at":"2026-12-24T08:00:00Z"},
                  {"id":"w2","kind":"water","amount":300,"at":"2026-12-24T09:00:00Z","note":"","seq":2,"created_at":"2026-12-24T09:00:00Z"}
                ],"next":"2","has_more":true}
                """#.utf8)
        }
        hub.on("GET", "/api/v1/machines/m1/health/reports") { req in
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(#"""
                {"reports":[{"name":"checkup.pdf","title":"Annual Checkup","record_path":"/h/reports/checkup.md","size":1024,"modified_at":"2026-12-20T08:00:00Z"}]}
                """#.utf8)
        }
        hub.on("GET", "/api/v1/machines/m1/file") { req in
            #expect(req.query["path"] == "/h/reports/checkup.md")
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(#"""
                {"path":"/h/reports/checkup.md","name":"checkup.md","size":24,"mime":"text/markdown","text":"All labs within range.","truncated":false,"is_dir":false}
                """#.utf8)
        }
        hub.on("GET", "/api/v1/assistant/memory") { req in
            #expect(req.query["space"] == "health")
            #expect(req.headers[APIClient.managerHeader] == nil)
            return Data(#"""
                {"files":[
                  {"name":"MEMORY.md","content":"- [Allergies](allergies.md)"},
                  {"name":"allergies.md","content":"---\ntitle: Allergies\ntype: user\n---\nPeanuts"}
                ]}
                """#.utf8)
        }

        let secondaryClient = hub.client.showing("mgr-secondary")
        let model = HealthReadOnlyHistoryModel(deps: .init(
            api: { secondaryClient },
            isDemo: { false },
            hubGroup: { "home" },
            healthMachineID: { "m1" },
            defaultManagerID: { "mgr-default" }
        ))

        await model.loadInitial(includeCompanions: true)
        #expect(model.currentState.intakeRows.map(\.id) == ["w1", "w2"])
        #expect(model.currentState.hasMore == true)
        #expect(model.reports.map(\.title) == ["Annual Checkup"])
        #expect(model.memoryEntries.map(\.title) == ["Allergies"])

        await model.loadMore()
        #expect(model.currentState.intakeRows.map(\.id) == ["w1", "w2", "w3"])
        #expect(model.currentState.hasMore == false)

        if let report = model.reports.first {
            await model.loadReportSummary(report)
            #expect(model.reportPreviews[report.id] == "All labs within range.")
        }
    }

    @Test func historyModelDropsStaleResponseWhenScopeChanges() async {
        let hubA = FakeHub(url: "https://hub-a.invalid")
        let hubB = FakeHub(url: "https://hub-b.invalid")
        hubA.onAsync("GET", "/api/v1/assistant/health/history/intake") { _ in
            try? await Task.sleep(for: .milliseconds(60))
            return Data(#"{"changes":[{"id":"a1","kind":"water","amount":100,"at":"2026-12-24T08:00:00Z","note":"","seq":1,"created_at":"2026-12-24T08:00:00Z"}],"next":"1","has_more":false}"#.utf8)
        }
        hubB.on("GET", "/api/v1/assistant/health/history/intake") { _ in
            Data(#"{"changes":[{"id":"b1","kind":"protein","amount":40,"at":"2026-12-24T09:00:00Z","note":"","seq":5,"created_at":"2026-12-24T09:00:00Z"}],"next":"5","has_more":false}"#.utf8)
        }

        var currentGroup = "group-a"
        var currentClient = hubA.client
        let model = HealthReadOnlyHistoryModel(deps: .init(
            api: { currentClient },
            isDemo: { false },
            hubGroup: { currentGroup },
            healthMachineID: { "m1" },
            defaultManagerID: { nil }
        ))

        let first = Task { await model.loadInitial(includeCompanions: false) }
        try? await Task.sleep(for: .milliseconds(15))
        currentGroup = "group-b"
        currentClient = hubB.client
        await model.loadInitial(includeCompanions: false)
        await first.value

        #expect(model.currentState.intakeRows.map(\.id) == ["b1"])
    }
}
