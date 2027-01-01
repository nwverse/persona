import CoreGraphics
import Foundation
import SwiftUI
import Testing
#if os(iOS)
import UIKit
#endif
@testable import Persona

/// Where a long-pressed message and its bar go (#603): the message stays put when it can, the bar goes under it, above
/// it when there is no room under it, and a message taller than the screen shows the part around the press with the bar
/// still on screen.
struct MessageLiftTests {
    /// An iPhone's screen inside its safe area, and the bar of five actions.
    private let bounds = CGRect(x: 0, y: 60, width: 390, height: 700)
    private let bar = CGSize(width: 302, height: 62)

    private func place(_ message: CGRect, press: CGFloat = 10, trailing: Bool = false, part: CGFloat? = nil) -> LiftLayout.Placement {
        LiftLayout.place(message: message, press: press, bar: bar, bounds: bounds, margin: 8, gap: 8, trailing: trailing, part: part,
                         pressInSight: 44)
    }

    @Test func aShortMessageStaysWhereItIsWithTheBarUnderIt() {
        let p = place(CGRect(x: 120, y: 300, width: 254, height: 44), trailing: true)
        #expect(p.preview == CGRect(x: 120, y: 300, width: 254, height: 44))
        #expect(p.below && p.offset == 0)
        #expect(p.bar.minY == 352)
        #expect(p.bar.maxX == 374, "your own message's bar lines up with its right edge")
    }

    @Test func atTheBottomTheBarGoesAbove() {
        let p = place(CGRect(x: 16, y: 690, width: 358, height: 50))
        #expect(!p.below)
        #expect(p.preview.minY == 690)
        #expect(p.bar.maxY == 682)
    }

    @Test func withRoomForNeitherTheMessageMovesUpForTheBar() {
        // Near the top and nearly as tall as the screen: no room above it, none under it.
        let p = place(CGRect(x: 16, y: 80, width: 358, height: 610))
        #expect(p.below)
        #expect(p.bar.maxY <= bounds.maxY - 8)
        #expect(p.preview.maxY + 8 == p.bar.minY)
    }

    @Test func aMessageTallerThanTheScreenShowsThePartAroundThePressAndTheBarStaysOnScreen() {
        let message = CGRect(x: 16, y: -900, width: 358, height: 2400)
        let p = place(message, press: 1300)
        #expect(abs(p.preview.height - (700 - 16 - 8 - 62)) < 0.5) // CGFloat sums: not exactly equal
        #expect(abs(p.offset + p.preview.height / 2 - 1300) < 1, "the press is in the middle of what shows")
        #expect(p.bar.minY >= bounds.minY && p.bar.maxY <= bounds.maxY)
        #expect(p.preview.minY >= bounds.minY + 8)
    }

    @Test func aPressNearEitherEndShowsThatEnd() {
        let message = CGRect(x: 16, y: 100, width: 358, height: 2400)
        #expect(place(message, press: 5).offset == 0)
        let end = place(message, press: 2395)
        #expect(end.offset + end.preview.height == 2400)
    }

    /// A long answer drawn in parts (#4970), pressed in one of them (#5221): all of it is lifted. Taller than the room
    /// beside the bar, it shows from the pressed part's start to the screen's edge (here the room is 614 tall, from 68
    /// with the bar under it, or from 138 with the bar above).
    @Test func aMessageInPartsShowsFromThePressedPart() {
        // 3000 tall, its top far above the screen; the pressed part starts 1000 into it, on screen at 360.
        let message = CGRect(x: 16, y: -640, width: 358, height: 3000)
        let p = place(message, press: 1200, part: 1000)
        #expect(p.preview.height == 614)
        #expect(p.offset == 1000, "it opens at the pressed part")
        #expect(p.preview.minY == 138 && !p.below && p.bar.maxY == 130, "moved up just enough for the bar above it")
    }

