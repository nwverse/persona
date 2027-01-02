import Foundation
import PersonaModuleAPI
import PersonaWire
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Inline pinned message action icons & inline reply footer layout (`Theme.MessageActionIcon`, #53047, #53284):
/// compact horizontal icon spacing with downward-biased 44 pt vertical touch areas, inline merging to the left of
/// timestamp/cost metadata when present, and clean fallback on narrow widths or long metadata.
@MainActor
@Suite(.serialized)
struct MessageActionIconTests {
    private func pinnedProjection(_ ids: [MessageFooterPlacement], hidden: [MessageFooterPlacement] = []) -> UIPlacementProjection {
        let region = MessageFooterPlacement.region
        let baseEntries = (ids + hidden).map {
            UIPlacementEntry(id: $0.id, binding: .init(hosts: ["ios"]), visibility: .hidden)
        }
        let overrideEntries = ids.map { UIPlacementEntry(id: $0.id, visibility: .pinned) }
            + hidden.map { UIPlacementEntry(id: $0.id, visibility: .hidden) }
        let base = UIPlacementBucket(scope: .init("global"), regionId: region.id, entries: baseEntries)
        let phone = UIPlacementBucket(scope: .init("ios:compact"), regionId: region.id, entries: overrideEntries)
        return UIPlacementProjection(
            layout: .init(baseline: [base], overrides: [phone]),
            recommendation: .init(baseline: [base]),
            scope: .iPhone,
            region: region
        )
    }

    private func sampleUsageView(_ label: String = "Approx. $0.17") -> ReplyUsageView {
        ReplyUsageView(
            label: label,
            detail: ReplyUsageDetail(
                value: "$0.17",
                estimate: true,
                shares: [],
                tokens: nil,
                duration: nil,
                model: nil,
                lowCache: false
            ),
            lines: ["Estimated cost: $0.17"],
            actionLabel: "Request details"
        )
    }

    private func sampleItem(id: String = "msg#1", role: String = "assistant", text: String = "Done.", hasTimestamp: Bool = true) -> Item {
        Item(
            id: id,
            seq: 1,
            ts: hasTimestamp ? Date(timeIntervalSince1970: 1_767_341_700) : nil,
            role: role,
            kind: .text,
            text: text,
            toolUseID: nil,
            toolName: nil,
            toolInput: nil,
            isError: nil,
            image: nil
        )
    }

    private static let probeSpace = "message-action-icon-tests-footer"

    private func hostAndMeasure<V: View>(
        _ content: V,
        width: CGFloat,
        ids: [String]
    ) throws -> (frames: [String: CGRect], measuredSize: CGSize) {
        var measuredSize: CGSize = .zero
        var collectedFrames: [String: CGRect] = [:]
        let wrapped = VStack(alignment: .leading, spacing: 0) {
            content
                .frame(width: width)
                .onGeometryChange(for: CGSize.self) { $0.size } action: { measuredSize = $0 }
            Spacer(minLength: 0)
        }
        .frame(width: width, height: 240, alignment: .topLeading)
        .coordinateSpace(.named(Self.probeSpace))
        .onPreferenceChange(MessageFooterFramesKey.self) { collectedFrames = $0 }

        let controller = UIHostingController(rootView: wrapped)
        controller.view.backgroundColor = .clear
        let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
        let scene = try #require(scenes.first { $0.activationState == .foregroundActive } ?? scenes.first)
        let previousKey = scene.keyWindow
        let window = UIWindow(windowScene: scene)
        window.frame = CGRect(x: 0, y: 0, width: width, height: 240)
        window.rootViewController = controller
        window.makeKeyAndVisible()
        defer {
            let wasKey = window.isKeyWindow
            window.isHidden = true
            window.rootViewController = nil
            if wasKey { previousKey?.makeKey() }
        }

        let deadline = Date.now.addingTimeInterval(2.0)
        repeat {
            window.layoutIfNeeded()
            RunLoop.main.run(mode: .default, before: min(deadline, Date.now.addingTimeInterval(0.01)))
            if measuredSize.height > 0 && ids.allSatisfy({ collectedFrames[$0] != nil }) { break }
        } while Date.now < deadline
        return (collectedFrames, measuredSize)
    }

    @Test func tokensMatchCompactSlotMetadataScaleAndFullVerticalTapTarget() {
        #expect(Theme.MessageActionIcon.font == Theme.Font.caption)
        #expect(Theme.MessageActionIcon.scale == .small)
        #expect(Theme.MessageActionIcon.slotWidth == Theme.Size.iconL)
        #expect(Theme.MessageActionIcon.slotHeight == Theme.Size.iconL)
        #expect(Theme.MessageActionIcon.slotWidth < Theme.MessageActionIcon.tapTarget)
        #expect(Theme.MessageActionIcon.spacing == Theme.Space.flush)
        #expect(Theme.MessageActionIcon.edgeInset == Theme.Space.sm)
        #expect(Theme.MessageActionIcon.metadataSpacing == Theme.Space.s)
        #expect(Theme.MessageActionIcon.topSpacing == Theme.Space.xs)
        #expect(Theme.MessageActionIcon.tapTarget == Theme.Size.tapTarget)
        #expect(Theme.MessageActionIcon.tapTarget >= 44)
        #expect(
            Theme.MessageActionIcon.slotHeight
                + Theme.MessageActionIcon.hitTopOutset
                + Theme.MessageActionIcon.hitBottomOutset
                == Theme.MessageActionIcon.tapTarget
        )
        // Downward bias keeps a buffer below the message's last line so long-presses never hit the action bar.
        #expect(Theme.MessageActionIcon.hitTopOutset < Theme.MessageActionIcon.topSpacing)
        #expect(Theme.MessageActionIcon.hitBottomOutset > Theme.MessageActionIcon.hitTopOutset)
        #expect(Theme.Level.caption.size < Theme.Level.secondary.size)
        #expect(Theme.Level.caption.size < Theme.Level.body.size)
    }

    @Test(arguments: [
        Theme.Icon.copy,
        Theme.Icon.styled(Theme.Icon.copy, in: .lineGlyphs),
        "quote.opening",
        Theme.Icon.react,
        Theme.Icon.forwardMessage,
        Theme.Icon.edit,
        Theme.Icon.starredMessage,
        Theme.Icon.delete,
    ])
    func actionSymbolsRenderSmallerThanPreviousSecondaryMediumAcrossDynamicType(_ symbol: String) throws {
        let categories: [UIContentSizeCategory] = [.small, .large, .extraLarge, .extraExtraExtraLarge]
        for category in categories {
            let traits = UITraitCollection(preferredContentSizeCategory: category)
            let previous = UIImage.SymbolConfiguration(
                pointSize: UIFont.preferredFont(forTextStyle: .subheadline, compatibleWith: traits).pointSize,
                weight: .regular,
                scale: .medium
            )
            let refined = UIImage.SymbolConfiguration(
                pointSize: UIFont.preferredFont(forTextStyle: .footnote, compatibleWith: traits).pointSize,
                weight: .regular,
                scale: .small
            )
            let oldImage = try #require(UIImage(systemName: symbol, withConfiguration: previous))
            let newImage = try #require(UIImage(systemName: symbol, withConfiguration: refined))
            #expect(newImage.size.width < oldImage.size.width, "\(symbol) width should shrink at \(category.rawValue)")
            #expect(newImage.size.height < oldImage.size.height, "\(symbol) height should shrink at \(category.rawValue)")
            if category == .large {
                // At default Dynamic Type, visual glyphs stay clearly below body size and sit comfortably inside the compact slot.
                #expect(max(newImage.size.width, newImage.size.height) <= Theme.Level.body.size)
                #expect(max(newImage.size.width, newImage.size.height) < Theme.MessageActionIcon.slotWidth)
            }
        }
    }

    @Test func pinnedActionsAndReactionPickerShareCompactActionSlotTokens() throws {
        let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let menuSource = try String(contentsOf: apple.appending(path: "Persona/Views/Chat/MessageMenu.swift"), encoding: .utf8)
        let reactionSource = try String(contentsOf: apple.appending(path: "Persona/DesignSystem/MessageReactionViews.swift"), encoding: .utf8)

        let pinnedStart = try #require(menuSource.range(of: "struct MessagePinnedActions: View"))
        let pinnedEnd = try #require(menuSource.range(of: "struct MessageFooterFramesKey: PreferenceKey", range: pinnedStart.upperBound..<menuSource.endIndex))
        let pinnedBody = String(menuSource[pinnedStart.lowerBound..<pinnedEnd.lowerBound])
        #expect(pinnedBody.contains(".font(Theme.MessageActionIcon.font)"))
        #expect(pinnedBody.contains(".imageScale(Theme.MessageActionIcon.scale)"))
        #expect(pinnedBody.contains(".messageActionButtonLabel()"))
        #expect(pinnedBody.contains(".messageActionButtonLayoutCompensation()"))
        #expect(pinnedBody.contains("HStack(spacing: Theme.MessageActionIcon.spacing)"))
        #expect(pinnedBody.contains("ReplyUsageFooter(item: footerItem, inline: true"))
        #expect(!pinnedBody.contains(".tapTargetFrame(drawn: Theme.MessageActionIcon.tapTarget)"))
        #expect(!pinnedBody.contains(".font(Theme.Font.secondary)"))

        let pickerStart = try #require(reactionSource.range(of: "struct PinnedReactionPicker: View"))
        let pickerEnd = try #require(reactionSource.range(of: "#endif", range: pickerStart.upperBound..<reactionSource.endIndex))
        let pickerBody = String(reactionSource[pickerStart.lowerBound..<pickerEnd.lowerBound])
        #expect(pickerBody.contains(".font(Theme.MessageActionIcon.font)"))
        #expect(pickerBody.contains(".imageScale(Theme.MessageActionIcon.scale)"))
        #expect(pickerBody.contains(".foregroundStyle(.secondary)"))
        #expect(pickerBody.contains(".messageActionButtonLabel()"))
        #expect(pickerBody.contains(".messageActionButtonLayoutCompensation()"))
        #expect(!pickerBody.contains(".tapTargetFrame(drawn: Theme.MessageActionIcon.tapTarget)"))
        #expect(!pickerBody.contains(".font(Theme.Font.secondary)"))
    }

    @Test func replyUsageFooterResolveMatchesVisibilityRules() {
        let itemWithTime = sampleItem(id: "r#1", hasTimestamp: true)
        let itemWithoutTime = sampleItem(id: "r#2", hasTimestamp: false)
        let usage = ReplyUsageMap([
            itemWithTime.id: sampleUsageView(),
            itemWithoutTime.id: sampleUsageView(),
        ])

        let full = ReplyUsageFooter.resolve(
            item: itemWithTime,
            usage: usage,
            layout: .init(on: true, reading: false),
            answers: [],
            group: nil,
            memoScope: "",
            showsTranslate: true,
            showsUsage: true
        )
        #expect(full.hasUsageLine)
        #expect(full.hasInlineRow)
        #expect(full.hasAnyContent)

        let timeOnly = ReplyUsageFooter.resolve(
            item: itemWithTime,
            usage: usage,
            layout: .init(on: true, reading: false),
            answers: [],
            group: nil,
            memoScope: "",
            showsTranslate: true,
            showsUsage: false
        )
        #expect(timeOnly.hasUsageLine)
        #expect(timeOnly.hasInlineRow)

        let hiddenUsageNoTime = ReplyUsageFooter.resolve(
            item: itemWithoutTime,
            usage: usage,
            layout: .init(on: true, reading: false),
            answers: [],
            group: nil,
            memoScope: "",
            showsTranslate: true,
            showsUsage: false
        )
        #expect(!hiddenUsageNoTime.hasUsageLine)
        #expect(!hiddenUsageNoTime.hasInlineRow)
        #expect(!hiddenUsageNoTime.hasAnyContent)

        let noUsage = ReplyUsageFooter.resolve(
            item: itemWithTime,
            usage: ReplyUsageMap(),
            layout: .init(on: true, reading: false),
            answers: [],
            group: nil,
            memoScope: "",
            showsTranslate: true,
            showsUsage: true
        )
        #expect(!noUsage.hasUsageLine)
        #expect(!noUsage.hasInlineRow)
        #expect(!noUsage.hasAnyContent)
    }

    @Test func compactPinnedActionsMergeInlineLeftOfTimestampAndWrapOnNarrowWidths() throws {
        let menu = MessageMenu()
        menu.quote = { _, _, _, _ in }
        let placement = pinnedProjection([.copy, .quote])
        let copyID = "message-shortcut-" + MessageFooterPlacement.copy.rawValue
        let quoteID = "message-shortcut-" + MessageFooterPlacement.quote.rawValue
        let item = sampleItem(id: "assistant#1", role: "assistant", text: "Completed reply.", hasTimestamp: true)
        let bar = MessageBarInfo(id: item.id, text: item.text ?? "", isUser: false, date: item.ts, pending: false, starItem: item)
        let usage = ReplyUsageMap([item.id: sampleUsageView("Approx. $0.17")])

        // 1. Standard width: [Copy][Quote] sit tightly to the left of timestamp + cost on ONE compact row.
        let standard = try hostAndMeasure(
            MessagePinnedActions(bar: bar, menu: menu, placement: placement, footerItem: item, probeSpace: Self.probeSpace)
                .environment(\.replyUsage, usage),
            width: 360,
            ids: [copyID, quoteID, "chat.reply-usage"]
        )
        let copyFrame = try #require(standard.frames[copyID])
        let quoteFrame = try #require(standard.frames[quoteID])
        let usageFrame = try #require(standard.frames["chat.reply-usage"])

        let centerSpacing = quoteFrame.midX - copyFrame.midX
        #expect(quoteFrame.minX >= copyFrame.maxX - 0.5, "copy and quote buttons must not overlap horizontally")
        #expect(centerSpacing <= Theme.MessageActionIcon.slotWidth + 2, "expected compact center spacing ~26 pt, got \(centerSpacing)")
        #expect(centerSpacing < Theme.Size.tapTarget - 12, "center spacing must be significantly tighter than 44 pt")
        #expect(copyFrame.height >= Theme.Size.tapTarget - 0.5, "copy preserves 44 pt vertical touch area (got \(copyFrame.height))")
        #expect(quoteFrame.height >= Theme.Size.tapTarget - 0.5, "quote preserves 44 pt vertical touch area (got \(quoteFrame.height))")
        #expect(usageFrame.minX >= quoteFrame.maxX, "pinned actions sit to the left of timestamp/cost")
        #expect(standard.measuredSize.height <= Theme.MessageActionIcon.slotHeight + Theme.MessageActionIcon.topSpacing + 6,
                "merged single-line footer must stay compact (got \(standard.measuredSize.height))")
        let iconVisualMidY = copyFrame.minY + Theme.MessageActionIcon.hitTopOutset + Theme.MessageActionIcon.slotHeight / 2
        #expect(abs(usageFrame.midY - iconVisualMidY) <= 8,
                "timestamp/cost should align vertically with the compact icon row")

        // 2. Narrow width + long metadata: falls back cleanly onto two non-overlapping lines without horizontal overflow.
        let longUsage = ReplyUsageMap([item.id: sampleUsageView("Approx. $12.34 · 48.2k tokens")])
        let narrow = try hostAndMeasure(
            MessagePinnedActions(bar: bar, menu: menu, placement: placement, footerItem: item, probeSpace: Self.probeSpace)
                .environment(\.replyUsage, longUsage),
            width: 170,
            ids: [copyID, "chat.reply-usage"]
        )
        let narrowCopy = try #require(narrow.frames[copyID])
        let narrowUsage = try #require(narrow.frames["chat.reply-usage"])
        #expect(narrowUsage.minY >= narrowCopy.minY + Theme.MessageActionIcon.slotHeight - 1,
                "long metadata on narrow width should wrap cleanly below the action strip")
        #expect(narrowUsage.maxX <= 171, "wrapped metadata must stay within the narrow container width")
        #expect(narrow.measuredSize.height > standard.measuredSize.height + 10)
    }

    @Test func compactPinnedActionsWithoutTimestampStayTightForAssistantAndUserMessages() throws {
        let menu = MessageMenu()
        menu.quote = { _, _, _, _ in }
        let placement = pinnedProjection([.copy, .quote])
        let copyID = "message-shortcut-" + MessageFooterPlacement.copy.rawValue
        let quoteID = "message-shortcut-" + MessageFooterPlacement.quote.rawValue

        // Assistant message without timestamp/usage (e.g., intermediate message).
        let assistantBar = MessageBarInfo(id: "assistant#mid", text: "Intermediate update", isUser: false, date: nil, pending: false)
        let assistant = try hostAndMeasure(
            MessagePinnedActions(bar: assistantBar, menu: menu, placement: placement, footerItem: nil, probeSpace: Self.probeSpace),
            width: 360,
            ids: [copyID, quoteID]
        )
        let aCopy = try #require(assistant.frames[copyID])
        let aQuote = try #require(assistant.frames[quoteID])
        #expect(aQuote.minX >= aCopy.maxX - 0.5)
        #expect(aQuote.midX - aCopy.midX <= Theme.MessageActionIcon.slotWidth + 2)
        #expect(aCopy.minX <= 2, "assistant leading icon aligns optically flush with the leading edge")
        #expect(assistant.measuredSize.height <= Theme.MessageActionIcon.slotHeight + Theme.MessageActionIcon.topSpacing + 6)

        // User message bubble (trailing-aligned, no timestamp footer).
        let userBar = MessageBarInfo(id: "user#1", text: "Hello", isUser: true, date: nil, pending: false)
        let user = try hostAndMeasure(
            MessagePinnedActions(bar: userBar, menu: menu, placement: placement, footerItem: nil, probeSpace: Self.probeSpace),
            width: 360,
            ids: [copyID, quoteID]
        )
        let uCopy = try #require(user.frames[copyID])
        let uQuote = try #require(user.frames[quoteID])
        #expect(uQuote.minX >= uCopy.maxX - 0.5)
        #expect(uQuote.midX - uCopy.midX <= Theme.MessageActionIcon.slotWidth + 2)
        #expect(uQuote.maxX >= 358, "user trailing icon aligns optically flush with the trailing bubble edge")
        #expect(user.measuredSize.height <= Theme.MessageActionIcon.slotHeight + Theme.MessageActionIcon.topSpacing + 6)
    }

    @Test func pinnedCopyAndQuoteActionsPreserveToastFeedbackAndQuoteCallback() throws {
        let board = UIPasteboard.withUniqueName()
        defer { UIPasteboard.remove(withName: board.name) }
        let menu = MessageMenu()
        defer { menu.clearCopyToast() }

        var quoted: (text: String, id: String, isUser: Bool)?
        menu.quote = { text, id, isUser, _ in quoted = (text, id, isUser) }

        let placement = pinnedProjection([.copy, .quote])
        let bar = MessageBarInfo(id: "assistant#copy", text: "Reply text to copy", isUser: false, date: nil, pending: false)
        let actions = MessageActionBar.actions(for: bar, menu: menu, placement: placement, pinned: true, pasteboard: board)
        #expect(actions.map(\.placement) == [.copy, .quote])

        let copy = try #require(actions.first { $0.placement == .copy })
        copy.perform()
        #expect(board.string == "Reply text to copy")
        #expect(menu.copyToast?.style == .success)

        let quote = try #require(actions.first { $0.placement == .quote })
        quote.perform()
        #expect(quoted?.text == "Reply text to copy")
        #expect(quoted?.id == "assistant#copy")
        #expect(quoted?.isUser == false)
    }
}
