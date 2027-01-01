import MarkdownUI
import PersonaKit
import SwiftUI
#if canImport(UIKit)
import UIKit
#endif

// MARK: - A file's icon before its name, in the words of a message

// A linked file reads as its name, with its icon (`FileGlyph`) before it. The words hold the icon's place themselves: a space
// that starts the link (`PathMarkdown.mark`). A text renderer draws the icon there as it draws the text, so nothing loads and
// no line moves. The space being characters like any other, a tap on the icon is the link's, and what maps a touch to a
// character (a link's long press, word lookup) still counts right.

/// An icon in the words: its symbol in the style's icon language, and its color (the link's for a kind without one).
nonisolated struct InlineFileIcon: Equatable, Sendable {
    var symbol: String
    var image: Image
    var color: Color

    @MainActor init(_ path: String, folder: Bool, link: Color) {
        let glyph = FileGlyph(path)
        symbol = folder ? Theme.Icon.folder : glyph.symbol
        image = Theme.Icon.image(symbol)
        color = folder ? link : glyph.tint ?? link
    }
}

@MainActor enum InlineFileIcons {
    /// The icons of a block, by where their places start in its words as drawn. `folders`: the paths that are folders, whose
    /// names do not say so.
    static func icons(in words: DrawnWords, folders: Set<String>, link: Color = Theme.accent) -> [Int: InlineFileIcon] {
        guard words.text.contains(PathMarkdown.mark) else { return [:] }
        let text = words.text as NSString, mark = PathMarkdown.mark.utf16.count
        var out: [Int: InlineFileIcon] = [:]
        for l in words.links where l.range.length > mark && text.substring(with: NSRange(location: l.range.location, length: mark)) == PathMarkdown.mark {
            guard let path = PathLinkURL.parse(l.url)?.path ?? PathLinkURL.local(l.url)?.path else { continue }
            out[l.range.location] = InlineFileIcon(path, folder: folders.contains(path), link: link)
        }
        return out
    }
}