    @Test func aMessageInPartsPressedInAPartThatStartsAboveTheScreenStaysWhereItIs() {
        let message = CGRect(x: 16, y: -640, width: 358, height: 3000)
        // The part starts at 200, above the screen; the press is at 360 on screen.
        let p = place(message, press: 1000, part: 200)
        #expect(p.offset == 708 && p.preview.minY == 68, "what was at the screen's top stays there")
        #expect(p.below)
        #expect(p.preview.minY + 1000 - p.offset == 360, "the pressed line has not moved")
        // Pressed low, where the bar goes: the copy moves up for the press to stay in sight, 44 above the edge.
        let low = place(message, press: 1380, part: 200)
        #expect(low.preview.minY + 1380 - low.offset == low.preview.maxY - 44)
    }

    @Test func aMessageInPartsThatFitsIsLiftedWhole() {
        // 500 tall, starting above the screen: all of it, from its first line, moved down onto the screen.
        let p = place(CGRect(x: 16, y: -200, width: 358, height: 500), press: 350, part: 300)
        #expect(p.offset == 0 && p.preview.height == 500)
        #expect(p.preview.minY == 68 && p.below)
    }

    @Test func aMessageInPartsPressedInItsLastPartShowsItsEnd() {
        // Its last part starts 2800 into it, on screen at 500: the last 614 points show, that part's start nearly in place.
        let message = CGRect(x: 16, y: -2300, width: 358, height: 3000)
        let p = place(message, press: 2900, part: 2800)
        #expect(p.offset + p.preview.height == 3000)
        #expect(p.preview.minY == 68 && p.below)
    }

    @Test func theBarStaysInsideTheScreenSideways() {
        let p = place(CGRect(x: 300, y: 300, width: 80, height: 40))
        #expect(p.bar.maxX <= bounds.maxX - 8)
        let q = place(CGRect(x: 16, y: 300, width: 80, height: 40), trailing: true)
        #expect(q.bar.minX >= bounds.minX + 8)
    }

    /// A selection handle held near a long lifted message's top or bottom edge scrolls it on that way (#3188).
    @Test func aHandleHeldAtAnEdgeScrollsThatWayFasterTheCloserItIs() {
        func speed(_ y: CGFloat, _ height: CGFloat = 600) -> CGFloat {
            LiftLayout.edgeScroll(at: y, height: height, band: 44, speed: 900)
        }
        #expect(speed(300) == 0, "in the middle it stays")
        #expect(speed(44) == 0 && speed(556) == 0, "just outside the bands")
        #expect(speed(22) == -450 && speed(578) == 450, "halfway into a band: half speed, up or down")
        #expect(speed(0) == -900 && speed(-80) == -900, "at the edge and past it: full speed")
        #expect(speed(600) == 900 && speed(700) == 900)
        // A short part: its bands are a third of it each, with the middle still at rest.
        #expect(speed(30, 90) == 0)
        #expect(speed(0, 90) == -900)
        #expect(speed(10, 0) == 0, "nothing shown, nothing to scroll")
    }

    /// A finger that goes down on a selection's handle drags that end (#5982): since iOS 27 the selection changes only
    /// once the finger lifts, so the handle is told by where the finger went down, the nearer knob within reach.
    @Test func aFingerOnAHandleDragsThatEnd() {
        let start = CGRect(x: 40, y: 100, width: 300, height: 22), end = CGRect(x: 0, y: 400, width: 120, height: 22)
        func handle(_ x: CGFloat, _ y: CGFloat) -> LiftLayout.End? {
            LiftLayout.handle(at: CGPoint(x: x, y: y), start: start, end: end, reach: 44)
        }
        #expect(handle(119, 426) == .end, "under the end's last word")
        #expect(handle(40, 96) == .start, "over the start's first word")
        #expect(handle(200, 250) == nil, "on the words between: no handle")
        #expect(handle(120, 470) == nil, "past reach")
        // The two knobs close together (a short selection): the nearer.
        let near = CGRect(x: 60, y: 100, width: 40, height: 22)
        #expect(LiftLayout.handle(at: CGPoint(x: 64, y: 104), start: near, end: near, reach: 44) == .start)
        #expect(LiftLayout.handle(at: CGPoint(x: 98, y: 120), start: near, end: near, reach: 44) == .end)
        #expect(LiftLayout.handle(at: CGPoint(x: 64, y: 104), start: nil, end: nil, reach: 44) == nil, "no selection")
    }

