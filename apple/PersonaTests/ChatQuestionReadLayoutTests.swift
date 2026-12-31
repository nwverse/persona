import Foundation
import XCTest
@testable import Persona

@MainActor
final class ChatQuestionReadLayoutTests: XCTestCase {
    private let target = ChatQuestionReadTarget(inputID: "question#0", answeredAt: nil)!

    func testDrawnPartIsMeasuredAgainstTheFullAnswer() {
        let parts = ChatQuestionReadLayout.Part(target: target, firstID: "answer", lastID: "last")
        let frames = [
            "answer": placement(y: 0, height: 35, part: parts),
            "middle": placement(y: 40, height: 35, part: parts),
            "last": placement(y: 80, height: 30, part: parts)
        ]
        func qualified(_ drawn: [String], top: CGFloat) -> [ChatQuestionReadTarget] {
            ChatQuestionReadLayout.qualified(drawn, viewport: rect(y: top, height: 100), placement: { frames[$0] })
        }
        XCTAssertTrue(qualified(["last"], top: 78).isEmpty)
        XCTAssertEqual(qualified(["last", "middle"], top: 55), [target])
        XCTAssertTrue(qualified(["another"], top: 55).isEmpty)
    }

    func testMiddlePartCanProveHalfTheViewportWhileBothEndpointsAreOutsideTheLazyLayout() {
        let parts = ChatQuestionReadLayout.Part(target: target, firstID: "answer", lastID: "last")
        let middle = placement(y: 50, height: 140, part: parts)
        func qualified(height: CGFloat) -> [ChatQuestionReadTarget] {
            ChatQuestionReadLayout.qualified(["middle"], viewport: rect(y: 0, height: height),
                                             placement: { $0 == "middle" ? middle : nil })
        }
        XCTAssertEqual(qualified(height: 100), [target])
        XCTAssertTrue(qualified(height: 99).isEmpty)
    }

    func testLayoutOnlyQueriesTheDrawnCandidateAndItsEndpoints() {
        let parts = ChatQuestionReadLayout.Part(target: target, firstID: "answer", lastID: "last")
        let middle = placement(y: 0, height: 100, part: parts)
        var measured: [String] = []
        let result = ChatQuestionReadLayout.qualified(["middle"], viewport: rect(y: 0, height: 100), placement: { id in
            measured.append(id)
            return id == "middle" ? middle : nil
        })
        XCTAssertEqual(result, [target])
        XCTAssertEqual(measured, ["middle", "answer", "last"])
    }

    func testCollapsedLazyRowDoesNotSupplyAnswerBounds() {
        let part = ChatQuestionReadLayout.Part(target: target, firstID: "answer", lastID: "answer")
        XCTAssertNil(ChatQuestionReadLayout.Placement(rect(y: 30, height: 1), part: part))
    }

    func testProjectionOnlyGivesTheCompletedAnswerAndItsOwningInputAReceipt() throws {
        let finishedInput = item(1, role: "user", text: "First question")
        let finishedReply = item(2, role: "assistant", text: "Finished answer")
        let runningInput = item(3, role: "user", text: "Second question")
        let runningReply = item(4, role: "assistant", text: "Working on it")
        let queuedInput = item(5, role: "user", text: "Third question")
        let blocks = ChatStore.rebuild([finishedInput, finishedReply, runningInput, runningReply, queuedInput], settled: nil).blocks
        let beforeQueue = ChatStore.rebuild([finishedInput, finishedReply, runningInput, runningReply], settled: nil).blocks
        let builder = ChatLines(openWork: [])
        let running = builder.build(beforeQueue, live: runningInput.id)
        let lines = builder.build(blocks, live: queuedInput.id)

        let first = try XCTUnwrap(running.first(where: { $0.id == finishedInput.id }))
        let answer = try XCTUnwrap(running.first(where: { $0.id == finishedReply.id })?.questionReadPart)
        let destination = ChatUserNavigation.line(for: .init(id: finishedInput.id, text: "", seq: 1, ordinal: 1), lines: running)
        XCTAssertEqual(destination?.questionRead, answer.target)
        XCTAssertEqual(first.questionRead?.id.rawValue, "1")
        XCTAssertEqual(answer.target.answeredAt, finishedReply.ts)
        XCTAssertNil(running.first(where: { $0.id == runningInput.id })?.questionRead)
        XCTAssertNil(running.first(where: { $0.id == runningReply.id })?.questionReadPart)
        XCTAssertNil(lines.first(where: { $0.id == queuedInput.id })?.questionRead)
    }

