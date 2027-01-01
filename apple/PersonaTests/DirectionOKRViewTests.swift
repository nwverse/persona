import Foundation
import PersonaWire
import TasksKernel
import TaskWorkspace
import Testing
@testable import Persona

/// View-model checks for the lightweight Direction OKR card. Network/state lifecycle tests live in the
/// TasksKernel package tests; these cover the app-only formatting and visibility rules.
@MainActor
struct DirectionOKRViewTests {
    @Test func metricFormattingPreservesZeroAndUnit() {
        #expect(DirectionOKRFormat.value(0, unit: "%") == "0%")
        #expect(DirectionOKRFormat.value(-0.001, unit: "ms") == "0 ms")
        #expect(DirectionOKRFormat.value(99.46, unit: "%") == "99.5%")
        #expect(DirectionOKRFormat.value(1800, unit: "ms") == "1,800 ms")
        #expect(DirectionOKRFormat.value(nil, unit: "%") == "—")
        #expect(DirectionOKRFormat.value(12, unit: nil) == "12")
    }

    @Test func statusesAreKnownAndHaveLabels() {
        for status in [DirectionOKRKRStatus.met, .partial, .notMet, .paused] {
            #expect(DirectionOKRFormat.statusLabel(status)?.isEmpty == false)
            _ = DirectionOKRFormat.statusLook(status)
        }
        #expect(DirectionOKRFormat.statusLabel(.unknown("future")) == nil)
    }

    @Test func cardOnlyRendersWhenOKROrMetricsAreEnabled() throws {
        let disabled = try snapshot(okrEnabled: false, metricsEnabled: false)
        let okrOnly = try snapshot(okrEnabled: true, metricsEnabled: false)
        let metricsOnly = try snapshot(okrEnabled: false, metricsEnabled: true)

        #expect(DirectionOKRContent.isVisible(disabled) == false)
        #expect(DirectionOKRContent.isVisible(okrOnly) == true)
        #expect(DirectionOKRContent.isVisible(metricsOnly) == true)

        #expect(DirectionOKRContent.headerTitle(okrOnly).isEmpty == false)
        #expect(DirectionOKRContent.headerTitle(metricsOnly).isEmpty == false)
    }

    @Test func metricsOnlyCardUsesObservationsHeaderAndStaysVisible() throws {
        let metricsOnly = try snapshot(okrEnabled: false, metricsEnabled: true)
        #expect(DirectionOKRContent.isVisible(metricsOnly))
        #expect(DirectionOKRContent.headerTitle(metricsOnly)
                == String(localized: "Independent observations [Direction OKR]"))
        // The refresh control lives in this header for a metrics-only card; an OKR card keeps the objective header.
        let okrOnly = try snapshot(okrEnabled: true, metricsEnabled: false)
        #expect(DirectionOKRContent.headerTitle(okrOnly)
                == String(localized: "Direction objective [Direction OKR]"))
    }

    @Test func tableColumnCountCoversHeaderlessRows() throws {
        let table = try JSONDecoder().decode(
            DirectionOKRMetricTable.self,
            from: Data(#"{"columns":[],"rows":[["A","B","C"],["D","E"]]}"#.utf8)
        )
        #expect(DirectionOKRModel.tableColumnCount(table) == 3)
    }

    @Test func linkedTaskInfoKeepsCurrentTitleAndStatus() {
        let info = DirectionOKRTaskInfo(id: "todo_demo_working", title: "Improve search", status: "Working")
        #expect(info.id == "todo_demo_working")
        #expect(info.title == "Improve search")
        #expect(info.status == "Working")
        #expect(DirectionOKRModel.shortTaskID("todo_demo_working") == "working")
        #expect(DirectionOKRModel.shortTaskID("task-123456789") == "23456789")
    }

    private func snapshot(okrEnabled: Bool, metricsEnabled: Bool) throws -> DirectionOKRSnapshot {
        let json = """
        {
          "direction_id": "d",
          "okr": {"direction_id":"d","revision":1,"enabled":\(okrEnabled),"objective":"","guardrails":[],"out_of_scope":[],"key_results":[]},
          "notes": {},
          "metrics": {"direction_id":"d","revision":1,"enabled":\(metricsEnabled),"metrics":[]},
          "points": {},
          "legacy_changed": false
        }
        """
        return try JSONDecoder().decode(DirectionOKRSnapshot.self, from: Data(json.utf8))
    }
}