    /// A handle touched at an edge scrolls only once it has moved: touching it is no drag (#5982).
    @Test func aHandleScrollsOnlyOnceItMoved() {
        let down = CGPoint(x: 100, y: 700)
        #expect(!LiftLayout.moved(down, from: down))
        #expect(!LiftLayout.moved(CGPoint(x: 103, y: 704), from: down), "a finger's jitter")
        #expect(LiftLayout.moved(CGPoint(x: 100, y: 690), from: down))
    }

    /// The text view over selected words puts its lines on the chat's (#3188): each on the nearest row ahead, a line
    /// the chat has no row for passed over with the move before it, and after a picture the next line on the next row.
    @Test func theTextViewsLinesGoOnTheChats() {
        func snap(_ lines: [(CGFloat, Bool)], _ rows: [CGFloat]) -> [CGFloat] {
            LiftLayout.snap(lines.map { LiftLayout.SnapLine(baseline: $0.0, block: $0.1) }, to: rows, reach: 10).map(\.at)
        }
        // Its lines a little further apart than the chat's: each goes on the chat's.
        #expect(snap([(20, false), (44.7, false), (69.4, false)], [20, 44.3, 68.6]) == [20, 44.3, 68.6])
        // A rule the chat draws as no text: it keeps the move before it, the line after goes on its row.
        #expect(snap([(20, false), (40, false), (60, false)], [20, 61]) == [20, 40, 61])
        // A table: the chat's rows for it are not there; the line after it takes the next row, wherever it is.
        #expect(snap([(20, false), (60, true), (200, false), (224, false)], [20, 240, 264]) == [20, 60, 240, 264])
        // No rows: as laid out.
        #expect(snap([(20, false), (44, false)], []) == [20, 44])
    }

    /// A code block's first line under its title bar (`fresh`) takes the chat's next row, however far the bar put it.
    @Test func aCodeBlocksFirstLineGoesUnderItsBar() {
        let lines = [LiftLayout.SnapLine(baseline: 20), LiftLayout.SnapLine(baseline: 60, fresh: true), LiftLayout.SnapLine(baseline: 80)]
        #expect(LiftLayout.snap(lines, to: [20, 100, 120], reach: 10).map(\.at) == [20, 100, 120])
    }

    /// A folded quote (#3188): the chat shows as many of its lines as its card has rows; the text view's others are
    /// hidden at the card's bottom, and the line after the quote takes the next row (the paragraph after the card).
    @Test func aFoldedQuotesHiddenLinesAreNotOnTheChats() {
        let q = 7
        let lines = [LiftLayout.SnapLine(baseline: 20)]
            + (0..<6).map { LiftLayout.SnapLine(baseline: 52 + CGFloat($0) * 24, quote: q) }
            + [LiftLayout.SnapLine(baseline: 212)]
        // The card spans 36...130 and shows four lines (52, 76, 100, 124); the paragraph after it is at 160.
        let out = LiftLayout.snap(lines, to: [20, 52, 76, 100, 124, 160], folds: [36...130], reach: 10)
        #expect(out.map(\.at) == [20, 52, 76, 100, 124, 130, 130, 160])
        #expect(out.map(\.hidden) == [false, false, false, false, false, true, true, false])
        // Open (no fold): every line on its row.
        let open = LiftLayout.snap(lines, to: [20, 52, 76, 100, 124, 148, 172, 212], reach: 10)
        #expect(open.map(\.at) == [20, 52, 76, 100, 124, 148, 172, 212])
        #expect(!open.contains { $0.hidden })
    }