    func testModelErrorClearsTheInputsJumpReceipt() throws {
        let input = item(1, role: "user", text: "Question")
        let modelError = item(2, role: "assistant", text: "API Error: 500 unavailable")
        let blocks = ChatStore.rebuild([input, modelError], settled: nil).blocks
        let lines = ChatLines(openWork: []).build(blocks, live: nil)
        let prompt = try XCTUnwrap(lines.first(where: { $0.id == input.id }))
        XCTAssertNil(prompt.questionRead)
        XCTAssertTrue(lines.allSatisfy { $0.questionReadPart == nil })
    }

    func testPageOnlyCompletedReplyGetsReceiptAndQualifiesAsRead() throws {
        let finishedInput = item(1, role: "user", text: "Show latency")
        let finishedPage = pageItem(2, part: 1, title: "Latency by region")
        let runningInput = item(3, role: "user", text: "Next chart")
        let runningPage = pageItem(4, part: 1, title: "Error rate")
        let blocks = ChatStore.rebuild([finishedInput, finishedPage, runningInput, runningPage], settled: nil).blocks
        let lines = ChatLines(openWork: []).build(blocks, live: runningInput.id)

        let first = try XCTUnwrap(lines.first(where: { $0.id == finishedInput.id }))
        let answer = try XCTUnwrap(lines.first(where: { $0.id == finishedPage.id })?.questionReadPart)
        let destination = ChatUserNavigation.line(for: .init(id: finishedInput.id, text: "", seq: 1, ordinal: 1), lines: lines)
        XCTAssertEqual(destination?.questionRead, answer.target)
        XCTAssertEqual(first.questionRead?.id.rawValue, "1")
        XCTAssertEqual(answer.firstID, finishedPage.id)
        XCTAssertEqual(answer.lastID, finishedPage.id)
        XCTAssertEqual(answer.target.answeredAt, finishedPage.ts)

        // Live page-only turn must not receive a receipt yet.
        XCTAssertNil(lines.first(where: { $0.id == runningInput.id })?.questionRead)
        XCTAssertNil(lines.first(where: { $0.id == runningPage.id })?.questionReadPart)

        // Visibility threshold marks the page-only answer read at >=50% and ignores <50%.
        let fullVisible = placement(y: 10, height: 60, part: answer)
        let barelyVisible = placement(y: 80, height: 60, part: answer)
        XCTAssertEqual(ChatQuestionReadLayout.qualified([finishedPage.id], viewport: rect(y: 0, height: 100),
                                                        placement: { $0 == finishedPage.id ? fullVisible : nil }), [answer.target])
        XCTAssertTrue(ChatQuestionReadLayout.qualified([finishedPage.id], viewport: rect(y: 0, height: 100),
                                                       placement: { $0 == finishedPage.id ? barelyVisible : nil }).isEmpty)

        // Idle compaction after a page-only reply stays after the page and still attaches the receipt.
        var compact = Item(id: "3#0", seq: 3, ts: Date(timeIntervalSince1970: 3), role: "system", kind: .notice,
                           text: "Compacted", toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        compact.compact = Compaction(trigger: "idle", preTokens: nil, notes: nil)
        let compacted = ChatLines(openWork: []).build(ChatStore.rebuild([finishedInput, finishedPage, compact], settled: nil).blocks, live: nil)
        let compactedPage = try XCTUnwrap(compacted.first(where: { $0.id == finishedPage.id })?.questionReadPart)
        XCTAssertEqual(compacted.first(where: { $0.id == finishedInput.id })?.questionRead, compactedPage.target)
        XCTAssertEqual(compacted.last?.id, compact.id)

        // Narration + tool + page-only final answer folds narration and attaches receipt to the page.
        let narration = item(2, role: "assistant", text: "Gathering metrics...")
        let toolUse = Item(id: "3#0", seq: 3, ts: Date(timeIntervalSince1970: 3), role: "assistant", kind: .toolUse,
                           text: nil, toolUseID: "t1", toolName: "Bash", toolInput: nil, isError: nil, image: nil)
        let toolResult = Item(id: "4#0", seq: 4, ts: Date(timeIntervalSince1970: 4), role: "user", kind: .toolResult,
                              text: "ok", toolUseID: "t1", toolName: nil, toolInput: nil, isError: nil, image: nil)
        let finalPage = pageItem(5, part: 1, title: "Metrics")
        let narratedLines = ChatLines(openWork: []).build(
            ChatStore.rebuild([finishedInput, narration, toolUse, toolResult, finalPage], settled: nil).blocks, live: nil
        )
        let narratedPart = try XCTUnwrap(narratedLines.first(where: { $0.id == finalPage.id })?.questionReadPart)
        XCTAssertEqual(narratedLines.first(where: { $0.id == finishedInput.id })?.questionRead, narratedPart.target)
        XCTAssertEqual(narratedPart.firstID, finalPage.id)
        XCTAssertEqual(narratedPart.lastID, finalPage.id)
    }

    func testWordsAndPagesShareUnifiedQuestionReadSpan() throws {
        // Words + two companion pages share one unified read span from words through the last page.
        let input = item(1, role: "user", text: "Break down latency")
        let words = item(2, role: "assistant", text: "Europe rose above target.")
        let page1 = pageItem(2, part: 1, title: "Latency", ts: 3)
        let page2 = pageItem(2, part: 2, title: "Errors", ts: 4)
        let lines = ChatLines(openWork: []).build(ChatStore.rebuild([input, words, page1, page2], settled: nil).blocks, live: nil)

        let wordsPart = try XCTUnwrap(lines.first(where: { $0.id == words.id })?.questionReadPart)
        let page1Part = try XCTUnwrap(lines.first(where: { $0.id == page1.id })?.questionReadPart)
        let page2Part = try XCTUnwrap(lines.first(where: { $0.id == page2.id })?.questionReadPart)
        XCTAssertEqual(wordsPart, page1Part)
        XCTAssertEqual(page1Part, page2Part)
        XCTAssertEqual(wordsPart.firstID, words.id)
        XCTAssertEqual(wordsPart.lastID, page2.id)
        XCTAssertEqual(wordsPart.target.answeredAt, page2.ts)
        XCTAssertEqual(lines.first(where: { $0.id == input.id })?.questionRead, wordsPart.target)

        let frames = [
            words.id: placement(y: 0, height: 30, part: wordsPart),
            page1.id: placement(y: 35, height: 35, part: page1Part),
            page2.id: placement(y: 75, height: 35, part: page2Part),
        ]
        XCTAssertTrue(ChatQuestionReadLayout.qualified([page2.id], viewport: rect(y: 78, height: 100), placement: { frames[$0] }).isEmpty)
        XCTAssertEqual(ChatQuestionReadLayout.qualified([page1.id, page2.id], viewport: rect(y: 50, height: 100), placement: { frames[$0] }),
                       [wordsPart.target])

        // Multi-page-only reply shares one unified span from first page to last page.
        let multiLines = ChatLines(openWork: []).build(ChatStore.rebuild([input, page1, page2], settled: nil).blocks, live: nil)
        let multiFirst = try XCTUnwrap(multiLines.first(where: { $0.id == page1.id })?.questionReadPart)
        let multiLast = try XCTUnwrap(multiLines.first(where: { $0.id == page2.id })?.questionReadPart)
        XCTAssertEqual(multiFirst, multiLast)
        XCTAssertEqual(multiFirst.firstID, page1.id)
        XCTAssertEqual(multiFirst.lastID, page2.id)
        XCTAssertEqual(multiFirst.target.answeredAt, page2.ts)

        // Long split answer + companion page preserves the unified span across all split parts and the page.
        let longText = (1...70).map { "Paragraph \($0): " + String(repeating: "details ", count: 14) }.joined(separator: "\n\n")
        let longWords = item(2, role: "assistant", text: longText)
        let splitLines = ChatLines.splitAnswers(
            ChatLines(openWork: []).build(ChatStore.rebuild([input, longWords, page1], settled: nil).blocks, live: nil)
        )
        let answerParts = splitLines.filter { if case .answerPart = $0.content { true } else { false } }
        XCTAssertGreaterThan(answerParts.count, 1)
        let splitPagePart = try XCTUnwrap(splitLines.first(where: { $0.id == page1.id })?.questionReadPart)
        XCTAssertEqual(splitPagePart.firstID, longWords.id)
        XCTAssertEqual(splitPagePart.lastID, page1.id)
        for partLine in answerParts {
            XCTAssertEqual(partLine.questionReadPart, splitPagePart)
        }
    }

    private func rect(y: CGFloat, height: CGFloat) -> CGRect { CGRect(x: 0, y: y, width: 100, height: height) }

    private func placement(y: CGFloat, height: CGFloat, part: ChatQuestionReadLayout.Part) -> ChatQuestionReadLayout.Placement {
        .init(rect(y: y, height: height), part: part)!
    }

    private func item(_ seq: Int, role: String, text: String) -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: Date(timeIntervalSince1970: Double(seq)), role: role, kind: .text,
             text: text, toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }

    private func pageItem(_ seq: Int, part: Int, title: String, ts: TimeInterval? = nil) -> Item {
        var value = Item(id: "\(seq)#\(part)", seq: seq, ts: Date(timeIntervalSince1970: ts ?? Double(seq)), role: "assistant",
                         kind: .visualization, text: nil, toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
        value.visualization = ReplyPage(path: "page-\(part).html", title: title)
        return value
    }
}
