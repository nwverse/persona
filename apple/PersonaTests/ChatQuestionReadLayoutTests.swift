import Foundation
import XCTest
@testable import Persona

@MainActor
final class ChatQuestionReadLayoutTests: XCTestCase {
    private let target = ChatQuestionReadTarget(inputID: "question#0", answeredAt: nil)!

    func testDrawnPartIsMeasuredAgainstTheFullAnswer() {
        let layout = ChatQuestionReadLayout()
        let parts = ChatQuestionReadLayout.Part(target: target, firstID: "answer", lastID: "last")
        layout.place(placement(y: 80, height: 30, part: parts), at: "answer")
        layout.place(placement(y: 40, height: 35, part: parts), at: "middle")
        layout.place(placement(y: 0, height: 35, part: parts), at: "last")

        XCTAssertTrue(layout.qualified(["answer"], viewport: rect(y: 78, height: 100)).isEmpty)
        XCTAssertEqual(layout.qualified(["answer", "middle"], viewport: rect(y: 55, height: 100)), [target])
        XCTAssertTrue(layout.qualified(["another"], viewport: rect(y: 55, height: 100)).isEmpty)
    }

    func testMiddlePartCanProveHalfTheViewportWhileBothEndpointsAreOutsideTheLazyLayout() {
        let layout = ChatQuestionReadLayout()
        let parts = ChatQuestionReadLayout.Part(target: target, firstID: "answer", lastID: "last")
        layout.place(placement(y: 50, height: 140, part: parts), at: "middle")
        XCTAssertEqual(layout.qualified(["middle"], viewport: rect(y: 0, height: 100)), [target])
        XCTAssertTrue(layout.qualified(["middle"], viewport: rect(y: 0, height: 99)).isEmpty)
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

    private func rect(y: CGFloat, height: CGFloat) -> CGRect { CGRect(x: 0, y: y, width: 100, height: height) }

    private func placement(y: CGFloat, height: CGFloat, part: ChatQuestionReadLayout.Part) -> ChatQuestionReadLayout.Placement {
        .init(rect(y: y, height: height), part: part)
    }

    private func item(_ seq: Int, role: String, text: String) -> Item {
        Item(id: "\(seq)#0", seq: seq, ts: Date(timeIntervalSince1970: Double(seq)), role: role, kind: .text,
             text: text, toolUseID: nil, toolName: nil, toolInput: nil, isError: nil, image: nil)
    }
}