    /// TextKit fills a line SwiftUI breaks early (#3188): the text view's lines break only where the chat's do. The
    /// chat broke this sentence after 12, 25, 51 and 75 characters; TextKit alone put 15 on the first line.
    @Test func theTextViewsLinesBreakWhereTheChatsDo() {
        let out = LiftLayout.follow([WordBreaks(length: 83, at: [12, 25, 51, 75])], paragraphs: [NSRange(location: 0, length: 83)])
        #expect(out.held == IndexSet(integersIn: 0..<83))
        #expect(out.at == IndexSet([12, 25, 51, 75]))
    }

    /// A reply: its texts in order are a paragraph, a list item's marker and words, a code block's title and code, and
    /// a paragraph with a line break in it. The text view's paragraphs that wrap: the first, the item past its marker
    /// ("•\t"), and the last paragraph's two lines (one line break apart). Each takes its text's breaks; the marker, the
    /// title and the code (not among them) are passed over.
    @Test func eachParagraphTakesTheBreaksOfTheTextAsLongAsIt() {
        let texts = [WordBreaks(length: 30, at: [14]), WordBreaks(length: 1), WordBreaks(length: 20, at: [9]),
                     WordBreaks(length: 4), WordBreaks(length: 6, at: [3]), WordBreaks(length: 9, at: [4, 6])]
        let paragraphs = [NSRange(location: 0, length: 30), NSRange(location: 34, length: 20),
                          NSRange(location: 56, length: 3), NSRange(location: 60, length: 5)]
        let out = LiftLayout.follow(texts, paragraphs: paragraphs)
        var held = IndexSet(integersIn: 0..<30)
        held.insert(integersIn: 34..<54)
        held.insert(integersIn: 56..<65)
        #expect(out.held == held)
        #expect(out.at == IndexSet([14, 43, 60, 62]))
    }

    /// A paragraph no text is as long as (written differently in the chat) keeps TextKit's own breaks.
    @Test func aParagraphNoTextMatchesKeepsItsOwnBreaks() {
        let out = LiftLayout.follow([WordBreaks(length: 9, at: [4])], paragraphs: [NSRange(location: 0, length: 10)])
        #expect(out.held.isEmpty)
        #expect(out.at.isEmpty)
    }
}

/// A lifted long answer drawn in parts, its words selected (#5291): the parts laid out are found by their boxes, and
/// the text view's lines in each start on that part's first row, wherever the parts before it left them.
@MainActor
struct LiftSegmentsTests {
    private func line(_ y: CGFloat, glyphs: Int = 10) -> WordLine { WordLine(glyphs: glyphs, origin: CGPoint(x: 0, y: y - 15), minX: 0, baseline: y, maxX: 100) }

    @Test func eachPartLaidOutIsASegmentOfWhatIsInItsBox() {
        var w = ShownWords()
        w.lines = [line(20), line(44), line(1_020), line(1_044), line(1_068)]
        w.texts = [WordBreaks(length: 30, top: 5), WordBreaks(length: 50, top: 1_005)]
        w.tables = [CGRect(x: 0, y: 1_100, width: 300, height: 90)]
        w.parts = [7: CGRect(x: 0, y: 1_000, width: 360, height: 300), 2: CGRect(x: 0, y: 0, width: 360, height: 60)]
        let s = w.segments
        #expect(s.map(\.part) == [2, 7])
        #expect(s[0].rows == [20, 44] && s[1].rows == [1_020, 1_044, 1_068])
        #expect(s[0].texts.map(\.length) == [30] && s[1].texts.map(\.length) == [50])
        #expect(s[0].tables.isEmpty && s[1].tables == [CGSize(width: 300, height: 90)])
        #expect(s[1].box == 1_000...1_300)
    }

