#if os(iOS)
import MarkdownUI
import PersonaKit
import SwiftUI
import UIKit
import UIKit.UIGestureRecognizerSubclass

// MARK: - UITextPosition / UITextRange / UITextSelectionRect for pure TextKit 2

final class TK2TextPosition: UITextPosition {
    let offset: Int

    init(_ offset: Int) {
        self.offset = max(0, offset)
        super.init()
    }
}

final class TK2TextRange: UITextRange {
    let startPos: TK2TextPosition
    let endPos: TK2TextPosition

    init(start: Int, end: Int) {
        let lo = max(0, min(start, end))
        let hi = max(lo, max(start, end))
        self.startPos = TK2TextPosition(lo)
        self.endPos = TK2TextPosition(hi)
        super.init()
    }

    convenience init(nsRange: NSRange) {
        self.init(start: nsRange.location, end: NSMaxRange(nsRange))
    }

    override var start: UITextPosition { startPos }
    override var end: UITextPosition { endPos }
    override var isEmpty: Bool { startPos.offset == endPos.offset }

    var nsRange: NSRange {
        NSRange(location: startPos.offset, length: max(0, endPos.offset - startPos.offset))
    }
}

final class TK2SelectionRect: UITextSelectionRect {
    private let box: CGRect
    private let startFlag: Bool
    private let endFlag: Bool
    private let direction: NSWritingDirection

    init(_ box: CGRect, containsStart: Bool, containsEnd: Bool, writingDirection: NSWritingDirection = .leftToRight) {
        self.box = box
        self.startFlag = containsStart
        self.endFlag = containsEnd
        self.direction = writingDirection
        super.init()
    }

    override var rect: CGRect { box }
    override var writingDirection: NSWritingDirection { direction }
    override var containsStart: Bool { startFlag }
    override var containsEnd: Bool { endFlag }
    override var isVertical: Bool { false }
}

// MARK: - Anti-jitter SwiftUI size cache

/// Caches TextKit 2 `sizeThatFits` measurements keyed by quantized `(proposedWidth, contentFingerprint, hugsWidth)`
/// so SwiftUI's multi-pass layout probes never cause redundant TextKit 2 layout passes or fractional-pixel jitter.
nonisolated struct MarkdownTextBlockSizeCache: Sendable {
    struct Key: Hashable, Sendable {
        var widthHalfPoints: Int
        var fingerprint: Int
        var hugsWidth: Bool
    }

    private var entries: [Key: CGSize] = [:]
    private var order: [Key] = []
    let limit: Int

    init(limit: Int = 12) {
        self.limit = max(1, limit)
    }

    static func quantizeWidth(_ width: CGFloat) -> Int {
        Int((width * 2).rounded())
    }

    func get(width: CGFloat, fingerprint: Int, hugsWidth: Bool) -> CGSize? {
        let key = Key(widthHalfPoints: Self.quantizeWidth(width), fingerprint: fingerprint, hugsWidth: hugsWidth)
        return entries[key]
    }

    mutating func store(_ size: CGSize, width: CGFloat, fingerprint: Int, hugsWidth: Bool) {
        let key = Key(widthHalfPoints: Self.quantizeWidth(width), fingerprint: fingerprint, hugsWidth: hugsWidth)
        if entries[key] == nil {
            order.append(key)
            if order.count > limit {
                let oldest = order.removeFirst()
                entries.removeValue(forKey: oldest)
            }
        }
        entries[key] = size
    }

    mutating func clear() {
        entries.removeAll(keepingCapacity: true)
        order.removeAll(keepingCapacity: true)
    }
}

// MARK: - Edge auto-scroll support (handles both upright and `.flippedBack()` UIScrollViews)

private final class TK2FingerFollower: UIGestureRecognizer {
    private let onMove: (CGPoint?) -> Void

    init(onMove: @escaping (CGPoint?) -> Void) {
        self.onMove = onMove
        super.init(target: nil, action: nil)
        cancelsTouchesInView = false
        delaysTouchesBegan = false
        delaysTouchesEnded = false
    }

    override func touchesBegan(_ touches: Set<UITouch>, with event: UIEvent) {
        super.touchesBegan(touches, with: event)
        guard event.allTouches?.count == 1, let t = touches.first else {
            finish()
            return
        }
        onMove(t.location(in: t.window))
    }

    override func touchesMoved(_ touches: Set<UITouch>, with event: UIEvent) {
        super.touchesMoved(touches, with: event)
        if let t = touches.first {
            onMove(t.location(in: t.window))
        }
    }

    override func touchesEnded(_ touches: Set<UITouch>, with event: UIEvent) {
        super.touchesEnded(touches, with: event)
        finish()
    }

    override func touchesCancelled(_ touches: Set<UITouch>, with event: UIEvent) {
        super.touchesCancelled(touches, with: event)
        finish()
    }

    private func finish() {
        state = .failed
        onMove(nil)
    }

    override func canPrevent(_ preventedGestureRecognizer: UIGestureRecognizer) -> Bool { false }
    override func canBePrevented(by preventingGestureRecognizer: UIGestureRecognizer) -> Bool { false }
}

/// Smoothly auto-scrolls the enclosing `UIScrollView` (including Persona's vertically flipped `.flippedBack()`
/// `ChatTranscriptScroll`) via `CADisplayLink` when the user drags a TextKit 2 selection handle near the top or
/// bottom edge of the visible chat viewport.
@MainActor
final class TextSelectionEdgeAutoScrollSupport {
    private weak var host: MarkdownTextBlockView?
    private var fingerWindowPoint: CGPoint?
    private var downWindowPoint: CGPoint?
    private var draggedEnd: LiftLayout.End?
    private var displayLink: CADisplayLink?
    private lazy var follower = TK2FingerFollower { [weak self] point in
        self?.handleFinger(point)
    }

    var isDraggingHandle: Bool { draggedEnd != nil && fingerWindowPoint != nil }

    init(host: MarkdownTextBlockView) {
        self.host = host
    }

    func install(on view: UIView) {
        view.addGestureRecognizer(follower)
    }

    func stop() {
        displayLink?.invalidate()
        displayLink = nil
        fingerWindowPoint = nil
        downWindowPoint = nil
        draggedEnd = nil
    }

    /// Computes whether `scrollView`'s Y axis is visually inverted relative to `window` (`.flippedBack()`).
    static func isVerticallyFlipped(_ scrollView: UIScrollView, in window: UIWindow) -> Bool {
        let p0 = scrollView.convert(CGPoint(x: 0, y: 0), to: window)
        let p1 = scrollView.convert(CGPoint(x: 0, y: 100), to: window)
        return p1.y < p0.y
    }

    /// Converts a desired visual vertical scroll delta (positive = reveal lower/newer content, negative = reveal
    /// higher/older content) into the `UIScrollView.contentOffset.y` delta, accounting for `.flippedBack()`.
    nonisolated static func contentOffsetDeltaY(visualDeltaY: CGFloat, isVerticallyFlipped: Bool) -> CGFloat {
        isVerticallyFlipped ? -visualDeltaY : visualDeltaY
    }

    private func handleFinger(_ windowPoint: CGPoint?) {
        guard let host else {
            stop()
            return
        }
        if let windowPoint {
            if fingerWindowPoint == nil {
                downWindowPoint = windowPoint
                draggedEnd = host.handleEnd(atWindowPoint: windowPoint)
                if draggedEnd != nil {
                    host.onInteractionTouch?()
                }
            }
            fingerWindowPoint = windowPoint
        } else {
            fingerWindowPoint = nil
            downWindowPoint = nil
            draggedEnd = nil
        }

        if currentVisualSpeed() == 0 {
            displayLink?.invalidate()
            displayLink = nil
        } else if displayLink == nil {
            let link = CADisplayLink(target: TickProxy(self), selector: #selector(TickProxy.tick(_:)))
            link.add(to: .main, forMode: .common)
            displayLink = link
        }
    }

    private func currentVisualSpeed() -> CGFloat {
        guard draggedEnd != nil,
              let finger = fingerWindowPoint,
              let down = downWindowPoint,
              LiftLayout.moved(finger, from: down),
              let host,
              let window = host.window,
              let scrollView = host.enclosingScrollView() else {
            return 0
        }
        let viewport = host.visibleViewportInWindow(scrollView: scrollView, window: window)
        guard viewport.height > 0 else { return 0 }
        let localY = finger.y - viewport.minY
        return LiftLayout.edgeScroll(
            at: localY,
            height: viewport.height,
            band: Theme.Lift.edgeScroll,
            speed: Theme.Lift.edgeScrollSpeed
        )
    }

    fileprivate func tick(_ link: CADisplayLink) {
        let speed = currentVisualSpeed()
        guard speed != 0,
              let host,
              let window = host.window,
              let scrollView = host.enclosingScrollView(),
              let finger = fingerWindowPoint,
              let draggedEnd else {
            displayLink?.invalidate()
            displayLink = nil
            return
        }
        let dt = max(0, min(link.targetTimestamp - link.timestamp, 0.05))
        let visualDelta = speed * dt
        let flipped = Self.isVerticallyFlipped(scrollView, in: window)
        let offsetDelta = Self.contentOffsetDeltaY(visualDeltaY: visualDelta, isVerticallyFlipped: flipped)

        let inset = scrollView.adjustedContentInset
        let minOffset = -inset.top
        let maxOffset = max(minOffset, scrollView.contentSize.height + inset.bottom - scrollView.bounds.height)
        let nextY = min(max(scrollView.contentOffset.y + offsetDelta, minOffset), maxOffset)
        guard abs(nextY - scrollView.contentOffset.y) > 0.1 else { return }
        scrollView.contentOffset.y = nextY
        host.extendSelection(end: draggedEnd, toWindowPoint: finger)
    }

    private final class TickProxy: NSObject {
        weak var support: TextSelectionEdgeAutoScrollSupport?
        init(_ support: TextSelectionEdgeAutoScrollSupport) { self.support = support }
        @objc func tick(_ link: CADisplayLink) {
            MainActor.assumeIsolated {
                if let support { support.tick(link) } else { link.invalidate() }
            }
        }
    }
}

// MARK: - Core Pure TextKit 2 Self-Drawn View (OAIMarkdown.MarkdownTextBlockView architecture)

/// Pure TextKit 2 (`NSTextLayoutManager` + `NSTextContentStorage` + `NSTextContainer`) self-drawn UIView
/// implementing `UITextInput` + `UITextInteraction(for: .nonEditable)` for zero-shift single-engine rendering,
/// in-place text selection, native blue teardrop handles, system edit menu with leading Quote action,
/// same-layer persistent quote highlights, and link/highlight tap hit-testing.
final class MarkdownTextBlockView: UIView, UITextInput, UITextInteractionDelegate, UIGestureRecognizerDelegate {
    // MARK: TextKit 2 engine

