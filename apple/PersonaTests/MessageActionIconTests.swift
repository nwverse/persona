import Foundation
import SwiftUI
import Testing
import UIKit
@testable import Persona

/// Inline pinned message action icons below chat bubbles (`Theme.MessageActionIcon`, #53047):
/// visually restrained relative to body copy while preserving a full 44 pt touch target across styles and postures.
@MainActor
struct MessageActionIconTests {
    @Test func tokensMatchRestrainedMetadataScaleAndFullTapTarget() {
        #expect(Theme.MessageActionIcon.font == Theme.Font.caption)
        #expect(Theme.MessageActionIcon.scale == .small)
        #expect(Theme.MessageActionIcon.tapTarget == Theme.Size.tapTarget)
        #expect(Theme.MessageActionIcon.tapTarget >= 44)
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
                // At default Dynamic Type, visual glyphs stay clearly below 17 pt body size and inside the 44 pt tap target.
                #expect(max(newImage.size.width, newImage.size.height) <= Theme.Level.body.size)
                #expect(max(newImage.size.width, newImage.size.height) < Theme.MessageActionIcon.tapTarget / 2)
            }
        }
    }

    @Test func pinnedActionsAndReactionPickerShareMessageActionIconTokens() throws {
        let apple = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
        let menuSource = try String(contentsOf: apple.appending(path: "Persona/Views/Chat/MessageMenu.swift"), encoding: .utf8)
        let reactionSource = try String(contentsOf: apple.appending(path: "Persona/DesignSystem/MessageReactionViews.swift"), encoding: .utf8)

        let pinnedStart = try #require(menuSource.range(of: "private struct MessagePinnedActions: View"))
        let pinnedEnd = try #require(menuSource.range(of: "#endif", range: pinnedStart.upperBound..<menuSource.endIndex))
        let pinnedBody = String(menuSource[pinnedStart.lowerBound..<pinnedEnd.lowerBound])
        #expect(pinnedBody.contains(".font(Theme.MessageActionIcon.font)"))
        #expect(pinnedBody.contains(".imageScale(Theme.MessageActionIcon.scale)"))
        #expect(pinnedBody.contains(".tapTargetFrame(drawn: Theme.MessageActionIcon.tapTarget)"))
        #expect(pinnedBody.contains(".contentShape(.rect)"))
        #expect(!pinnedBody.contains(".font(Theme.Font.secondary)"))

        let pickerStart = try #require(reactionSource.range(of: "struct PinnedReactionPicker: View"))
        let pickerEnd = try #require(reactionSource.range(of: "#endif", range: pickerStart.upperBound..<reactionSource.endIndex))
        let pickerBody = String(reactionSource[pickerStart.lowerBound..<pickerEnd.lowerBound])
        #expect(pickerBody.contains(".font(Theme.MessageActionIcon.font)"))
        #expect(pickerBody.contains(".imageScale(Theme.MessageActionIcon.scale)"))
        #expect(pickerBody.contains(".foregroundStyle(.secondary)"))
        #expect(pickerBody.contains(".tapTargetFrame(drawn: Theme.MessageActionIcon.tapTarget)"))
        #expect(pickerBody.contains(".contentShape(.rect)"))
        #expect(!pickerBody.contains(".font(Theme.Font.secondary)"))
    }
}