    @Test func wordsAllLaidOutAreOneSegment() {
        var w = ShownWords()
        w.lines = [line(20), line(44)]
        w.tables = [CGRect(x: 0, y: 60, width: 200, height: 40)]
        let s = w.segments
        #expect(s.count == 1 && s[0].part == nil && s[0].box == nil)
        #expect(s[0].rows == [20, 44] && s[0].tables == [CGSize(width: 200, height: 40)])
    }

    @Test func aPartsLinesStartOnItsFirstRowFromWhereverTheyWere() {
        // The text view laid the parts before this one out shorter than the chat's lazy stack holds them: its lines are
        // 900 points above their rows, far past the reach of the nearest row.
        let lines = [LiftLayout.SnapLine(baseline: 120), LiftLayout.SnapLine(baseline: 144), LiftLayout.SnapLine(baseline: 168)]
        let rows: [CGFloat] = [1_020, 1_044, 1_070]
        #expect(LiftLayout.snap(lines, to: rows, reach: 10).map(\.at) == [120, 144, 168], "unmoved, they find no rows")
        #expect(LiftLayout.snap(lines, to: rows, reach: 10, moved: 900).map(\.at) == rows)
    }
}

/// Regression tests for iOS / iPhone Duo message lift text selection (#52621):
/// 1. Outer `DrawerPan` disables while a message lift is raised and checks `typing` before all direction branches.
/// 2. Bubbleless lifted cards reserve `Theme.Lift.handleReach` padding without pushing past screen bounds.
/// 3. Clearing the selection inside `LiftUITextView` keeps selection mode active for re-selection.
/// 4. Image-only / empty-text messages hide `.selectText` and ignore `selectInPlace`.
@MainActor
struct LiftTextSelectionInteractionTests {
    @Test func cardPaddingReservesHandleReachInBubblelessReadingModeAndStaysWithinBounds() {
        let bounds = CGRect(x: 0, y: 60, width: 382, height: 700)
        // Bubbleless reading mode uses Theme.PhoneChats.inset (20 pt) on both sides.
        let readingFrame = CGRect(x: 20, y: 200, width: 342, height: 120)
        let readingPad = LiftLayout.cardPadding(card: true, frame: readingFrame, bounds: bounds)
        #expect(readingPad.top == Theme.Lift.handleReach)
        #expect(readingPad.bottom == Theme.Lift.handleReach)
        #expect(readingPad.leading == Theme.Lift.handleReach)
        #expect(readingPad.trailing == Theme.Lift.handleReach)
        #expect(readingFrame.minX - readingPad.leading >= bounds.minX)
        #expect(readingFrame.maxX + readingPad.trailing <= bounds.maxX)

        // Agents chats use narrower 12 pt side margins: vertical padding stays handleReach while horizontal clamps inside bounds.
        let agentFrame = CGRect(x: 12, y: 200, width: 358, height: 120)
        let agentPad = LiftLayout.cardPadding(card: true, frame: agentFrame, bounds: bounds)
        #expect(agentPad.top == Theme.Lift.handleReach)
        #expect(agentPad.bottom == Theme.Lift.handleReach)
        #expect(agentPad.leading == 12)
        #expect(agentPad.trailing == 12)
        #expect(agentFrame.minX - agentPad.leading == bounds.minX)
        #expect(agentFrame.maxX + agentPad.trailing == bounds.maxX)

        // Boxed messages keep zero extra card padding.
        let boxedPad = LiftLayout.cardPadding(card: false, frame: readingFrame, bounds: bounds)
        #expect(boxedPad == EdgeInsets())
    }

    @Test func shellStateTracksRaisedMessageLiftsIdempotently() {
        let shell = ShellState(page: 0, pageCount: 2)
        let firstMenu = MessageMenu()
        let secondMenu = MessageMenu()
        let first = ObjectIdentifier(firstMenu)
        let second = ObjectIdentifier(secondMenu)
        #expect(first != second)
        #expect(!shell.messageLiftRaised)

        shell.setMessageLiftRaised(false, for: first)
        #expect(!shell.messageLiftRaised)

        shell.setMessageLiftRaised(true, for: first)
        #expect(shell.messageLiftRaised)
        shell.setMessageLiftRaised(true, for: second)
        #expect(shell.messageLiftRaised)

        shell.setMessageLiftRaised(false, for: first)
        #expect(shell.messageLiftRaised, "still raised while second lift is active")

        shell.setMessageLiftRaised(false, for: second)
        #expect(!shell.messageLiftRaised)
    }