    let textContentStorage = NSTextContentStorage()
    let textLayoutManager = NSTextLayoutManager()
    let textContainer = NSTextContainer(size: CGSize(width: 0, height: CGFloat.greatestFiniteMagnitude))

    private var currentAttributedString = NSAttributedString()
    private var activeCommentsByID: [UUID: MessageComment] = [:]
    private var lastLaidOutWidth: CGFloat = 0

    // MARK: Native text selection & gestures

    private lazy var textInteraction: UITextInteraction = {
        let interaction = UITextInteraction(for: .nonEditable)
        interaction.textInput = self
        interaction.delegate = self
        return interaction
    }()

    private lazy var tapRecognizer: UITapGestureRecognizer = {
        let g = UITapGestureRecognizer(target: self, action: #selector(handleSingleTap(_:)))
        g.numberOfTapsRequired = 1
        g.cancelsTouchesInView = false
        g.delaysTouchesBegan = false
        g.delaysTouchesEnded = false
        g.delegate = self
        return g
    }()

    private lazy var edgeAutoScroll = TextSelectionEdgeAutoScrollSupport(host: self)

    // MARK: UITextInput state

    weak var inputDelegate: (any UITextInputDelegate)?
    lazy var tokenizer: any UITextInputTokenizer = UITextInputStringTokenizer(textInput: self)
    var markedTextStyle: [NSAttributedString.Key: Any]?
    var markedTextRange: UITextRange? { nil }

    private var _selectedTextRange: TK2TextRange?
    var selectedTextRange: UITextRange? {
        get { _selectedTextRange }
        set {
            let next = (newValue as? TK2TextRange) ?? newValue.flatMap { r in
                guard let s = r.start as? TK2TextPosition, let e = r.end as? TK2TextPosition else { return nil }
                return TK2TextRange(start: s.offset, end: e.offset)
            }
            let wasSelected = hasActiveSelection
            let changed = (_selectedTextRange?.nsRange != next?.nsRange) || ((_selectedTextRange == nil) != (next == nil))
            _selectedTextRange = next
            let nowSelected = hasActiveSelection
            if changed {
                setNeedsDisplay()
            }
            if nowSelected {
                onInteractionTouch?()
            }
            if wasSelected != nowSelected {
                onSelectionStateChanged?(nowSelected)
            }
        }
    }

    var hasActiveSelection: Bool {
        guard let r = _selectedTextRange else { return false }
        return !r.isEmpty
    }

    var isDraggingHandle: Bool {
        edgeAutoScroll.isDraggingHandle
    }

    // MARK: Callbacks & identity

    var itemID: String = ""
    var partIndex: Int? = nil
    var isPlainUserMessage = false
    var isPending = false
    var hugsWidth = false
    var viewportRectProvider: (() -> CGRect?)?
    var onInteractionTouch: (() -> Void)?
    var onSelectionStateChanged: ((Bool) -> Void)?
    var onQuoteSelection: ((String, TextAnchor?, CGRect) -> Void)?
    var onPlainQuoteSelection: ((String) -> Void)?
    var onCopySelection: ((NSAttributedString, Bool) -> Void)?
    var onMoreActions: (() -> Void)?
    var onTapHighlight: ((MessageComment, CGRect) -> Void)?
    var onOpenURL: ((URL) -> Void)?
    var onTraitsChanged: (() -> Void)?

    // MARK: Init

    override init(frame: CGRect) {
        super.init(frame: frame)
        backgroundColor = .clear
        isOpaque = false
        clipsToBounds = false
        isUserInteractionEnabled = true
        contentMode = .redraw

        textContainer.lineFragmentPadding = 0
        textContainer.lineBreakMode = .byWordWrapping
        textLayoutManager.textContainer = textContainer
        textContentStorage.addTextLayoutManager(textLayoutManager)

        addInteraction(textInteraction)
        addGestureRecognizer(tapRecognizer)
        edgeAutoScroll.install(on: self)

        traitOverrides.preferredContentSizeCategory = WindowTextSize.readingCategory
        registerForTraitChanges([UITraitPreferredContentSizeCategory.self, UITraitUserInterfaceStyle.self]) { (v: MarkdownTextBlockView, _) in
            v.onTraitsChanged?()
            v.setNeedsDisplay()
        }
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    // MARK: Content updates & measurement

    func setContent(_ attributedString: NSAttributedString, activeComments: [MessageComment]) {
        activeCommentsByID = Dictionary(uniqueKeysWithValues: activeComments.map { ($0.id, $0) })
        if currentAttributedString.isEqual(to: attributedString) {
            return
        }
        let hadSelection = hasActiveSelection
        if hadSelection {
            clearSelection(notifyDelegate: true)
        }
        currentAttributedString = attributedString
        textContentStorage.attributedString = attributedString
        if bounds.width > 0.5 {
            textContainer.size = CGSize(width: bounds.width, height: .greatestFiniteMagnitude)
            lastLaidOutWidth = bounds.width
            textLayoutManager.ensureLayout(for: textLayoutManager.documentRange)
        }
        invalidateIntrinsicContentSize()
        setNeedsDisplay()
    }

    func measureSize(forWidth width: CGFloat, hugsWidth: Bool) -> CGSize {
        let clampedWidth = max(1, width.isFinite ? width : 320)
        guard currentAttributedString.length > 0 else {
            return CGSize(width: hugsWidth ? 0 : clampedWidth, height: 0)
        }
        if abs(textContainer.size.width - clampedWidth) > 0.25 || textContainer.size.height < 1_000_000 {
            textContainer.size = CGSize(width: clampedWidth, height: .greatestFiniteMagnitude)
        }
        textLayoutManager.ensureLayout(for: textLayoutManager.documentRange)

        var maxY: CGFloat = 0
        var maxLineWidth: CGFloat = 0
        textLayoutManager.enumerateTextLayoutFragments(
            from: textLayoutManager.documentRange.location,
            options: [.ensuresLayout]
        ) { fragment in
            let frame = fragment.layoutFragmentFrame
            maxY = max(maxY, frame.maxY)
            if hugsWidth {
                for line in fragment.textLineFragments {
                    maxLineWidth = max(maxLineWidth, frame.minX + line.typographicBounds.maxX)
                }
            }
            return true
        }
        let usage = textLayoutManager.usageBoundsForTextContainer
        let height = ceil(max(maxY, usage.maxY))
        let resolvedWidth = hugsWidth ? min(ceil(max(maxLineWidth, usage.width)), clampedWidth) : clampedWidth
        return CGSize(width: max(0, resolvedWidth), height: max(0, height))
    }

    override func layoutSubviews() {
        super.layoutSubviews()
        let width = bounds.width
        if width > 0.5, abs(width - lastLaidOutWidth) > 0.5 {
            lastLaidOutWidth = width
            textContainer.size = CGSize(width: width, height: .greatestFiniteMagnitude)
            textLayoutManager.ensureLayout(for: textLayoutManager.documentRange)
            invalidateIntrinsicContentSize()
            setNeedsDisplay()
        }
    }

    override func point(inside point: CGPoint, with event: UIEvent?) -> Bool {
        if hasActiveSelection {
            let reach = Theme.Lift.handleReach
            if bounds.insetBy(dx: -reach, dy: -reach).contains(point) {
                return true
            }
        }
        return super.point(inside: point, with: event)
    }

    override func willMove(toWindow newWindow: UIWindow?) {
        super.willMove(toWindow: newWindow)
        if newWindow == nil {
            teardown()
        }
    }

    func clearSelection(notifyDelegate: Bool = true) {
        guard _selectedTextRange != nil else { return }
        if notifyDelegate { inputDelegate?.selectionWillChange(self) }
        _selectedTextRange = nil
        if notifyDelegate { inputDelegate?.selectionDidChange(self) }
        onSelectionStateChanged?(false)
        setNeedsDisplay()
        if isFirstResponder {
            resignFirstResponder()
        }
    }

    func teardown() {
        edgeAutoScroll.stop()
        clearSelection(notifyDelegate: true)
    }

    // MARK: Same-layer TextKit 2 Drawing

    override func draw(_ rect: CGRect) {
        guard currentAttributedString.length > 0, let ctx = UIGraphicsGetCurrentContext() else { return }
        if bounds.width > 0.5, abs(textContainer.size.width - bounds.width) > 0.5 {
            textContainer.size = CGSize(width: bounds.width, height: .greatestFiniteMagnitude)
            lastLaidOutWidth = bounds.width
        }
        textLayoutManager.ensureLayout(for: textLayoutManager.documentRange)

        let fullRange = NSRange(location: 0, length: currentAttributedString.length)

        // 1. Blockquote cards & left vertical accent bar.
        drawQuoteBlocks(in: fullRange, context: ctx)

        // 2. Horizontal rules.
        drawHorizontalRules(in: fullRange, context: ctx)

        // 3. Inline code rounded capsules.
        drawInlineCodeCapsules(in: fullRange, context: ctx)

        // 4. Inline person pill rounded capsules.
        drawPersonPillCapsules(in: fullRange, context: ctx)

        // 5. Persistent inline quote highlights (same-layer rounded green fill + bottom accent line).
        drawQuoteHighlights(in: fullRange, context: ctx)

        // 6. TextKit 2 text fragments.
        let clipRect = rect.insetBy(dx: -32, dy: -32)
        textLayoutManager.enumerateTextLayoutFragments(
            from: textLayoutManager.documentRange.location,
            options: [.ensuresLayout]
        ) { fragment in
            let frame = fragment.layoutFragmentFrame
            if frame.maxY < clipRect.minY { return true }
            if frame.minY > clipRect.maxY { return false }
            fragment.draw(at: frame.origin, in: ctx)
            return true
        }

        // 7. Inline person avatars & inline file icons inside their reserved mark slots.
        drawPersonPillAvatars(in: fullRange, context: ctx)
        drawFileIcons(in: fullRange, context: ctx)
    }

    private func drawQuoteBlocks(in fullRange: NSRange, context ctx: CGContext) {
        var groupRects: [Int: CGRect] = [:]
        currentAttributedString.enumerateAttribute(.tk2QuoteBlock, in: fullRange) { value, range, _ in
            guard let id = (value as? NSNumber)?.intValue,
                  let textRange = self.textRange(forNSRange: range) else { return }
            self.textLayoutManager.enumerateTextSegments(
                in: textRange,
                type: .standard,
                options: [.rangeNotRequired]
            ) { _, segFrame, _, _ in
                guard !segFrame.isNull, !segFrame.isEmpty else { return true }
                groupRects[id] = groupRects[id]?.union(segFrame) ?? segFrame
                return true
            }
        }
        guard !groupRects.isEmpty else { return }
        let pad = Theme.Space.s
        for (_, linesRect) in groupRects {
            let box = CGRect(x: 0, y: linesRect.minY - pad, width: bounds.width, height: linesRect.height + 2 * pad)
            let card = UIBezierPath(roundedRect: box, cornerRadius: Theme.Radius.badge)
            UIColor(Theme.quoteBackground).setFill()
            card.fill()
            ctx.saveGState()
            card.addClip()
            UIColor(Theme.accent).setFill()
            ctx.fill(CGRect(x: box.minX, y: box.minY, width: Theme.Size.bar, height: box.height))
            ctx.restoreGState()
        }
    }

    private func drawHorizontalRules(in fullRange: NSRange, context ctx: CGContext) {
        currentAttributedString.enumerateAttribute(.tk2Rule, in: fullRange) { value, range, _ in
            guard value != nil, let textRange = self.textRange(forNSRange: range) else { return }
            self.textLayoutManager.enumerateTextSegments(
                in: textRange,
                type: .standard,
                options: [.rangeNotRequired]
            ) { _, segFrame, _, _ in
                guard !segFrame.isNull else { return true }
                ctx.saveGState()
                UIColor.separator.setFill()
                ctx.fill(CGRect(x: 0, y: segFrame.midY, width: self.bounds.width, height: Theme.Size.hairline))
                ctx.restoreGState()
                return false
            }
        }
    }

    private func drawInlineCodeCapsules(in fullRange: NSRange, context ctx: CGContext) {
        let fill = UIColor.secondarySystemFill.withAlphaComponent(0.55)
        currentAttributedString.enumerateAttribute(.tk2InlineCode, in: fullRange) { value, range, _ in
            guard value != nil, let textRange = self.textRange(forNSRange: range) else { return }
            self.textLayoutManager.enumerateTextSegments(
                in: textRange,
                type: .standard,
                options: [.rangeNotRequired]
            ) { _, segFrame, _, _ in
                guard !segFrame.isNull, !segFrame.isEmpty, segFrame.width > 0.5 else { return true }
                let capsule = segFrame.insetBy(dx: -2, dy: -0.5)
                ctx.saveGState()
                fill.setFill()
                UIBezierPath(roundedRect: capsule, cornerRadius: Theme.InlineComment.inlineCodeRadius).fill()
                ctx.restoreGState()
                return true
            }
        }
    }

    private func drawPersonPillCapsules(in fullRange: NSRange, context ctx: CGContext) {
        currentAttributedString.enumerateAttribute(.tk2PersonPill, in: fullRange) { value, range, _ in
            guard let pill = value as? TK2PersonPillAttachment,
                  let textRange = self.textRange(forNSRange: range) else { return }
            self.textLayoutManager.enumerateTextSegments(
                in: textRange,
                type: .standard,
                options: [.rangeNotRequired]
            ) { _, segFrame, _, _ in
                guard !segFrame.isNull, !segFrame.isEmpty, segFrame.width > 1 else { return true }
                let bg = segFrame.insetBy(
                    dx: -Theme.PeopleLookup.pillHorizontalPad,
                    dy: -Theme.PeopleLookup.pillVerticalPad
                )
                let radius = bg.height * Theme.PeopleLookup.pillCornerRatio
                let path = UIBezierPath(roundedRect: bg, cornerRadius: radius)
                ctx.saveGState()
                pill.pillFill.setFill()
                path.fill()
                pill.pillStroke.setStroke()
                path.lineWidth = Theme.PeopleLookup.pillBorderWidth
                path.stroke()
                ctx.restoreGState()
                return true
            }
        }
    }

    private func drawQuoteHighlights(in fullRange: NSRange, context ctx: CGContext) {
        let fill = UIColor(Theme.InlineComment.highlightFill)
        let underline = UIColor(Theme.positive).withAlphaComponent(0.55)
        currentAttributedString.enumerateAttribute(.tk2QuoteHighlightID, in: fullRange) { value, range, _ in
            guard value != nil, let textRange = self.textRange(forNSRange: range) else { return }
            self.textLayoutManager.enumerateTextSegments(
                in: textRange,
                type: .standard,
                options: [.rangeNotRequired]
            ) { _, segFrame, _, _ in
                guard !segFrame.isNull, !segFrame.isEmpty, segFrame.width > 0.5 else { return true }
                let bg = segFrame.insetBy(
                    dx: -Theme.InlineComment.highlightPadX,
                    dy: -Theme.InlineComment.highlightPadY
                )
                ctx.saveGState()
                fill.setFill()
                UIBezierPath(roundedRect: bg, cornerRadius: Theme.InlineComment.highlightRadius).fill()
                underline.setFill()
                let lineRect = CGRect(x: bg.minX + 1, y: bg.maxY - 1.5, width: max(0, bg.width - 2), height: 1.5)
                UIBezierPath(roundedRect: lineRect, cornerRadius: Theme.InlineComment.highlightUnderlineRadius).fill()
                ctx.restoreGState()
                return true
            }
        }
    }

    private func drawPersonPillAvatars(in fullRange: NSRange, context ctx: CGContext) {
        let markLen = PersonRefs.pillMark.utf16.count
        currentAttributedString.enumerateAttribute(.tk2PersonPill, in: fullRange) { value, range, _ in
            guard let pill = value as? TK2PersonPillAttachment,
                  range.length >= markLen,
                  let markRange = self.textRange(forNSRange: NSRange(location: range.location, length: markLen)) else { return }
            self.textLayoutManager.enumerateTextSegments(
                in: markRange,
                type: .standard,
                options: [.rangeNotRequired]
            ) { _, segFrame, _, _ in
                guard !segFrame.isNull, !segFrame.isEmpty else { return false }
                let maxSide = max(0, segFrame.width - Theme.PeopleLookup.pillAvatarGap)
                let side = min(max(maxSide, segFrame.height * 0.85), max(segFrame.height, Theme.PeopleLookup.pillAvatarSize))
                let circleRect = CGRect(
                    x: segFrame.minX,
                    y: segFrame.midY - side / 2,
                    width: side,
                    height: side
                )
                let circle = UIBezierPath(ovalIn: circleRect)
                ctx.saveGState()
                if let avatar = pill.avatarImage {
                    circle.addClip()
                    avatar.draw(in: circleRect)
                    ctx.restoreGState()
                    ctx.saveGState()
                    UIColor.label.withAlphaComponent(0.08).setStroke()
                    circle.lineWidth = Theme.PeopleLookup.pillBorderWidth
                    circle.stroke()
                } else {
                    pill.avatarFill.setFill()
                    circle.fill()
                    let attrs: [NSAttributedString.Key: Any] = [
                        .font: UIFont.systemFont(ofSize: side * Theme.PeopleLookup.pillMonogramScale, weight: .semibold),
                        .foregroundColor: pill.avatarInk,
                    ]
                    let str = pill.initial as NSString
                    let sz = str.size(withAttributes: attrs)
                    str.draw(at: CGPoint(x: circleRect.midX - sz.width / 2, y: circleRect.midY - sz.height / 2), withAttributes: attrs)
                }
                ctx.restoreGState()
                return false
            }
        }
    }

    private func drawFileIcons(in fullRange: NSRange, context ctx: CGContext) {
        currentAttributedString.enumerateAttribute(.tk2FileIcon, in: fullRange) { value, range, _ in
            guard let icon = value as? TK2FileIconAttachment,
                  let markRange = self.textRange(forNSRange: range) else { return }
            self.textLayoutManager.enumerateTextSegments(
                in: markRange,
                type: .standard,
                options: [.rangeNotRequired]
            ) { _, segFrame, _, _ in
                guard !segFrame.isNull, !segFrame.isEmpty else { return false }
                let side = segFrame.width * 0.8
                let config = UIImage.SymbolConfiguration(pointSize: max(10, side), weight: .regular)
                guard let image = UIImage(systemName: icon.symbol, withConfiguration: config)?
                    .withTintColor(icon.tint, renderingMode: .alwaysOriginal) else { return false }
                let scale = min(side / max(image.size.width, 1), side / max(image.size.height, 1))
                let size = CGSize(width: image.size.width * scale, height: image.size.height * scale)
                let drawRect = CGRect(
                    x: segFrame.minX + (side - size.width) / 2,
                    y: segFrame.midY - size.height / 2,
                    width: size.width,
                    height: size.height
                )
                ctx.saveGState()
                image.draw(in: drawRect)
                ctx.restoreGState()
                return false
            }
        }
    }

    // MARK: Same-layer Tap Hit-Testing (Quote Highlight vs Link vs Inline Code Copy)

    struct TapHit {
        enum Target {
            case highlight(MessageComment, CGRect)
            case link(URL)
        }
        var characterIndex: Int
        var target: Target
    }

    func tapHit(at point: CGPoint) -> TapHit? {
        guard let idx = exactGlyphCharacterIndex(at: point),
              idx >= 0, idx < currentAttributedString.length else { return nil }

        // 1. Existing quote highlight takes priority so tapping a highlighted span offers Edit / Remove.
        var effectiveRange = NSRange()
        if let commentID = currentAttributedString.attribute(.tk2QuoteHighlightID, at: idx, longestEffectiveRange: &effectiveRange, in: NSRange(location: 0, length: currentAttributedString.length)) as? UUID,
           let comment = activeCommentsByID[commentID] {
            let localRect = boundingRect(forNSRange: effectiveRange) ?? CGRect(origin: point, size: CGSize(width: 2, height: 20))
            return TapHit(characterIndex: idx, target: .highlight(comment, localRect))
        }

        // 2. Link / File link / Person pill / Inline code copy.
        if let url = currentAttributedString.attribute(.tk2Link, at: idx, effectiveRange: nil) as? URL {
            return TapHit(characterIndex: idx, target: .link(url))
        }

        return nil
    }

    @objc private func handleSingleTap(_ recognizer: UITapGestureRecognizer) {
        guard recognizer.state == .ended else { return }
        let point = recognizer.location(in: self)

        if hasActiveSelection {
            clearSelection(notifyDelegate: true)
            return
        }

        guard let hit = tapHit(at: point) else { return }
        switch hit.target {
        case .highlight(let comment, let localRect):
            Haptics.tap()
            onInteractionTouch?()
            let windowRect = convert(localRect, to: window)
            onTapHighlight?(comment, windowRect)
        case .link(let url):
            if let code = CodeCopyURL.parse(url) {
                CodeCopy.copy(code, said: String(localized: "Code copied"))
            } else {
                onOpenURL?(url)
            }
        }
    }

    // MARK: UIGestureRecognizerDelegate & UITextInteractionDelegate

    override func gestureRecognizerShouldBegin(_ gestureRecognizer: UIGestureRecognizer) -> Bool {
        if gestureRecognizer === tapRecognizer {
            if hasActiveSelection { return true }
            return tapHit(at: gestureRecognizer.location(in: self)) != nil
        }
        return super.gestureRecognizerShouldBegin(gestureRecognizer)
    }

    func gestureRecognizer(
        _ gestureRecognizer: UIGestureRecognizer,
        shouldRequireFailureOf otherGestureRecognizer: UIGestureRecognizer
    ) -> Bool {
        // Ensure single-tap link/highlight hit yields to long-press / drag recognizers from UITextInteraction
        // without adding a 300ms delay against double-tap on interactive links/highlights.
        if gestureRecognizer === tapRecognizer {
            let interactionGestures = textInteraction.gesturesForFailureRequirements
            if interactionGestures.contains(where: { $0 === otherGestureRecognizer }) {
                return otherGestureRecognizer is UILongPressGestureRecognizer
            }
        }
        return false
    }

    func gestureRecognizer(
        _ gestureRecognizer: UIGestureRecognizer,
        shouldRecognizeSimultaneouslyWith otherGestureRecognizer: UIGestureRecognizer
    ) -> Bool {
        false
    }

    func interactionShouldBegin(_ interaction: UITextInteraction, at point: CGPoint) -> Bool {
        currentAttributedString.length > 0
    }

    func interactionWillBegin(_ interaction: UITextInteraction) {
        onInteractionTouch?()
        if !isFirstResponder {
            _ = becomeFirstResponder()
        }
    }

    func interactionDidEnd(_ interaction: UITextInteraction) {
        if !hasActiveSelection {
            onSelectionStateChanged?(false)
        }
    }

    // MARK: UIResponder & Actions

    override var canBecomeFirstResponder: Bool { true }

    override func canPerformAction(_ action: Selector, withSender sender: Any?) -> Bool {
        switch action {
        case #selector(copy(_:)):
            return hasActiveSelection
        case #selector(selectAll(_:)):
            guard currentAttributedString.length > 0 else { return false }
            let curLen = _selectedTextRange?.nsRange.length ?? 0
            return curLen < currentAttributedString.length
        case #selector(cut(_:)), #selector(paste(_:)), #selector(delete(_:)):
            return false
        default:
            return super.canPerformAction(action, withSender: sender)
        }
    }

    override func copy(_ sender: Any?) {
        guard let nsRange = _selectedTextRange?.nsRange, nsRange.length > 0 else { return }
        if let onCopySelection {
            onCopySelection(currentAttributedString.attributedSubstring(from: nsRange), isPlainUserMessage)
        } else {
            UIPasteboard.general.string = MarkdownAttributedTextBuilder.cleanCopyText(currentAttributedString, in: nsRange)
        }
        clearSelection(notifyDelegate: true)
    }

    override func selectAll(_ sender: Any?) {
        guard currentAttributedString.length > 0 else { return }
        inputDelegate?.selectionWillChange(self)
        _selectedTextRange = TK2TextRange(start: 0, end: currentAttributedString.length)
        inputDelegate?.selectionDidChange(self)
        onSelectionStateChanged?(true)
        setNeedsDisplay()
    }

    // MARK: UITextInput Edit Menu (Leading Quote + System Copy/Look Up/Translate + Split-Column Clamp)

    func editMenu(for textRange: UITextRange, suggestedActions: [UIMenuElement]) -> UIMenu? {
        guard let tkRange = asTK2Range(textRange), !tkRange.isEmpty else { return nil }
        let nsRange = tkRange.nsRange
        let picked = MarkdownAttributedTextBuilder.cleanCopyText(currentAttributedString, in: nsRange)
            .trimmingCharacters(in: .whitespacesAndNewlines)

        var leading: [UIMenuElement] = []
        var trailing: [UIMenuElement] = []

        if !picked.isEmpty {
            if !isPending, let onQuoteSelection {
                let anchor = captureAnchor(for: nsRange, picked: picked)
                let rawLocalRect = boundingRect(forNSRange: nsRange) ?? bounds
                let fallbackWindowRect = convert(rawLocalRect, to: window)
                leading.append(UIAction(
                    title: String(localized: "Quote"),
                    image: UIImage(systemName: Theme.Icon.quote)
                ) { [weak self] _ in
                    let liveRect: CGRect
                    if let self, self.window != nil, let current = self.boundingRect(forNSRange: nsRange) {
                        liveRect = self.convert(current, to: self.window)
                    } else {
                        liveRect = fallbackWindowRect
                    }
                    self?.clearSelection(notifyDelegate: true)
                    onQuoteSelection(picked, anchor, liveRect)
                })
            } else if !isPending, let onPlainQuoteSelection {
                leading.append(UIAction(
                    title: String(localized: "Quote"),
                    image: UIImage(systemName: Theme.Icon.quote)
                ) { [weak self] _ in
                    self?.clearSelection(notifyDelegate: true)
                    onPlainQuoteSelection(picked)
                })
            }
        }

        if !picked.isEmpty {
            let lookupModel = AppModel.shared.textLookup
            if lookupModel.active, let word = TextLookupWords.plainWord(picked) {
                let context = TextLookupWords.context(in: currentAttributedString.string, around: nsRange)
                let rect = clampedMenuTargetRect(for: textRange)
                trailing.append(UIAction(
                    title: String(localized: "Look Up in \(lookupModel.providerName)"),
                    image: UIImage(systemName: Theme.Icon.lookUpWord)
                ) { [weak self] _ in
                    guard let self else { return }
                    TextLookupMenu.present(
                        TextLookupCard(model: lookupModel, word: word, context: context, source: "chat"),
                        from: self,
                        rect: rect.isEmpty ? self.bounds : rect
                    )
                })
            }
        }

        if let onMoreActions {
            trailing.append(UIAction(
                title: String(localized: "More Actions… [Inline Quote]"),
                image: UIImage(systemName: Theme.Icon.moreMenu)
            ) { [weak self] _ in
                self?.clearSelection(notifyDelegate: true)
                onMoreActions()
            })
        }

        var children: [UIMenuElement] = []
        if !leading.isEmpty {
            children.append(UIMenu(options: .displayInline, children: leading))
        }
        children.append(contentsOf: suggestedActions)
        if !trailing.isEmpty {
            children.append(UIMenu(options: .displayInline, children: trailing))
        }
        return UIMenu(children: children)
    }

    /// Computes the edit-menu target rect horizontally clamped inside the active split-view column (e.g. keeping the
    /// menu strictly right of the `x=320` divider on unfolded iPhone Duo landscape).
    func clampedMenuTargetRect(for range: UITextRange) -> CGRect {
        guard let tkRange = asTK2Range(range),
              let raw = boundingRect(forNSRange: tkRange.nsRange) else {
            return .zero
        }
        guard let window else { return raw }
        let paneLocal: CGRect
        if let vp = viewportRectProvider?(), !vp.isNull, !vp.isEmpty {
            paneLocal = convert(vp, from: window)
        } else if let sv = enclosingScrollView() {
            paneLocal = convert(sv.bounds, from: sv)
        } else {
            return raw
        }
        let windowLocal = convert(window.bounds, from: window)
        return InlineSelectionGeometry.clampedMenuTargetRect(
            raw,
            paneRectInLocal: paneLocal,
            windowRectInLocal: windowLocal
        )
    }

    /// Captures a resilient `TextAnchor` with layout-only room characters stripped.
    func captureAnchor(for range: NSRange, picked: String) -> TextAnchor? {
        guard !itemID.isEmpty, range.location >= 0, range.length > 0,
              NSMaxRange(range) <= currentAttributedString.length else { return nil }
        let cleanBefore = MarkdownAttributedTextBuilder.cleanCopyText(
            currentAttributedString,
            in: NSRange(location: 0, length: range.location)
        )
        let cleanSelected = MarkdownAttributedTextBuilder.cleanCopyText(currentAttributedString, in: range)
        let cleanFull = MarkdownAttributedTextBuilder.cleanCopyText(currentAttributedString)
        let cleanRange = NSRange(location: (cleanBefore as NSString).length, length: (cleanSelected as NSString).length)
        if let captured = TextAnchor.capture(itemID: itemID, partIndex: partIndex, in: cleanFull, utf16Range: cleanRange) {
            return captured
        }
        return TextAnchor(
            itemID: itemID,
            partIndex: partIndex,
            version: 1,
            utf16Start: cleanRange.location,
            utf16Length: (picked as NSString).length,
            before: String(cleanBefore.suffix(TextAnchor.maxBeforeUnits)),
            exact: picked
        )
    }

    // MARK: UIKeyInput & UITextInput protocol conformance

    var hasText: Bool { currentAttributedString.length > 0 }
    func insertText(_ text: String) {}
    func deleteBackward() {}

    var textInputView: UIView { self }
    var beginningOfDocument: UITextPosition { TK2TextPosition(0) }
    var endOfDocument: UITextPosition { TK2TextPosition(currentAttributedString.length) }

    func text(in range: UITextRange) -> String? {
        guard let r = asTK2Range(range) else { return nil }
        let nsRange = clampNSRange(r.nsRange)
        return (currentAttributedString.string as NSString).substring(with: nsRange)
    }

    func replace(_ range: UITextRange, withText text: String) {}
    func setMarkedText(_ markedText: String?, selectedRange: NSRange) {}
    func unmarkText() {}

    func textRange(from fromPosition: UITextPosition, to toPosition: UITextPosition) -> UITextRange? {
        guard let a = fromPosition as? TK2TextPosition, let b = toPosition as? TK2TextPosition else { return nil }
        let lo = clampOffset(min(a.offset, b.offset))
        let hi = clampOffset(max(a.offset, b.offset))
        return TK2TextRange(start: lo, end: hi)
    }

    func position(from position: UITextPosition, offset: Int) -> UITextPosition? {
        guard let p = position as? TK2TextPosition else { return nil }
        let next = p.offset + offset
        guard next >= 0, next <= currentAttributedString.length else { return nil }
        return TK2TextPosition(next)
    }

    func position(from position: UITextPosition, in direction: UITextLayoutDirection, offset: Int) -> UITextPosition? {
        guard let p = position as? TK2TextPosition else { return nil }
        switch direction {
        case .right:
            return self.position(from: p, offset: offset)
        case .left:
            return self.position(from: p, offset: -offset)
        case .up, .down:
            let caret = caretRect(for: p)
            let step = max(caret.height, 18) * CGFloat(offset) * (direction == .down ? 1 : -1)
            let target = CGPoint(x: caret.midX, y: caret.midY + step)
            return closestPosition(to: target)
        @unknown default:
            return nil
        }
    }

    func compare(_ position: UITextPosition, to other: UITextPosition) -> ComparisonResult {
        guard let a = position as? TK2TextPosition, let b = other as? TK2TextPosition else { return .orderedSame }
        if a.offset < b.offset { return .orderedAscending }
        if a.offset > b.offset { return .orderedDescending }
        return .orderedSame
    }

    func offset(from: UITextPosition, to toPosition: UITextPosition) -> Int {
        guard let a = from as? TK2TextPosition, let b = toPosition as? TK2TextPosition else { return 0 }
        return b.offset - a.offset
    }

    func position(within range: UITextRange, farthestIn direction: UITextLayoutDirection) -> UITextPosition? {
        guard let r = asTK2Range(range) else { return nil }
        switch direction {
        case .left, .up: return r.startPos
        case .right, .down: return r.endPos
        @unknown default: return r.startPos
        }
    }

    func characterRange(byExtending position: UITextPosition, in direction: UITextLayoutDirection) -> UITextRange? {
        guard let p = position as? TK2TextPosition else { return nil }
        switch direction {
        case .left, .up:
            return TK2TextRange(start: 0, end: p.offset)
        case .right, .down:
            return TK2TextRange(start: p.offset, end: currentAttributedString.length)
        @unknown default:
            return TK2TextRange(start: p.offset, end: p.offset)
        }
    }

    func baseWritingDirection(for position: UITextPosition, in direction: UITextStorageDirection) -> NSWritingDirection {
        .natural
    }

    func setBaseWritingDirection(_ writingDirection: NSWritingDirection, for range: UITextRange) {}

    func firstRect(for range: UITextRange) -> CGRect {
        guard let r = asTK2Range(range),
              let textRange = textRange(forNSRange: r.nsRange) else {
            return .zero
        }
        ensureLayoutForQueries()
        var first = CGRect.null
        textLayoutManager.enumerateTextSegments(
            in: textRange,
            type: .selection,
            options: [.rangeNotRequired]
        ) { _, segFrame, _, _ in
            if !segFrame.isNull, !segFrame.isEmpty {
                first = segFrame
                return false
            }
            return true
        }
        if first.isNull {
            first = caretRect(for: r.startPos)
        }
        // Keep system edit menu & Look Up popovers inside the active split-view column on wide displays.
        if let active = _selectedTextRange, active.nsRange == r.nsRange, window != nil {
            let clamped = clampedMenuTargetRect(for: range)
            if !clamped.isNull, !clamped.isEmpty {
                return CGRect(x: clamped.minX, y: first.minY, width: clamped.width, height: first.height)
            }
        }
        return first
    }

    func caretRect(for position: UITextPosition) -> CGRect {
        guard let p = position as? TK2TextPosition else { return CGRect(x: 0, y: 0, width: 2, height: 20) }
        ensureLayoutForQueries()
        let len = currentAttributedString.length
        guard len > 0 else { return CGRect(x: 0, y: 0, width: 2, height: 20) }
        let clamped = clampOffset(p.offset)
        guard let loc = textContentStorage.location(textContentStorage.documentRange.location, offsetBy: clamped) else {
            return CGRect(x: 0, y: 0, width: 2, height: 20)
        }
        var result = CGRect.null
        textLayoutManager.enumerateTextSegments(
            in: NSTextRange(location: loc),
            type: .standard,
            options: [.rangeNotRequired]
        ) { _, segFrame, _, _ in
            if !segFrame.isNull, segFrame.height > 0 {
                result = CGRect(x: segFrame.minX, y: segFrame.minY, width: 2, height: segFrame.height)
                return false
            }
            return true
        }
        if result.isNull {
            // End-of-document fallback: place caret at the trailing edge of the last line fragment.
            var lastRect = CGRect(x: 0, y: 0, width: 2, height: 20)
            textLayoutManager.enumerateTextLayoutFragments(
                from: textLayoutManager.documentRange.endLocation,
                options: [.reverse, .ensuresLayout]
            ) { fragment in
                if let line = fragment.textLineFragments.last {
                    let origin = fragment.layoutFragmentFrame.origin
                    let b = line.typographicBounds
                    lastRect = CGRect(x: origin.x + b.maxX, y: origin.y + b.minY, width: 2, height: max(b.height, 18))
                }
                return false
            }
            return lastRect
        }
        return result
    }

    func selectionRects(for range: UITextRange) -> [UITextSelectionRect] {
        guard let r = asTK2Range(range), !r.isEmpty,
              let textRange = textRange(forNSRange: r.nsRange) else { return [] }
        ensureLayoutForQueries()
        var boxes: [CGRect] = []
        textLayoutManager.enumerateTextSegments(
            in: textRange,
            type: .selection,
            options: [.rangeNotRequired]
        ) { _, segFrame, _, _ in
            if !segFrame.isNull, !segFrame.isEmpty, segFrame.width > 0.1, segFrame.height > 0.1 {
                boxes.append(segFrame)
            }
            return true
        }
        guard !boxes.isEmpty else { return [] }
        return boxes.enumerated().map { idx, box in
            TK2SelectionRect(box, containsStart: idx == 0, containsEnd: idx == boxes.count - 1)
        }
    }

    func closestPosition(to point: CGPoint) -> UITextPosition? {
        guard let offset = nearestCharacterOffset(to: point) else { return TK2TextPosition(0) }
        return TK2TextPosition(offset)
    }

    func closestPosition(to point: CGPoint, within range: UITextRange) -> UITextPosition? {
        guard let pos = closestPosition(to: point) as? TK2TextPosition,
              let r = asTK2Range(range) else { return range.start }
        let clamped = min(max(pos.offset, r.startPos.offset), r.endPos.offset)
        return TK2TextPosition(clamped)
    }

    func characterRange(at point: CGPoint) -> UITextRange? {
        let len = currentAttributedString.length
        guard len > 0 else { return nil }
        guard let rawOffset = nearestCharacterOffset(to: point) else { return nil }
        let ns = currentAttributedString.string as NSString
        let idx = min(max(rawOffset, 0), len - 1)
        let composed = ns.rangeOfComposedCharacterSequence(at: idx)
        return TK2TextRange(nsRange: composed)
    }

    // MARK: Helper methods for edge auto-scroll & geometry

    func handleEnd(atWindowPoint windowPoint: CGPoint) -> LiftLayout.End? {
        guard let r = _selectedTextRange, !r.isEmpty else { return nil }
        let rects = selectionRects(for: r)
        let local = convert(windowPoint, from: window)
        return LiftLayout.handle(
            at: local,
            start: rects.first(where: \.containsStart)?.rect,
            end: rects.last(where: \.containsEnd)?.rect,
            reach: Theme.Size.tapTarget
        )
    }

    func extendSelection(end: LiftLayout.End, toWindowPoint windowPoint: CGPoint) {
        guard let cur = _selectedTextRange,
              let at = closestPosition(to: convert(windowPoint, from: window)) as? TK2TextPosition else { return }
        let next: TK2TextRange? = switch end {
        case .start:
            at.offset < cur.endPos.offset ? TK2TextRange(start: at.offset, end: cur.endPos.offset) : nil
        case .end:
            at.offset > cur.startPos.offset ? TK2TextRange(start: cur.startPos.offset, end: at.offset) : nil
        }
        guard let next, next.nsRange != cur.nsRange else { return }
        inputDelegate?.selectionWillChange(self)
        _selectedTextRange = next
        inputDelegate?.selectionDidChange(self)
        setNeedsDisplay()
    }

    func enclosingScrollView() -> UIScrollView? {
        var v = superview
        while let cur = v {
            if let sv = cur as? UIScrollView, sv.isScrollEnabled, sv.contentSize.height > sv.bounds.height + 1 {
                return sv
            }
            v = cur.superview
        }
        return nil
    }

    func visibleViewportInWindow(scrollView: UIScrollView, window: UIWindow) -> CGRect {
        if let vp = viewportRectProvider?(), !vp.isNull, !vp.isEmpty {
            return vp
        }
        return scrollView.convert(scrollView.bounds, to: window).standardized
    }

    // MARK: Internal TextKit 2 coordinate & range mapping

    private func ensureLayoutForQueries() {
        if bounds.width > 0.5, abs(textContainer.size.width - bounds.width) > 0.5 {
            textContainer.size = CGSize(width: bounds.width, height: .greatestFiniteMagnitude)
            lastLaidOutWidth = bounds.width
        }
        textLayoutManager.ensureLayout(for: textLayoutManager.documentRange)
    }

    private func asTK2Range(_ range: UITextRange) -> TK2TextRange? {
        if let tk = range as? TK2TextRange { return tk }
        guard let s = range.start as? TK2TextPosition, let e = range.end as? TK2TextPosition else { return nil }
        return TK2TextRange(start: s.offset, end: e.offset)
    }

    private func clampOffset(_ offset: Int) -> Int {
        min(max(offset, 0), currentAttributedString.length)
    }

    private func clampNSRange(_ range: NSRange) -> NSRange {
        let lo = clampOffset(range.location)
        let hi = clampOffset(NSMaxRange(range))
        return NSRange(location: lo, length: max(0, hi - lo))
    }

    private func textRange(forNSRange range: NSRange) -> NSTextRange? {
        let clamped = clampNSRange(range)
        let docStart = textContentStorage.documentRange.location
        guard let startLoc = textContentStorage.location(docStart, offsetBy: clamped.location),
              let endLoc = textContentStorage.location(docStart, offsetBy: NSMaxRange(clamped)) else {
            return nil
        }
        return NSTextRange(location: startLoc, end: endLoc)
    }

    func boundingRect(forNSRange range: NSRange) -> CGRect? {
        guard let textRange = textRange(forNSRange: range) else { return nil }
        ensureLayoutForQueries()
        var unionRect = CGRect.null
        textLayoutManager.enumerateTextSegments(
            in: textRange,
            type: .selection,
            options: [.rangeNotRequired]
        ) { _, segFrame, _, _ in
            if !segFrame.isNull, !segFrame.isEmpty {
                unionRect = unionRect.union(segFrame)
            }
            return true
        }
        return unionRect.isNull ? nil : unionRect
    }

    /// Maps `point` (in view coordinates) to the nearest UTF-16 caret offset in `0...length`, clamping cleanly above
    /// the first line, below the last line, and past line ends.
    private func nearestCharacterOffset(to point: CGPoint) -> Int? {
        let len = currentAttributedString.length
        guard len > 0 else { return nil }
        ensureLayoutForQueries()

        var chosenFragment: NSTextLayoutFragment?
        var bestDist = CGFloat.infinity

        textLayoutManager.enumerateTextLayoutFragments(
            from: textLayoutManager.documentRange.location,
            options: [.ensuresLayout]
        ) { fragment in
            let frame = fragment.layoutFragmentFrame
            if point.y >= frame.minY && point.y <= frame.maxY {
                chosenFragment = fragment
                bestDist = 0
                return false
            }
            let dist = point.y < frame.minY ? (frame.minY - point.y) : (point.y - frame.maxY)
            if dist < bestDist {
                bestDist = dist
                chosenFragment = fragment
            }
            return true
        }

        guard let fragment = chosenFragment, !fragment.textLineFragments.isEmpty else { return nil }
        let fragOrigin = fragment.layoutFragmentFrame.origin
        let elementStart = textContentStorage.offset(
            from: textContentStorage.documentRange.location,
            to: fragment.rangeInElement.location
        )

        var chosenLine = fragment.textLineFragments[0]
        var bestLineDist = CGFloat.infinity
        for line in fragment.textLineFragments {
            let lineRect = line.typographicBounds.offsetBy(dx: fragOrigin.x, dy: fragOrigin.y)
            if point.y >= lineRect.minY && point.y <= lineRect.maxY {
                chosenLine = line
                break
            }
            let dist = point.y < lineRect.minY ? (lineRect.minY - point.y) : (point.y - lineRect.maxY)
            if dist < bestLineDist {
                bestLineDist = dist
                chosenLine = line
            }
        }

        let lineRect = chosenLine.typographicBounds.offsetBy(dx: fragOrigin.x, dy: fragOrigin.y)
        let lineRange = chosenLine.characterRange
        let nsFull = currentAttributedString.string as NSString
        var lineEndOffset = clampOffset(elementStart + NSMaxRange(lineRange))
        let lineStartOffset = clampOffset(elementStart + lineRange.location)
        if lineEndOffset > lineStartOffset,
           nsFull.character(at: lineEndOffset - 1) == 0x0A {
            lineEndOffset -= 1
        }

        if point.x <= lineRect.minX {
            return lineStartOffset
        }
        if point.x >= lineRect.maxX {
            return lineEndOffset
        }

        let pointInLine = CGPoint(x: point.x - lineRect.minX, y: point.y - lineRect.minY)
        let localIdx = chosenLine.characterIndex(for: pointInLine)
        if localIdx == NSNotFound {
            return lineEndOffset
        }
        var docOffset = clampOffset(elementStart + localIdx)
        if docOffset < lineEndOffset {
            let fraction = chosenLine.fractionOfDistanceThroughGlyph(for: pointInLine)
            if fraction > 0.5 {
                let composed = nsFull.rangeOfComposedCharacterSequence(at: docOffset)
                docOffset = min(NSMaxRange(composed), lineEndOffset)
            }
        }
        return min(max(docOffset, lineStartOffset), lineEndOffset)
    }

    /// Strict glyph hit-test for single-tap on links/highlights: returns `nil` when `point` falls outside the actual
    /// glyph bounding box (e.g. empty margin to the right of a short line).
    private func exactGlyphCharacterIndex(at point: CGPoint) -> Int? {
        let len = currentAttributedString.length
        guard len > 0 else { return nil }
        ensureLayoutForQueries()

        var hitFragment: NSTextLayoutFragment?
        textLayoutManager.enumerateTextLayoutFragments(
            from: textLayoutManager.documentRange.location,
            options: [.ensuresLayout]
        ) { fragment in
            if fragment.layoutFragmentFrame.insetBy(dx: -4, dy: -4).contains(point) {
                hitFragment = fragment
                return false
            }
            return true
        }
        guard let fragment = hitFragment else { return nil }
        let fragOrigin = fragment.layoutFragmentFrame.origin
        let elementStart = textContentStorage.offset(
            from: textContentStorage.documentRange.location,
            to: fragment.rangeInElement.location
        )

        for line in fragment.textLineFragments {
            let lineRect = line.typographicBounds.offsetBy(dx: fragOrigin.x, dy: fragOrigin.y)
            guard lineRect.insetBy(dx: -4, dy: -4).contains(point) else { continue }
            let clampedX = min(max(point.x - lineRect.minX, 0), max(0, lineRect.width - 0.5))
            let clampedY = min(max(point.y - lineRect.minY, 0), max(0, lineRect.height - 0.5))
            let localIdx = line.characterIndex(for: CGPoint(x: clampedX, y: clampedY))
            guard localIdx != NSNotFound else { continue }
            let docIdx = elementStart + localIdx
            if docIdx >= 0, docIdx < len {
                return docIdx
            }
        }
        return nil
    }
}

// MARK: - SwiftUI Bridge (`UIViewRepresentable` with `(proposedWidth, contentFingerprint)` size cache)

struct MarkdownTextBlockRepresentable: UIViewRepresentable {
    enum Mode {
        case markdown(
            source: String,
            quiet: Bool,
            folders: Set<String>,
            people: [String: ResolvedPerson],
            avatarVersion: Int,
            origin: APIClient?
        )
        case plain(
            text: String,
            ink: Color,
            link: Color,
            linkedWords: AttributedString?,
            icons: [Int: InlineFileIcon]
        )
    }

    var mode: Mode
    var itemID: String
    var partIndex: Int?
    var isPending: Bool
    var hugsWidth: Bool
    var activeComments: [MessageComment]
    var menu: MessageMenu?
    var openURL: OpenURLAction
    var displayScale: CGFloat
    var colorScheme: ColorScheme
    var dynamicTypeSize: DynamicTypeSize

    final class Coordinator {
        var sizeCache = MarkdownTextBlockSizeCache(limit: 12)
        var lastFingerprint: Int = 0
        var lastAttributedString: NSAttributedString?
    }

    func makeCoordinator() -> Coordinator { Coordinator() }

    func makeUIView(context: Context) -> MarkdownTextBlockView {
        let view = MarkdownTextBlockView()
        view.hugsWidth = hugsWidth
        return view
    }

    func updateUIView(_ view: MarkdownTextBlockView, context: Context) {
        let fingerprint = computeFingerprint(traits: view.traitCollection)
        let coordinator = context.coordinator

        view.itemID = itemID
        view.partIndex = partIndex
        view.isPending = isPending
        view.hugsWidth = hugsWidth
        if case .plain = mode {
            view.isPlainUserMessage = true
        } else {
            view.isPlainUserMessage = false
        }

        if coordinator.lastFingerprint != fingerprint || coordinator.lastAttributedString == nil {
            let built = buildAttributedString(traits: view.traitCollection)
            coordinator.lastFingerprint = fingerprint
            coordinator.lastAttributedString = built
            view.setContent(built, activeComments: activeComments)
        } else if let cached = coordinator.lastAttributedString {
            view.setContent(cached, activeComments: activeComments)
        }

        let menu = menu
        let itemID = itemID
        let openURL = openURL
        view.viewportRectProvider = { menu?.inlineViewportRect?() }
        view.onInteractionTouch = { menu?.noteInlineGesture() }
        view.onSelectionStateChanged = { [weak view] selected in
            guard let menu, let view else { return }
            if selected {
                menu.registerActiveTextSelection(view)
            } else {
                menu.unregisterActiveTextSelection(view)
            }
        }
        view.onQuoteSelection = (menu?.addComment != nil && !isPending) ? { picked, anchor, sourceRect in
            menu?.openQuoteComposer(quoted: picked, anchor: anchor, sourceRect: sourceRect)
        } : nil
        view.onPlainQuoteSelection = (!isPending && menu?.quote != nil) ? { picked in
            let isUser: Bool = if case .plain = mode { true } else { false }
            menu?.quote?(picked, itemID, isUser, ContextRef.selectionPart)
        } : nil
        view.onCopySelection = { attributed, isPlain in
            guard let menu else { return }
            let clean = MarkdownAttributedTextBuilder.cleanCopyText(attributed)
            if isPlain {
                menu.copy(clean, asMarkdown: false)
            } else {
                let rich = MarkdownAttributedTextBuilder.richCopyAttributed(
                    attributed,
                    in: NSRange(location: 0, length: attributed.length)
                )
                RichClipboard.copy(clean, formatted: rich)
                Haptics.success()
                menu.confirmCopyToast()
            }
        }
        view.onMoreActions = (!itemID.isEmpty && menu != nil) ? {
            menu?.requestMessageLift(id: itemID)
        } : nil
        view.onTapHighlight = { comment, _ in
            menu?.openEditComment(comment)
        }
        view.onOpenURL = { url in
            openURL(url)
        }
        view.onTraitsChanged = { [weak view] in
            guard let view else { return }
            coordinator.sizeCache.clear()
            coordinator.lastFingerprint = 0
            let rebuilt = buildAttributedString(traits: view.traitCollection)
            coordinator.lastAttributedString = rebuilt
            view.setContent(rebuilt, activeComments: activeComments)
        }
    }

    func sizeThatFits(_ proposal: ProposedViewSize, uiView: MarkdownTextBlockView, context: Context) -> CGSize? {
        let proposedWidth = proposal.width ?? uiView.bounds.width
        guard proposedWidth.isFinite, proposedWidth > 0 else { return nil }
        let fingerprint = computeFingerprint(traits: uiView.traitCollection)
        let coordinator = context.coordinator
        if coordinator.lastFingerprint != fingerprint || coordinator.lastAttributedString == nil {
            let built = buildAttributedString(traits: uiView.traitCollection)
            coordinator.lastFingerprint = fingerprint
            coordinator.lastAttributedString = built
            uiView.setContent(built, activeComments: activeComments)
        }
        if let cached = coordinator.sizeCache.get(width: proposedWidth, fingerprint: fingerprint, hugsWidth: hugsWidth) {
            return cached
        }
        let measured = uiView.measureSize(forWidth: proposedWidth, hugsWidth: hugsWidth)
        coordinator.sizeCache.store(measured, width: proposedWidth, fingerprint: fingerprint, hugsWidth: hugsWidth)
        return measured
    }

    static func dismantleUIView(_ uiView: MarkdownTextBlockView, coordinator: Coordinator) {
        uiView.teardown()
        coordinator.sizeCache.clear()
    }

    private func buildAttributedString(traits: UITraitCollection) -> NSAttributedString {
        let design = UIFontDescriptor.SystemDesign(StyleSpec.current.fontDesign)
        switch mode {
        case .markdown(let source, let quiet, let folders, let people, _, let origin):
            let look = ReplyText.Look(.reply(quiet: quiet), design: design, traits: traits)
            let ctx = MarkdownAttributedTextBuilder.Context(
                look: look,
                folders: folders,
                people: people,
                displayScale: displayScale,
                origin: origin
            )
            return MarkdownAttributedTextBuilder.buildMarkdown(source, context: ctx, comments: activeComments)
        case .plain(let text, let ink, let link, let linkedWords, let icons):
            return MarkdownAttributedTextBuilder.buildPlain(
                text,
                ink: ink,
                link: link,
                linkedWords: linkedWords,
                icons: icons,
                design: design,
                traits: traits,
                comments: activeComments
            )
        }
    }

    func computeFingerprint(traits: UITraitCollection) -> Int {
        var h = Hasher()
        h.combine(colorScheme == .dark)
        h.combine(dynamicTypeSize.hashValue)
        h.combine(traits.preferredContentSizeCategory.rawValue)
        h.combine(traits.userInterfaceStyle.rawValue)
        h.combine(displayScale)
        h.combine(StyleSpec.current.fontDesign.hashValue)
        h.combine(Theme.Font.scale)
        h.combine(hugsWidth)
        switch mode {
        case .markdown(let source, let quiet, let folders, let people, let avatarVersion, let origin):
            h.combine(0)
            h.combine(source)
            h.combine(quiet)
            h.combine(folders)
            for key in people.keys.sorted() {
                h.combine(key)
                h.combine(people[key])
            }
            h.combine(avatarVersion)
            h.combine(origin?.config)
        case .plain(let text, let ink, let link, let linkedWords, let icons):
            h.combine(1)
            h.combine(text)
            h.combine(UIColor(ink).resolvedColor(with: traits))
            h.combine(UIColor(link).resolvedColor(with: traits))
            h.combine(linkedWords)
            for offset in icons.keys.sorted() {
                h.combine(offset)
                if let icon = icons[offset] {
                    h.combine(icon.symbol)
                    h.combine(UIColor(icon.color).resolvedColor(with: traits))
                }
            }
        }
        for c in activeComments {
            h.combine(c.id)
            h.combine(c.anchor)
        }
        return h.finalize()
    }
}

// MARK: - Hybrid Block Renderer (Single-Engine TextKit 2 for Prose + In-Place SwiftUI for Rich Blocks)

/// Bounded main-actor cache for `MarkdownBlockSplitter.split` and rich `MarkdownContent` instances so
/// `HybridMarkdownView.body` performs zero Markdown parsing on selection, quote, or scroll-driven redraws (P4).
@MainActor enum HybridMarkdownBlockCache {
    struct Entry {
        var block: MarkdownBlockSplitter.Block
        var richContent: MarkdownContent?
    }

    private static var entries: [String: [Entry]] = [:]
    private static var order: [String] = []
    static let maxEntries = 128

    static func blocks(for source: String) -> [Entry] {
        if let cached = entries[source] {
            return cached
        }
        let split = MarkdownBlockSplitter.split(source).map { block in
            Entry(
                block: block,
                richContent: block.kind == .rich ? MarkdownContent(lines: block.markdown) : nil
            )
        }
        if entries.count >= maxEntries, let oldest = order.first {
            order.removeFirst()
            entries.removeValue(forKey: oldest)
        }
        entries[source] = split
        order.append(source)
        return split
    }

    static func clear() {
        entries.removeAll()
        order.removeAll()
    }
}

/// Renders finished chat Markdown as an interleaved sequence of:
/// - Pure TextKit 2 `MarkdownTextBlockRepresentable` blocks for prose/headings/lists/inline-code/links/short-quotes
///   (zero layout shift, direct in-place text selection & same-layer quote highlights);
/// - Native SwiftUI `Markdown` blocks for code blocks (`ReplyCodeBlock`), tables (`FittedTable`),
///   math/mermaid (`RenderedBlock`), pictures (`ReplyPictureRun`), cards (`AssistantViewCard`),
///   foldable long quotes (`ReplyQuote`), and inline formula paragraphs (`InlineFormula`).
struct HybridMarkdownView: View {
    var markdownSource: String
    var quiet: Bool
    var folders: Set<String>
    var people: [String: ResolvedPerson]
    var avatarVersion: Int
    var origin: APIClient?

    @Environment(MessageMenu.self) private var menu: MessageMenu?
    @Environment(\.messageBar) private var bar
    @Environment(\.inlineQuoteComments) private var activeComments
    @Environment(\.inlineQuotePartIndex) private var partIndex
    @Environment(\.openURL) private var openURL
    @Environment(\.displayScale) private var displayScale
    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        let blocks = HybridMarkdownBlockCache.blocks(for: markdownSource)
        if blocks.count == 1, blocks[0].block.kind == .text {
            textBlock(blocks[0].block.markdown)
        } else {
            VStack(alignment: .leading, spacing: Theme.Space.flush) {
                ForEach(blocks, id: \.block.id) { entry in
                    Group {
                        switch entry.block.kind {
                        case .text:
                            textBlock(entry.block.markdown)
                        case .rich:
                            Markdown(entry.richContent ?? MarkdownContent(lines: entry.block.markdown))
                        }
                    }
                    .padding(.top, entry.block.topGap)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func textBlock(_ source: String) -> some View {
        MarkdownTextBlockRepresentable(
            mode: .markdown(
                source: source,
                quiet: quiet,
                folders: folders,
                people: people,
                avatarVersion: avatarVersion,
                origin: origin
            ),
            itemID: bar?.id ?? "",
            partIndex: partIndex,
            isPending: bar?.pending ?? false,
            hugsWidth: false,
            activeComments: activeComments ?? [],
            menu: menu,
            openURL: openURL,
            displayScale: displayScale,
            colorScheme: colorScheme,
            dynamicTypeSize: dynamicTypeSize
        )
        .markdownMeasure(source)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
#endif

/// Geometry helper for horizontally clamping a system edit menu's target rect inside a split-view chat column.
nonisolated enum InlineSelectionGeometry {
    /// Horizontally clamps a system edit menu's `targetRect` (in text-block local coordinates) when the active inline
    /// selection lives inside a split-view column adjacent to a sidebar, preserving vertical `minY` and `height`
    /// verbatim so the menu still hugs the selection above/below without covering handles or crossing the split divider.
    static func clampedMenuTargetRect(
        _ localTarget: CGRect,
        paneRectInLocal: CGRect,
        windowRectInLocal: CGRect,
        menuHalfWidth: CGFloat = 180,
        dividerClearance: CGFloat = Theme.Space.m,
        splitThreshold: CGFloat = 80
    ) -> CGRect {
        guard !localTarget.isNull, !localTarget.isEmpty,
              !paneRectInLocal.isNull, !paneRectInLocal.isEmpty,
              !windowRectInLocal.isNull, !windowRectInLocal.isEmpty else {
            return localTarget
        }
        let hasLeadingColumn = (paneRectInLocal.minX - windowRectInLocal.minX) >= splitThreshold
        let hasTrailingColumn = (windowRectInLocal.maxX - paneRectInLocal.maxX) >= splitThreshold
        guard hasLeadingColumn || hasTrailingColumn else { return localTarget }

        let inset = menuHalfWidth + dividerClearance
        let minAllowedX = hasLeadingColumn ? (paneRectInLocal.minX + inset) : windowRectInLocal.minX
        let maxAllowedX = hasTrailingColumn ? (paneRectInLocal.maxX - inset) : windowRectInLocal.maxX
        let anchorX: CGFloat
        if minAllowedX <= maxAllowedX {
            anchorX = min(max(localTarget.midX, minAllowedX), maxAllowedX)
        } else {
            anchorX = paneRectInLocal.midX
        }
        guard abs(anchorX - localTarget.midX) > 0.5 else { return localTarget }
        return CGRect(x: anchorX - 1, y: localTarget.minY, width: 2, height: localTarget.height)
    }
}
