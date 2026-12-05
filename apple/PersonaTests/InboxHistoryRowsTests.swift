import Foundation
import Testing
@testable import Persona

/// The Inbox History list's lines (#23228): a scheduled task's successes in a row fold into one line; a failure, a
/// skipped run, a held record, a reminder or another task's run ends the fold; each line's tile says kind and outcome.
@MainActor
struct InboxHistoryRowsTests {
    private func routine(_ id: String, task: String, status: String = "ok", title: String? = nil,
                         held: Bool = false) -> AssistantNotificationEntry {
        let record = AssistantNotification(id: id, kind: "routine_push", title: title ?? task, taskID: "task-\(task)",
                                           taskTitle: task, runStatus: status, held: held ? true : nil,
                                           heldReason: held ? "ln_p1_held" : nil)
        return AssistantNotificationsLogic.entries(from: [record])[0]
    }

    private func reminder(_ id: String) -> AssistantNotificationEntry {
        AssistantNotificationsLogic.entries(from: [AssistantNotification(id: id, title: "Flight leaves at 16:40")])[0]
    }

    private func shape(_ items: [InboxHistoryItem]) -> [String] {
        items.map {
            switch $0 {
            case .record(let entry): entry.id
            case .runs(let runs): "\(runs.title)×" + runs.entries.map(\.id).joined(separator: "+")
            case .answer(let answer): answer.id
            case .decision(let decision): decision.id
            }
        }
    }

    @Test func successesOfOneTaskInARowFoldUnderTheTasksName() {
        let items = InboxHistoryRows.items([
            routine("r1", task: "Evening review"),
            routine("r2", task: "Morning brief"),
            routine("result", task: "Weekly report", title: "3 things done, 2 meetings tomorrow"),
            routine("r3", task: "Weekly report"),
            reminder("flight"),
            routine("r4", task: "Backup", status: "failed"),
        ])
        #expect(shape(items) == ["r1", "r2", "Weekly report×result+r3", "flight", "r4"])
    }

    @Test func anythingBetweenEndsTheFold() {
        let items = InboxHistoryRows.items([
            routine("a1", task: "A"),
            routine("a2", task: "A", status: "failed"),
            routine("a3", task: "A"),
            routine("a4", task: "A", status: "skipped"),
            routine("a5", task: "A"),
            routine("a6", task: "A", held: true),
            routine("a7", task: "A"),
            routine("b1", task: "B"),
        ])
        #expect(shape(items) == ["a1", "a2", "a3", "a4", "a5", "a6", "a7", "b1"])
    }

    @Test func aNewRunJoiningAtTheTopKeepsTheLine() throws {
        let before = InboxHistoryRows.items([routine("r2", task: "A"), routine("r1", task: "A")])
        let after = InboxHistoryRows.items([routine("r3", task: "A"), routine("r2", task: "A"), routine("r1", task: "A")])
        #expect(shape(after) == ["A×r3+r2+r1"])
        #expect(before.map(\.id) == after.map(\.id))
        #expect(InboxHistoryList.runs(holding: "r2", in: after) == after[0].id)
        #expect(InboxHistoryList.runs(holding: "r9", in: after) == nil)
    }

    /// VoiceOver reads a line's title, its second line and the exact time (`WhenText.exact`), never the short time the
    /// row shows: the long-press and the label are where the exact time lives.
    @Test func voiceOverReadsTheExactTime() throws {
        var cal = Calendar(identifier: .gregorian)
        cal.timeZone = try #require(TimeZone(identifier: "Asia/Shanghai"))
        let zh = Locale(identifier: "zh-Hans")
        let at = try #require(ISO8601DateFormatter().date(from: "2026-12-05T06:41:00+08:00"))
        let now = try #require(ISO8601DateFormatter().date(from: "2026-12-05T09:41:00+08:00"))
        let spoken = InboxHistoryRows.spoken(title: "Morning brief", detail: "Done", date: at, calendar: cal, locale: zh)
        #expect(spoken.hasPrefix("Morning brief"))
        #expect(spoken.contains("Done"))
        #expect(spoken.contains(WhenText.exact(at, calendar: cal, locale: zh)))
        #expect(spoken.contains("2026年12月5日 6:41")) // i18n-ignore: the exact time in zh-Hans
        #expect(!spoken.contains(WhenText.text(at, now: now, calendar: cal, locale: zh)))
        #expect(InboxHistoryRows.spoken(title: "Morning brief", detail: nil, date: nil) == "Morning brief")
    }

    @Test func tilesSayKindAndOutcome() throws {
        #expect(InboxHistoryRows.look(routine("ok", task: "A")) ==
            InboxHistoryLook(icon: Theme.Icon.schedule, tone: .positive, status: .done))
        #expect(InboxHistoryRows.look(routine("bad", task: "A", status: "failed")) ==
            InboxHistoryLook(icon: Theme.Icon.schedule, tone: .danger, status: .didNotRun))
        #expect(InboxHistoryRows.look(routine("skip", task: "A", status: "skipped")).status == .skipped)
        #expect(InboxHistoryRows.look(reminder("flight")) ==
            InboxHistoryLook(icon: Theme.Icon.notification, tone: .info, status: nil))
        let push = try JSONDecoder().decode(PushIntercept.self, from: Data(#"{"at":"2026-12-05T08:00:00Z","level":"P2","reason":"ln_p2_silent","title":"Agent finished"}"#.utf8))
        let held = AssistantNotificationEntry(id: "push", intercept: push, date: nil, title: "Agent finished", canAck: false,
                                              heldReason: .silent)
        #expect(InboxHistoryRows.look(held) == InboxHistoryLook(icon: Theme.Icon.muted, tone: .quiet, status: nil))
        #expect(InboxHistoryRows.foldKey(held) == nil)
    }
}