    @Test func emptyTextMessagesHideSelectTextAndIgnoreSelectInPlace() {
        let menu = MessageMenu()
        let imageOnly = MessageBarInfo(id: "img-1", text: "", isUser: true, date: nil, pending: false)
        let whitespaceOnly = MessageBarInfo(id: "ws-1", text: "  \n\t ", isUser: false, date: nil, pending: false)
        let deferred = MessageBarInfo(id: "cut-1", text: "", isUser: false, date: nil, pending: false,
                                      rest: MessageRest(read: { "Loaded" }, words: { $0 }))
        let normal = MessageBarInfo(id: "txt-1", text: "Hello", isUser: false, date: nil, pending: false)

        #expect(!MessageActionBar.hasSelectableText(imageOnly))
        #expect(!MessageActionBar.hasSelectableText(whitespaceOnly))
        #expect(MessageActionBar.hasSelectableText(deferred))
        #expect(MessageActionBar.hasSelectableText(normal))

        let imageActions = MessageActionBar.actions(for: imageOnly, menu: menu, placement: nil)
        #expect(!imageActions.contains { $0.placement == .selectText })
        #expect(MessageActionBar.count(id: imageOnly.id, isUser: true, menu: menu, selectableText: false)
                == MessageActionBar.count(id: imageOnly.id, isUser: true, menu: menu, selectableText: true) - 1)

        let normalActions = MessageActionBar.actions(for: normal, menu: menu, placement: nil)
        #expect(normalActions.contains { $0.placement == .selectText })