/// Draws lines of text with the icons of the files they name, inline person pills (avatar + rounded capsule),
/// and their inline formulas on the baseline when they have any (`InlineFormulaBaselines`).
nonisolated struct InlineFileIconRenderer: TextRenderer {
    /// By where their places start in `words`.
    var icons: [Int: InlineFileIcon]
    /// Matched inline person pill runs in `words` (avatar + rounded capsule).
    var personPills: [InlinePersonPillRun] = []
    var words: DrawnWords
    var formulas: Bool
    var formulaPoints: CGFloat = 0

    #if DEBUG
    /// Tests: told of each icon drawn, by where its place starts.
    nonisolated(unsafe) static var drew: ((Int) -> Void)?
    /// Tests: told of each person pill drawn, by where its place starts.
    nonisolated(unsafe) static var drewPersonPill: ((Int) -> Void)?
    #endif

    var displayPadding: EdgeInsets {
        var insets = formulas ? InlineFormulaBaselines(points: formulaPoints).displayPadding : EdgeInsets()
        if !personPills.isEmpty {
            let pad = Theme.PeopleLookup.pillVerticalPad + Theme.PeopleLookup.pillBorderWidth
            insets.top = max(insets.top, pad)
            insets.bottom = max(insets.bottom, pad)
            insets.leading = max(insets.leading, Theme.PeopleLookup.pillHorizontalPad)
            insets.trailing = max(insets.trailing, Theme.PeopleLookup.pillHorizontalPad)
        }
        return insets
    }

    func draw(layout: Text.Layout, in context: inout GraphicsContext) {
        // 1. Paint subtle light-gray rounded capsule backgrounds behind inline person pills before text runs.
        var pillAvatars: [(rect: CGRect, pill: InlinePersonPill, start: Int)] = []
        if !personPills.isEmpty {
            var pillPlaces = DrawnPlaces(words)
            for line in layout {
                pillPlaces.next(line)
                for pillRun in personPills {
                    var segRect = CGRect.null
                    var avatarRect = CGRect.null
                    let markEnd = pillRun.range.location + PersonRefs.pillMark.utf16.count
                    for run in line {
                        for glyph in run {
                            guard let idx = pillPlaces.place(of: glyph),
                                  NSLocationInRange(idx, pillRun.range) else { continue }
                            let rect = glyph.typographicBounds.rect
                            segRect = segRect.union(rect)
                            if idx < markEnd {
                                avatarRect = avatarRect.union(rect)
                            }
                        }
                    }
                    if !segRect.isNull {
                        let bg = segRect.insetBy(
                            dx: -Theme.PeopleLookup.pillHorizontalPad,
                            dy: -Theme.PeopleLookup.pillVerticalPad
                        )
                        let radius = bg.height * Theme.PeopleLookup.pillCornerRatio
                        let capsule = Path(roundedRect: bg, cornerRadius: radius, style: .continuous)
                        context.fill(capsule, with: .color(pillRun.pill.pillFill))
                        context.stroke(capsule, with: .color(pillRun.pill.pillStroke), lineWidth: Theme.PeopleLookup.pillBorderWidth)
                        if !avatarRect.isNull {
                            pillAvatars.append((avatarRect, pillRun.pill, pillRun.range.location))
                        }
                    }
                }
            }
        }

        // 2. Draw text runs (with formula baselines when enabled).
        if formulas { InlineFormulaBaselines(points: formulaPoints).draw(layout: layout, in: &context) } else { for line in layout { context.draw(line) } }

        // 3. Draw circular avatars (loaded Hub /api/v1/avatars photo or monogram disc fallback) inside pill leading slots.
        for item in pillAvatars {
            #if DEBUG
            Self.drewPersonPill?(item.start)
            #endif
            let maxSide = max(0, item.rect.width - Theme.PeopleLookup.pillAvatarGap)
            let side = min(max(maxSide, item.rect.height * 0.85), max(item.rect.height, Theme.PeopleLookup.pillAvatarSize))
            let circleRect = CGRect(
                x: item.rect.minX,
                y: item.rect.midY - side / 2,
                width: side,
                height: side
            )
            let circle = Path(ellipseIn: circleRect)
            if let uiImage = item.pill.avatarImage {
                context.drawLayer { layer in
                    layer.clip(to: circle)
                    let resolved = layer.resolve(Image(uiImage: uiImage))
                    layer.draw(resolved, in: circleRect)
                }
                context.stroke(circle, with: .color(Color.primary.opacity(0.08)), lineWidth: Theme.PeopleLookup.pillBorderWidth)
            } else {
                context.fill(circle, with: .color(item.pill.avatarFill))
                let glyph = Text(verbatim: item.pill.initial)
                    .font(.system(size: side * Theme.PeopleLookup.pillMonogramScale, weight: .semibold)) // type-scale: glyph sized to inline avatar disc
                    .foregroundStyle(item.pill.avatarInk ?? .primary)
                let resolved = context.resolve(glyph)
                context.draw(resolved, at: CGPoint(x: circleRect.midX, y: circleRect.midY), anchor: .center)
            }
        }

        // 4. Draw inline file icons.
        guard !icons.isEmpty else { return }
        var places = DrawnPlaces(words)
        for line in layout {
            places.next(line)
            for run in line {
                // The place starts its link, and a link's words are runs of their own; after right-to-left words the place itself
                // runs that way.
                let mark = PathMarkdown.mark.count
                guard let at = run.prefix(mark).compactMap({ places.place(of: $0) }).min(), let icon = icons[at] else { continue }
                #if DEBUG
                Self.drew?(at)
                #endif
                let place = run.prefix(mark).map(\.typographicBounds.rect).reduce(CGRect.null) { $0.union($1) }
                var symbol = context.resolve(icon.image)
                symbol.shading = .color(icon.color)
                let side = place.width * Self.side
                let scale = min(side / symbol.size.width, side / symbol.size.height)
                let size = CGSize(width: symbol.size.width * scale, height: symbol.size.height * scale)
                context.draw(symbol, in: CGRect(x: place.minX + (side - size.width) / 2, y: place.midY - size.height / 2, width: size.width, height: size.height))
            }
        }
    }

    /// The square an icon is drawn in, of its place's width: about the text's size, the rest the gap before the name.
    private static let side: CGFloat = 0.8
}

extension EnvironmentValues {
    /// The paths of a whole answer drawn in pieces, for the names of the files in each (`LinkedMarkdown.names`).
    @Entry var answerFiles: [String] = []
    /// Set where a message's words link a file (`LinkedMarkdown`): the linked paths that are folders. Its blocks are drawn by
    /// `InlineFileIconRenderer`; nil everywhere else, as `drawsFormulas` is off and for the same cost.
    @Entry var fileIconFolders: Set<String>? = nil
}