        menu.lift = MessageLift(bar: imageOnly, frame: CGRect(x: 20, y: 100, width: 200, height: 200),
                                press: CGPoint(x: 100, y: 100), preview: AnyView(EmptyView()), card: false)
        menu.selectInPlace(at: nil)
        #expect(menu.inPlace == nil, "empty-text lifted message must not enter broken selection mode")
    }

    #if os(iOS)
    @Test func drawerPanYieldsToFirstResponderTextInputInBothDirectionsIncludingCodexEdge() {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 382, height: 800))
        let root = UIView(frame: window.bounds)
        let textView = LiftUITextView()
        textView.frame = CGRect(x: 4, y: 120, width: 374, height: 220)
        textView.show("Select any word from this folded Duo assistant reply.", .reply(quiet: false))
        root.addSubview(textView)
        window.addSubview(root)
        window.makeKeyAndVisible()
        defer {
            textView.resignFirstResponder()
            root.removeFromSuperview()
            window.isHidden = true
        }

        let became = textView.becomeFirstResponder()
        #expect(became)

        let drawer = AssistantDrawer()
        let pager = ShellPager()
        pager.setPageCount(2)
        let pan = DrawerPan.Coordinator(drawer: drawer)
        pan.pager = pager
        pan.codexEdgeOpens = true

        // Rightward drag from the left edge band (codexEdgeOpens) on an active UITextInput must be refused.
        let nearLeftEdge = CGPoint(x: 24, y: 180)
        #expect(pan.closedDecision(from: nearLeftEdge, dx: 24, dy: 2, in: root).refusal == "typing")
        // Rightward drag from the middle (main-screen drawer open) must also be refused.
        let middle = CGPoint(x: 180, y: 180)
        #expect(pan.closedDecision(from: middle, dx: 24, dy: 2, in: root).refusal == "typing")
        // Leftward drag (pager toward Agents) must also be refused.
        #expect(pan.closedDecision(from: middle, dx: -24, dy: 2, in: root).refusal == "typing")

        // Outside the text view, normal closed drawer and pager drags still work.
        let outside = CGPoint(x: 24, y: 500)
        #expect(pan.closedDecision(from: outside, dx: 24, dy: 2, in: root).refusal == nil)
        #expect(pan.closedDecision(from: outside, dx: 24, dy: 2, in: root).mode == .drawer)
        #expect(pan.closedDecision(from: CGPoint(x: 200, y: 500), dx: -24, dy: 2, in: root).refusal == nil)
        #expect(pan.closedDecision(from: CGPoint(x: 200, y: 500), dx: -24, dy: 2, in: root).mode == .pager)
    }

    @Test func drawerPanDoesNotBlockScrollViewsWhenDisabledOrWhenMessageLiftIsActive() {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 382, height: 800))
        let root = UIView(frame: window.bounds)
        let scroll = UIScrollView(frame: CGRect(x: 20, y: 120, width: 342, height: 300))
        root.addSubview(scroll)
        window.addSubview(root)
        defer {
            root.removeFromSuperview()
            window.isHidden = true
        }

        let drawer = AssistantDrawer()
        let pan = DrawerPan.Coordinator(drawer: drawer)
        let gesture = DrawerPan.Recognizer()
        root.addGestureRecognizer(gesture)

        // Baseline: enabled with no message lift requires scroll view pan to wait.
        pan.enabled = true
        #expect(pan.gestureRecognizer(gesture, shouldBeRequiredToFailBy: scroll.panGestureRecognizer))

        // Disabled (e.g. ShellState.messageLiftRaised == true): scroll view never waits on DrawerPan.
        pan.enabled = false
        #expect(!pan.gestureRecognizer(gesture, shouldBeRequiredToFailBy: scroll.panGestureRecognizer))

        // Active MessageLiftActiveMark in the same window (e.g. standalone Assistant or phone Sidebar): yields even if enabled.
        pan.enabled = true
        let marker = MessageLiftActiveMark.Marker()
        MessageLiftActiveMark.register(marker)
        root.addSubview(marker)
        #expect(MessageLiftActiveMark.isActive(in: root))
        #expect(!pan.gestureRecognizer(gesture, shouldBeRequiredToFailBy: scroll.panGestureRecognizer))

        marker.removeFromSuperview()
        #expect(!MessageLiftActiveMark.isActive(in: root))
        #expect(pan.gestureRecognizer(gesture, shouldBeRequiredToFailBy: scroll.panGestureRecognizer))
    }

    @Test func clearingSelectionInsideLiftTextViewKeepsSelectionOverlayAliveForReselection() {
        let window = UIWindow(frame: CGRect(x: 0, y: 0, width: 382, height: 800))
        let textView = LiftUITextView()
        textView.frame = CGRect(x: 4, y: 120, width: 374, height: 180)
        textView.show("First line of reply.\nSecond line of reply.", .reply(quiet: false))
        window.addSubview(textView)
        window.makeKeyAndVisible()
        textView.layoutIfNeeded()
        defer {
            textView.resignFirstResponder()
            textView.removeFromSuperview()
            window.isHidden = true
        }

        // Simulate Select All.
        let total = textView.attributedText.length
        #expect(total > 0)
        textView.selectedRange = NSRange(location: 0, length: total)
        textView.textViewDidChangeSelection(textView)
        #expect(textView.picked)

        // Simulate single-tap clearing the selection: view stays mounted & selectable, only picked resets.
        textView.selectedRange = NSRange(location: 5, length: 0)
        textView.textViewDidChangeSelection(textView)
        #expect(!textView.picked)
        #expect(textView.superview === window)
        #expect(textView.isSelectable)

        // Simulate subsequent double-tap / drag re-selecting one word.
        textView.selectedRange = NSRange(location: 0, length: 5)
        textView.textViewDidChangeSelection(textView)
        #expect(textView.picked)
        #expect(textView.selectedRange == NSRange(location: 0, length: 5))
    }
    #endif
}
