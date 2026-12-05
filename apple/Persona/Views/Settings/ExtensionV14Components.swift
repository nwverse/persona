import PersonaWire
import SwiftUI

// Native SwiftUI renderers for UI v14 declarative primitives:
// `cell_strip`, `matrix_grid`, `diagram` (Canvas/Path allowlist), `formula`, and `control_bar` (`pills` and `slider`).
// All visuals use Theme.* tokens and render cleanly in both live interactive mode and static `extensionPicture` exports.

// MARK: - Shared Color Resolution

private enum V14Color {
    static func fill(tone: String?, color: String?, active: Bool) -> Color {
        if let c = ExtensionUIStyle.color(color) {
            return c.opacity(active ? 0.22 : 0.12)
        }
        if let t = tone, t != "neutral" {
            return ExtensionUIStyle.tone(t).opacity(active ? 0.22 : 0.12)
        }
        return active ? Theme.accentTint : Theme.Fill.well
    }

    static func accent(tone: String?, color: String?) -> Color {
        if let c = ExtensionUIStyle.color(color) { return c }
        if let t = tone, t != "neutral" { return ExtensionUIStyle.tone(t) }
        return Theme.accent
    }

    static func stroke(tone: String?, color: String?, active: Bool) -> Color {
        if active {
            return accent(tone: tone, color: color).opacity(0.65)
        }
        return Color.primary.opacity(0.08)
    }
}

// MARK: - 1. cell_strip

struct ExtensionCellStripView: View {
    var component: ExtensionCellStripComponent
    @Environment(\.extensionV14Runtime) private var runtime
    @Environment(\.extensionItemLocation) private var location
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    private var titleText: String? {
        runtime?.boundOptionalString(literal: component.title, componentKey: component.key, location: location, field: "title")
            ?? component.title
    }

    private var captionText: String? {
        runtime?.boundOptionalString(literal: component.caption, componentKey: component.key, location: location, field: "caption")
            ?? component.caption
    }

    var body: some View {
        let cells = Array(component.cells.prefix(64))
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let title = titleText, !title.isEmpty {
                Text(title).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
            }
            if !cells.isEmpty {
                proportionalBar(cells)
                legendRows(cells)
            }
            if let caption = captionText, !caption.isEmpty {
                Text(caption).font(Theme.Font.label).foregroundStyle(.secondary)
            }
        }
        .padding(.vertical, Theme.Space.xs)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("plugin-ui-cell-strip")
    }

    private func resolvedRatio(_ cell: ExtensionCellItem) -> Double {
        let raw = runtime?.number(cell.widthRatio) ?? ExtensionV14Expr.evalNumber(cell.widthRatio, model: [:])
        if let raw, raw.isFinite, raw > 0 { return raw }
        return 1.0
    }

    @ViewBuilder
    private func proportionalBar(_ cells: [ExtensionCellItem]) -> some View {
        let ratios = cells.map(resolvedRatio)
        let total = max(ratios.reduce(0, +), 0.0001)
        GeometryReader { geo in
            let gap = Theme.Space.xxs
            let usableWidth = max(0, geo.size.width - gap * CGFloat(max(0, cells.count - 1)))
            HStack(spacing: gap) {
                ForEach(Array(cells.enumerated()), id: \.offset) { idx, cell in
                    let fraction = ratios[idx] / total
                    let segWidth = max(Theme.Space.sm, usableWidth * CGFloat(fraction))
                    let tone = runtime?.tone(cell.tone) ?? ExtensionV14Expr.evalTone(cell.tone, model: [:])
                    let color = runtime?.color(cell.color) ?? ExtensionV14Expr.evalColor(cell.color, model: [:])
                    let active = runtime?.bool(cell.active, fallback: true) ?? ExtensionV14Expr.evalBool(cell.active, model: [:], fallback: true)
                    let valueText = runtime?.optionalString(cell.value) ?? ExtensionV14Expr.evalOptionalString(cell.value, model: [:])
                    RoundedRectangle(cornerRadius: Theme.Radius.badge, style: .continuous)
                        .fill(V14Color.accent(tone: tone, color: color).opacity(active ? 0.88 : 0.35))
                        .overlay {
                            if segWidth > Theme.Size.box50, let valueText, !valueText.isEmpty {
                                Text(valueText)
                                    .font(Theme.Font.labelStrong.monospacedDigit())
                                    .foregroundStyle(Theme.onSolid)
                                    .lineLimit(1)
                                    .minimumScaleFactor(0.7)
                                    .padding(.horizontal, Theme.Space.xs)
                            }
                        }
                        .frame(width: segWidth)
                }
            }
            .animation(reduceMotion ? nil : Theme.Motion.layout, value: ratios)
        }
        .frame(height: Theme.Size.wellS)
    }

    private func legendRows(_ cells: [ExtensionCellItem]) -> some View {
        FlowLayoutRow(spacing: Theme.Space.m) {
            ForEach(Array(cells.enumerated()), id: \.offset) { _, cell in
                let label = runtime?.string(cell.label) ?? ExtensionV14Expr.evalString(cell.label, model: [:])
                let value = runtime?.optionalString(cell.value) ?? ExtensionV14Expr.evalOptionalString(cell.value, model: [:])
                let tone = runtime?.tone(cell.tone) ?? ExtensionV14Expr.evalTone(cell.tone, model: [:])
                let color = runtime?.color(cell.color) ?? ExtensionV14Expr.evalColor(cell.color, model: [:])
                let active = runtime?.bool(cell.active, fallback: true) ?? ExtensionV14Expr.evalBool(cell.active, model: [:], fallback: true)
                HStack(spacing: Theme.Space.xs) {
                    Circle()
                        .fill(V14Color.accent(tone: tone, color: color).opacity(active ? 1.0 : 0.4))
                        .scaledFrame(width: Theme.Size.dot, height: Theme.Size.dot)
                    Text(label).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1)
                    if let value, !value.isEmpty {
                        Text(value).font(Theme.Font.labelStrong.monospacedDigit()).lineLimit(1)
                    }
                }
                .accessibilityElement(children: .combine)
            }
        }
    }
}

// MARK: - 2. matrix_grid

struct ExtensionMatrixGridView: View {
    var component: ExtensionMatrixGridComponent
    @Environment(\.extensionV14Runtime) private var runtime
    @Environment(\.extensionItemLocation) private var location
    @Environment(\.extensionPicture) private var picture

    private var titleText: String? {
        runtime?.boundOptionalString(literal: component.title, componentKey: component.key, location: location, field: "title")
            ?? component.title
    }

    var body: some View {
        let cols = max(1, min(component.columns, 16))
        let cells = Array(component.cells.prefix(256))
        let rows = Int(ceil(Double(cells.count) / Double(cols)))
        let hasRowLabels = !(component.rowLabels ?? []).isEmpty

        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let title = titleText, !title.isEmpty {
                Text(title).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
            }
            if !cells.isEmpty {
                let gridContent = matrixContent(cols: cols, rows: rows, cells: cells, hasRowLabels: hasRowLabels)
                if picture || cols <= 6 {
                    gridContent
                } else {
                    ScrollView(.horizontal) { gridContent }
                }
            }
        }
        .padding(.vertical, Theme.Space.xs)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("plugin-ui-matrix-grid")
    }

    private func matrixContent(cols: Int, rows: Int, cells: [ExtensionCellItem], hasRowLabels: Bool) -> some View {
        Grid(alignment: .center, horizontalSpacing: Theme.Space.xs, verticalSpacing: Theme.Space.xs) {
            if let colLabels = component.colLabels, !colLabels.isEmpty {
                GridRow {
                    if hasRowLabels {
                        Color.clear.frame(width: Theme.Space.xs, height: Theme.Space.xs)
                    }
                    ForEach(0..<cols, id: \.self) { c in
                        let text = c < colLabels.count
                            ? (runtime?.string(colLabels[c]) ?? ExtensionV14Expr.evalString(colLabels[c], model: [:]))
                            : ""
                        Text(text)
                            .font(Theme.Font.labelStrong.monospacedDigit())
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                            .minimumScaleFactor(0.75)
                    }
                }
            }
            ForEach(0..<rows, id: \.self) { r in
                GridRow {
                    if hasRowLabels {
                        let rLabels = component.rowLabels ?? []
                        let label = r < rLabels.count
                            ? (runtime?.string(rLabels[r]) ?? ExtensionV14Expr.evalString(rLabels[r], model: [:]))
                            : ""
                        Text(label)
                            .font(Theme.Font.labelStrong.monospacedDigit())
                            .foregroundStyle(.secondary)
                            .lineLimit(1)
                            .gridColumnAlignment(.trailing)
                    }
                    ForEach(0..<cols, id: \.self) { c in
                        let idx = r * cols + c
                        if idx < cells.count {
                            matrixCell(cells[idx])
                        } else {
                            Color.clear
                        }
                    }
                }
            }
        }
    }

    private func matrixCell(_ cell: ExtensionCellItem) -> some View {
        let label = runtime?.string(cell.label) ?? ExtensionV14Expr.evalString(cell.label, model: [:])
        let value = runtime?.optionalString(cell.value) ?? ExtensionV14Expr.evalOptionalString(cell.value, model: [:])
        let tone = runtime?.tone(cell.tone) ?? ExtensionV14Expr.evalTone(cell.tone, model: [:])
        let color = runtime?.color(cell.color) ?? ExtensionV14Expr.evalColor(cell.color, model: [:])
        let active = runtime?.bool(cell.active, fallback: false) ?? ExtensionV14Expr.evalBool(cell.active, model: [:], fallback: false)

        return VStack(spacing: Theme.Space.xxs) {
            Text(label)
                .font(Theme.Font.labelStrong.monospacedDigit())
                .foregroundStyle(active ? V14Color.accent(tone: tone, color: color) : Color.primary)
                .lineLimit(1)
                .minimumScaleFactor(0.7)
            if let value, !value.isEmpty {
                Text(value)
                    .font(Theme.Font.label.monospacedDigit())
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .minimumScaleFactor(0.7)
            }
        }
        .padding(.horizontal, Theme.Space.sm)
        .padding(.vertical, Theme.Space.xs)
        .frame(maxWidth: .infinity)
        .background(V14Color.fill(tone: tone, color: color, active: active), in: .rect(cornerRadius: Theme.Radius.badge, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: Theme.Radius.badge, style: .continuous)
                .strokeBorder(V14Color.stroke(tone: tone, color: color, active: active), lineWidth: Theme.Size.rule)
        )
        .accessibilityElement(children: .combine)
    }
}

// MARK: - 3. diagram (SwiftUI Canvas / Path allowlist)

struct ExtensionDiagramView: View {
    var component: ExtensionDiagramComponent
    @Environment(\.extensionV14Runtime) private var runtime

    private var viewBox: CGRect {
        let vb = component.viewBox
        guard vb.count == 4, vb.allSatisfy(\.isFinite), vb[2] > 0, vb[3] > 0 else {
            return CGRect(x: 0, y: 0, width: 320, height: 120)
        }
        return CGRect(x: vb[0], y: vb[1], width: vb[2], height: vb[3])
    }

    private var aspectRatio: CGFloat {
        switch component.aspect {
        case "square": return 1.0
        case "portrait": return 0.75
        case "wide": return max(1.6, viewBox.width / max(1, viewBox.height))
        default: return max(0.5, min(6.0, viewBox.width / max(1, viewBox.height)))
        }
    }

    var body: some View {
        let model = runtime?.model ?? [:]
        let vb = viewBox
        Canvas { ctx, size in
            guard size.width > 0, size.height > 0, vb.width > 0, vb.height > 0 else { return }
            let scaleX = size.width / vb.width
            let scaleY = size.height / vb.height
            let uniformScale = min(scaleX, scaleY)
            let offsetX = (size.width - vb.width * uniformScale) / 2 - vb.minX * uniformScale
            let offsetY = (size.height - vb.height * uniformScale) / 2 - vb.minY * uniformScale

            for node in component.nodes.prefix(128) {
                drawNode(
                    node,
                    in: &ctx,
                    model: model,
                    scale: uniformScale,
                    origin: CGPoint(x: offsetX, y: offsetY),
                    parentOpacity: 1.0,
                    depth: 1
                )
            }
        }
        .aspectRatio(aspectRatio, contentMode: .fit)
        .frame(maxWidth: .infinity)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(component.alt)
        .accessibilityIdentifier("plugin-ui-diagram")
    }

    private func evalNum(_ node: JSONValue?, model: [String: JSONValue], default fallback: Double = 0) -> Double {
        ExtensionV14Expr.evalNumber(node, model: model, fallback: fallback) ?? fallback
    }

    private func resolveColor(tone: JSONValue?, color: JSONValue?, model: [String: JSONValue]) -> Color? {
        if let c = ExtensionV14Expr.evalColor(color, model: model), let resolved = ExtensionUIStyle.color(c) {
            return resolved
        }
        if let t = ExtensionV14Expr.evalTone(tone, model: model) {
            return t == "neutral" ? Color.secondary : ExtensionUIStyle.tone(t)
        }
        return nil
    }

    private func drawNode(
        _ node: ExtensionDiagramNode,
        in ctx: inout GraphicsContext,
        model: [String: JSONValue],
        scale: CGFloat,
        origin: CGPoint,
        parentOpacity: Double,
        depth: Int
    ) {
        guard depth <= 16 else { return }
        let localOpacity = max(0, min(1, evalNum(node.opacity, model: model, default: 1.0)))
        let opacity = parentOpacity * localOpacity
        guard opacity > 0 else { return }

        let fillColor = resolveColor(tone: node.fillTone, color: node.fillColor, model: model)
        let strokeColor = resolveColor(tone: node.strokeTone, color: node.strokeColor, model: model)
        let strokeWidth = max(0.5, CGFloat(evalNum(node.strokeWidth, model: model, default: 1.5)) * scale)

        func pt(_ x: Double, _ y: Double) -> CGPoint {
            CGPoint(x: origin.x + CGFloat(x) * scale, y: origin.y + CGFloat(y) * scale)
        }

        switch node.kind {
        case ExtensionDiagramNodeKind.rect:
            let x = evalNum(node.x, model: model)
            let y = evalNum(node.y, model: model)
            let w = max(0, evalNum(node.w, model: model))
            let h = max(0, evalNum(node.h, model: model))
            let rx = max(0, evalNum(node.rx, model: model))
            let p0 = pt(x, y)
            let rect = CGRect(x: p0.x, y: p0.y, width: CGFloat(w) * scale, height: CGFloat(h) * scale)
            let corner = CGFloat(rx) * scale
            let path = corner > 0
                ? Path(roundedRect: rect, cornerRadius: min(corner, min(rect.width, rect.height) / 2))
                : Path(rect)
            if let fillColor { ctx.fill(path, with: .color(fillColor.opacity(opacity))) }
            if let strokeColor { ctx.stroke(path, with: .color(strokeColor.opacity(opacity)), lineWidth: strokeWidth) }

        case ExtensionDiagramNodeKind.circle:
            let cx = evalNum(node.x, model: model)
            let cy = evalNum(node.y, model: model)
            let r = max(0, evalNum(node.r, model: model))
            let center = pt(cx, cy)
            let radius = CGFloat(r) * scale
            let rect = CGRect(x: center.x - radius, y: center.y - radius, width: radius * 2, height: radius * 2)
            let path = Path(ellipseIn: rect)
            if let fillColor { ctx.fill(path, with: .color(fillColor.opacity(opacity))) }
            if let strokeColor { ctx.stroke(path, with: .color(strokeColor.opacity(opacity)), lineWidth: strokeWidth) }

        case ExtensionDiagramNodeKind.line:
            let p1 = pt(evalNum(node.x, model: model), evalNum(node.y, model: model))
            let p2 = pt(evalNum(node.x2, model: model), evalNum(node.y2, model: model))
            var path = Path()
            path.move(to: p1)
            path.addLine(to: p2)
            let stroke = strokeColor ?? fillColor ?? Color.secondary
            ctx.stroke(path, with: .color(stroke.opacity(opacity)), style: StrokeStyle(lineWidth: strokeWidth, lineCap: .round))

        case ExtensionDiagramNodeKind.path:
            if let d = node.d, !d.isEmpty, d.count <= 4096 {
                let rawPath = SVGPathParser.parse(d)
                let transform = CGAffineTransform(translationX: origin.x, y: origin.y).scaledBy(x: scale, y: scale)
                let transformed = rawPath.applying(transform)
                if let fillColor { ctx.fill(transformed, with: .color(fillColor.opacity(opacity))) }
                if let strokeColor {
                    ctx.stroke(transformed, with: .color(strokeColor.opacity(opacity)), style: StrokeStyle(lineWidth: strokeWidth, lineCap: .round, lineJoin: .round))
                }
            }

        case ExtensionDiagramNodeKind.text:
            let textStr = ExtensionV14Expr.evalString(node.text, model: model)
            guard !textStr.isEmpty else { return }
            let pos = pt(evalNum(node.x, model: model), evalNum(node.y, model: model))
            let ink = fillColor ?? strokeColor ?? Color.primary
            let anchor: UnitPoint = switch node.textAnchor {
            case ExtensionDiagramTextAnchor.middle: .center
            case ExtensionDiagramTextAnchor.end: .trailing
            default: .leading
            }
            let resolved = ctx.resolve(Text(textStr).font(Theme.Font.labelStrong).foregroundStyle(ink.opacity(opacity)))
            ctx.draw(resolved, at: pos, anchor: anchor)

        case ExtensionDiagramNodeKind.group:
            let dx = CGFloat(evalNum(node.x, model: model)) * scale
            let dy = CGFloat(evalNum(node.y, model: model)) * scale
            let childOrigin = CGPoint(x: origin.x + dx, y: origin.y + dy)
            for child in (node.children ?? []).prefix(64) {
                drawNode(child, in: &ctx, model: model, scale: scale, origin: childOrigin, parentOpacity: opacity, depth: depth + 1)
            }

        default:
            break
        }
    }
}

/// Pure Swift allowlisted SVG path `d` parser (`M/m/L/l/H/h/V/v/C/c/Q/q/Z/z`) with bounded token count.
nonisolated enum SVGPathParser {
    static func parse(_ d: String) -> Path {
        var path = Path()
        let tokens = tokenize(d)
        var i = 0
        var cmd: Character = "M"
        var current = CGPoint.zero
        var start = CGPoint.zero

        func nextNum() -> CGFloat? {
            guard i < tokens.count, let v = Double(tokens[i]), v.isFinite else { return nil }
            i += 1
            return CGFloat(v)
        }

        while i < tokens.count {
            let tok = tokens[i]
            if tok.count == 1, let ch = tok.first, ch.isLetter {
                cmd = ch
                i += 1
                if cmd == "Z" || cmd == "z" {
                    path.closeSubpath()
                    current = start
                    continue
                }
            }
            switch cmd {
            case "M", "m":
                guard let x = nextNum(), let y = nextNum() else { return path }
                let target = cmd == "m" ? CGPoint(x: current.x + x, y: current.y + y) : CGPoint(x: x, y: y)
                path.move(to: target)
                current = target
                start = target
                cmd = (cmd == "m") ? "l" : "L"
            case "L", "l":
                guard let x = nextNum(), let y = nextNum() else { return path }
                let target = cmd == "l" ? CGPoint(x: current.x + x, y: current.y + y) : CGPoint(x: x, y: y)
                path.addLine(to: target)
                current = target
            case "H", "h":
                guard let x = nextNum() else { return path }
                let target = CGPoint(x: cmd == "h" ? current.x + x : x, y: current.y)
                path.addLine(to: target)
                current = target
            case "V", "v":
                guard let y = nextNum() else { return path }
                let target = CGPoint(x: current.x, y: cmd == "v" ? current.y + y : y)
                path.addLine(to: target)
                current = target
            case "Q", "q":
                guard let cx = nextNum(), let cy = nextNum(), let x = nextNum(), let y = nextNum() else { return path }
                let ctrl = cmd == "q" ? CGPoint(x: current.x + cx, y: current.y + cy) : CGPoint(x: cx, y: cy)
                let end = cmd == "q" ? CGPoint(x: current.x + x, y: current.y + y) : CGPoint(x: x, y: y)
                path.addQuadCurve(to: end, control: ctrl)
                current = end
            case "C", "c":
                guard let c1x = nextNum(), let c1y = nextNum(),
                      let c2x = nextNum(), let c2y = nextNum(),
                      let x = nextNum(), let y = nextNum() else { return path }
                let c1 = cmd == "c" ? CGPoint(x: current.x + c1x, y: current.y + c1y) : CGPoint(x: c1x, y: c1y)
                let c2 = cmd == "c" ? CGPoint(x: current.x + c2x, y: current.y + c2y) : CGPoint(x: c2x, y: c2y)
                let end = cmd == "c" ? CGPoint(x: current.x + x, y: current.y + y) : CGPoint(x: x, y: y)
                path.addCurve(to: end, control1: c1, control2: c2)
                current = end
            default:
                i += 1
            }
        }
        return path
    }

    private static func tokenize(_ s: String) -> [String] {
        var out: [String] = []
        var buf = ""
        for ch in s {
            if ch.isLetter && ch != "e" && ch != "E" {
                if !buf.isEmpty { out.append(buf); buf = "" }
                out.append(String(ch))
            } else if ch == "," || ch.isWhitespace {
                if !buf.isEmpty { out.append(buf); buf = "" }
            } else if ch == "-" && !buf.isEmpty && buf.last != "e" && buf.last != "E" {
                out.append(buf)
                buf = "-"
            } else {
                buf.append(ch)
            }
            if out.count >= 1024 { break }
        }
        if !buf.isEmpty { out.append(buf) }
        return out
    }
}

// MARK: - 4. formula

struct ExtensionFormulaView: View {
    var component: ExtensionFormulaComponent
    @Environment(\.extensionV14Runtime) private var runtime
    @Environment(\.extensionItemLocation) private var location
    @Environment(\.extensionPicture) private var picture

    private var titleText: String? {
        runtime?.boundOptionalString(literal: component.title, componentKey: component.key, location: location, field: "title")
            ?? component.title
    }

    private var captionText: String? {
        runtime?.boundOptionalString(literal: component.caption, componentKey: component.key, location: location, field: "caption")
            ?? component.caption
    }

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.s) {
            if let title = titleText, !title.isEmpty {
                Text(title).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
            }
            let termsRow = HStack(alignment: .center, spacing: Theme.Space.sm) {
                ForEach(Array(component.terms.prefix(32).enumerated()), id: \.offset) { _, term in
                    FormulaTermView(term: term, depth: 1)
                }
            }
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Theme.Fill.well, in: .rect(cornerRadius: Theme.Radius.control, style: .continuous))

            if picture {
                termsRow
            } else {
                ScrollView(.horizontal, showsIndicators: false) { termsRow }
            }

            if let caption = captionText, !caption.isEmpty {
                Text(caption).font(Theme.Font.label).foregroundStyle(.secondary)
            }
        }
        .padding(.vertical, Theme.Space.xs)
        .accessibilityElement(children: .combine)
        .accessibilityIdentifier("plugin-ui-formula")
    }
}

private struct FormulaTermView: View {
    var term: ExtensionFormulaTerm
    var depth: Int
    @Environment(\.extensionV14Runtime) private var runtime

    var body: some View {
        if depth <= 8 {
            switch term.kind {
            case ExtensionFormulaTermKind.fraction:
                VStack(spacing: Theme.Space.xxs) {
                    HStack(spacing: Theme.Space.xs) {
                        ForEach(Array((term.num ?? []).prefix(16).enumerated()), id: \.offset) { _, t in
                            FormulaTermView(term: t, depth: depth + 1)
                        }
                    }
                    Rectangle()
                        .fill(Color.primary.opacity(0.35))
                        .frame(height: Theme.Size.rule)
                    HStack(spacing: Theme.Space.xs) {
                        ForEach(Array((term.den ?? []).prefix(16).enumerated()), id: \.offset) { _, t in
                            FormulaTermView(term: t, depth: depth + 1)
                        }
                    }
                }
                .fixedSize(horizontal: true, vertical: false)

            case ExtensionFormulaTermKind.group:
                HStack(spacing: Theme.Space.xs) {
                    ForEach(Array((term.children ?? []).prefix(16).enumerated()), id: \.offset) { _, t in
                        FormulaTermView(term: t, depth: depth + 1)
                    }
                }

            case ExtensionFormulaTermKind.value:
                let text = runtime?.string(term.text) ?? ExtensionV14Expr.evalString(term.text, model: [:])
                let tone = runtime?.tone(term.tone) ?? ExtensionV14Expr.evalTone(term.tone, model: [:])
                let color = runtime?.color(term.color) ?? ExtensionV14Expr.evalColor(term.color, model: [:])
                let accent = V14Color.accent(tone: tone, color: color)
                Text(text)
                    .font(Theme.Font.captionStrong.monospacedDigit())
                    .foregroundStyle(tone != nil || color != nil ? accent : Color.primary)
                    .padding(.horizontal, Theme.Space.sm)
                    .padding(.vertical, Theme.Space.xxs)
                    .background(V14Color.fill(tone: tone, color: color, active: true), in: .rect(cornerRadius: Theme.Radius.badge, style: .continuous))
                    .lineLimit(1)

            case ExtensionFormulaTermKind.op:
                let text = runtime?.string(term.text) ?? ExtensionV14Expr.evalString(term.text, model: [:])
                Text(text)
                    .font(Theme.Font.secondaryStrong)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)

            default:
                // symbol (with optional sub/sup scripts)
                let text = runtime?.string(term.text) ?? ExtensionV14Expr.evalString(term.text, model: [:])
                let sub = runtime?.optionalString(term.sub) ?? ExtensionV14Expr.evalOptionalString(term.sub, model: [:])
                let sup = runtime?.optionalString(term.sup) ?? ExtensionV14Expr.evalOptionalString(term.sup, model: [:])
                HStack(alignment: .firstTextBaseline, spacing: Theme.Space.xxs) {
                    Text(text).font(Theme.Font.secondaryStrong).italic().lineLimit(1)
                    if sub != nil || sup != nil {
                        VStack(alignment: .leading, spacing: Theme.Space.flush) {
                            if let sup { Text(sup).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1) }
                            if let sub { Text(sub).font(Theme.Font.label).foregroundStyle(.secondary).lineLimit(1) }
                        }
                    }
                }
            }
        }
    }
}

// MARK: - 5. control_bar (pills & slider)

struct ExtensionControlBarView: View {
    var component: ExtensionControlBarComponent
    @Environment(\.extensionV14Runtime) private var runtime
    @Environment(\.extensionPicture) private var picture
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if component.kind == ExtensionControlBarKind.slider {
                sliderControl
            } else {
                pillsControl
            }
        }
        .padding(.vertical, Theme.Space.xxs)
        .accessibilityIdentifier("plugin-ui-control-bar-\(component.bind)")
    }

    private var pillsControl: some View {
        let options = Array((component.options ?? []).prefix(8))
        let current = runtime?.model[component.bind]
        return VStack(alignment: .leading, spacing: Theme.Space.xs) {
            if let label = component.label, !label.isEmpty {
                Text(label).font(Theme.Font.captionStrong).foregroundStyle(.secondary)
            }
            HStack(spacing: Theme.Space.xs) {
                ForEach(Array(options.enumerated()), id: \.offset) { _, opt in
                    let isSelected = current.map { ExtensionV14Expr.exprEqual($0, opt.value) } ?? false
                    if picture || runtime == nil || runtime?.readOnly == true {
                        pillLabel(opt.label, selected: isSelected)
                    } else {
                        Button {
                            withAnimation(reduceMotion ? nil : Theme.Motion.state) {
                                _ = runtime?.setValue(opt.value, forKey: component.bind)
                            }
                            Haptics.selection()
                        } label: {
                            pillLabel(opt.label, selected: isSelected)
                        }
                        .buttonStyle(.plain)
                        .accessibilityAddTraits(isSelected ? .isSelected : [])
                        .accessibilityIdentifier("control-bar-pill-\(component.bind)-\(ExtensionV14Expr.exprString(opt.value))")
                    }
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private func pillLabel(_ title: String, selected: Bool) -> some View {
        Text(title)
            .font(selected ? Theme.Font.captionStrong : Theme.Font.caption)
            .foregroundStyle(selected ? Theme.onSolid : Color.primary)
            .lineLimit(1)
            .minimumScaleFactor(0.8)
            .padding(.horizontal, Theme.Space.m)
            .padding(.vertical, Theme.Space.s)
            .frame(maxWidth: .infinity)
            .background(
                selected ? Theme.accent : Theme.Fill.chip,
                in: .capsule
            )
    }

    private var sliderControl: some View {
        let lo = component.min ?? 0
        let hi = max(lo + 0.0001, component.max ?? 100)
        let step = (component.step ?? 1) > 0 ? (component.step ?? 1) : 1
        let current = runtime?.model[component.bind].flatMap(ExtensionV14Expr.toNumber) ?? lo
        let clamped = min(max(current, lo), hi)
        let formattedValue = ExtensionV14Expr.exprString(ExtensionV14Expr.finiteJSON(clamped))
            + (component.unit.map { $0.isEmpty ? "" : " \($0)" } ?? "")

        return VStack(alignment: .leading, spacing: Theme.Space.xs) {
            HStack(spacing: Theme.Space.s) {
                if let label = component.label, !label.isEmpty {
                    Text(label).font(Theme.Font.captionStrong).foregroundStyle(.secondary).lineLimit(1)
                }
                Spacer(minLength: Theme.Space.s)
                Text(formattedValue)
                    .font(Theme.Font.captionStrong.monospacedDigit())
                    .foregroundStyle(Theme.accent)
                    .lineLimit(1)
            }
            if picture || runtime == nil || runtime?.readOnly == true {
                let ratio = CGFloat((clamped - lo) / (hi - lo))
                ExtensionPictureBar(ratio: Double(ratio), tint: Theme.accent)
            } else {
                Slider(
                    value: Binding(
                        get: { clamped },
                        set: { next in
                            _ = runtime?.setValue(ExtensionV14Expr.finiteJSON(next), forKey: component.bind)
                        }
                    ),
                    in: lo...hi,
                    step: step
                )
                .tint(Theme.accent)
                .accessibilityIdentifier("control-bar-slider-\(component.bind)")
            }
        }
    }
}

// MARK: - DEBUG Demo Sheet (RFC 4.4 LLM Decode + Matrix Grid + Seamless HTML Card)

#if DEBUG
struct IntelligentChatUIV14DemoSheet: View {
    @State private var decodeModel: AssistantViewModel? = nil
    @State private var matrixRuntime: ExtensionV14Runtime? = nil
    @State private var repliedText: String?

    var body: some View {
        VStack(alignment: .leading, spacing: Theme.Space.l) {
            // 1. UI v14 RFC 4.4 LLM Decode Card (live reactive control_bar + stat_grid + formula + cell_strip + diagram)
            if let decodeModel {
                VStack(alignment: .leading, spacing: Theme.Space.m) {
                    if let title = decodeModel.view.title {
                        Text(title).font(Theme.Font.heading).accessibilityAddTraits(.isHeader)
                    }
                    ExtensionViewStack(view: decodeModel.view, model: decodeModel, cards: false, titles: true, link: .constant(nil))
                        .environment(\.pluginUICompact, true)
                        .environment(\.extensionV14Runtime, decodeModel.v14Runtime)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .card(padding: Theme.Space.m)
                .accessibilityIdentifier("demo-v14-decode-card")
            }

            // 2. UI v14 Matrix Grid + Slider Demo Card
            if let matrixRuntime {
                VStack(alignment: .leading, spacing: Theme.Space.m) {
                    Text("Attention Tile Matrix (UI v14 · Slider + Matrix Grid)") // i18n-ignore
                        .font(Theme.Font.heading)
                    ExtensionViewStack(view: Self.sampleMatrixView, model: nil, cards: false, titles: true, link: .constant(nil))
                        .environment(\.pluginUICompact, true)
                        .environment(\.extensionV14Runtime, matrixRuntime)
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .card(padding: Theme.Space.m)
                .accessibilityIdentifier("demo-v14-matrix-card")
            }

            // 3. Phase 1 & 3 Seamless Tier-1 HTML Card (--p-* semantic tokens + ResizeObserver + SEP-1865 host v1.1)
            AssistantHTMLCard(
                title: "Seamless Tier-1 HTML Sandbox", // i18n-ignore
                html: Self.seamlessDemoHTML,
                height: 200,
                fallback: "Seamless Tier-1 HTML card with 25 --p-* CSS variables and ResizeObserver.", // i18n-ignore
                autoRun: true,
                onReply: { repliedText = $0; return true },
                onOpen: { _ in },
                seamless: true
            )
            .accessibilityIdentifier("demo-seamless-html-card")

            if let repliedText {
                Text(repliedText).font(Theme.Font.caption).foregroundStyle(Theme.positive)
            }
        }
        .padding(Theme.Space.page)
        .task {
            if decodeModel == nil { decodeModel = Self.makeDecodeModel() }
            if matrixRuntime == nil { matrixRuntime = ExtensionV14Runtime(view: Self.sampleMatrixView) }
        }
    }

    // i18n-ignore
    private static let seamlessDemoHTML = """
        <!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1">
        <style>
          *{box-sizing:border-box}
          body{padding:14px;background:var(--p-surface);color:var(--p-ink);font-family:var(--p-font-sans)}
          .hdr{display:flex;align-items:center;gap:8px;margin-bottom:10px;padding-right:110px}
          .title{font-size:15px;font-weight:600}
          .pill{font-size:11px;padding:3px 8px;border-radius:999px;background:var(--p-accent-tint);color:var(--p-accent);font-weight:600}
          .grid{display:grid;grid-template-columns:repeat(3,1fr);gap:8px;margin-bottom:10px}
          .box{background:var(--p-inset);border:1px solid var(--p-border);border-radius:var(--p-radius-control);padding:8px 10px}
          .k{font-size:11px;color:var(--p-ink-2)}
          .v{font-size:15px;font-weight:700;margin-top:2px;font-variant-numeric:tabular-nums}
          .bar-wrap{height:8px;border-radius:999px;background:var(--p-inset);overflow:hidden;display:flex;gap:2px}
          .seg1{width:76%;background:var(--p-accent)}
          .seg2{width:24%;background:var(--p-orange)}
          .note{margin-top:8px;font-size:12px;color:var(--p-ink-2)}
        </style></head><body>
        <div class="hdr"><span class="title">Tier-1 Sandbox</span><span class="pill">--p-* v1.1</span></div>
        <div class="grid">
          <div class="box"><div class="k">Tokens</div><div class="v">25 Vars</div></div>
          <div class="box"><div class="k">Network</div><div class="v" style="color:var(--p-green)">0 Leaks</div></div>
          <div class="box"><div class="k">Bridge</div><div class="v" style="color:var(--p-ai)">SEP-1865</div></div>
        </div>
        <div class="bar-wrap"><div class="seg1"></div><div class="seg2"></div></div>
        <div class="note">ResizeObserver auto-height · Live synced to AppStyle &amp; ColorScheme</div>
        </body></html>
        """

    private static func makeDecodeModel() -> AssistantViewModel {
        let decoded = ExtensionV14Bindings.decodeView(from: Data(rfc44LLMDecodeJSON.utf8))
        let view = decoded?.view ?? ExtensionView(title: "LLM Decode Simulator", sections: [], fallback: "Fallback")
        return AssistantViewModel(
            key: "demo/decode",
            scope: AssistantViewScope(group: "demo", conversation: "demo"),
            view: view,
            version: 1,
            complete: true,
            registered: true,
            deps: .init(send: { sub in
                ExtensionViewAction(key: sub.key, action: sub.action, values: sub.values, clientMsgId: sub.clientMsgID, status: "sent", version: sub.version)
            })
        )
    }

    private static let sampleMatrixView: ExtensionView = {
        let json = """
        {
          "title": "FlashAttention Tile",
          "fallback": "2x4 tile utilization matrix.",
          "model": { "threshold": 60 },
          "sections": [
            {
              "key": "s1",
              "items": [
                { "type": "control_bar", "key": "thr", "kind": "slider", "label": "Highlight Threshold", "bind": "threshold", "min": 20, "max": 90, "step": 10, "unit": "%" },
                {
                  "type": "matrix_grid",
                  "key": "attn",
                  "columns": 4,
                  "row_labels": ["Q0", "Q1"],
                  "col_labels": ["K0", "K1", "K2", "K3"],
                  "cells": [
                    { "label": "92%", "tone": { "$expr": ["if", ["gte", 92, ["get", "threshold"]], "positive", "neutral"] }, "active": { "$expr": ["gte", 92, ["get", "threshold"]] } },
                    { "label": "48%", "tone": { "$expr": ["if", ["gte", 48, ["get", "threshold"]], "positive", "neutral"] }, "active": { "$expr": ["gte", 48, ["get", "threshold"]] } },
                    { "label": "74%", "tone": { "$expr": ["if", ["gte", 74, ["get", "threshold"]], "positive", "neutral"] }, "active": { "$expr": ["gte", 74, ["get", "threshold"]] } },
                    { "label": "31%", "tone": { "$expr": ["if", ["gte", 31, ["get", "threshold"]], "positive", "neutral"] }, "active": { "$expr": ["gte", 31, ["get", "threshold"]] } },
                    { "label": "25%", "tone": { "$expr": ["if", ["gte", 25, ["get", "threshold"]], "positive", "neutral"] }, "active": { "$expr": ["gte", 25, ["get", "threshold"]] } },
                    { "label": "86%", "tone": { "$expr": ["if", ["gte", 86, ["get", "threshold"]], "positive", "neutral"] }, "active": { "$expr": ["gte", 86, ["get", "threshold"]] } },
                    { "label": "63%", "tone": { "$expr": ["if", ["gte", 63, ["get", "threshold"]], "positive", "neutral"] }, "active": { "$expr": ["gte", 63, ["get", "threshold"]] } },
                    { "label": "95%", "tone": { "$expr": ["if", ["gte", 95, ["get", "threshold"]], "positive", "neutral"] }, "active": { "$expr": ["gte", 95, ["get", "threshold"]] } }
                  ]
                }
              ]
            }
          ]
        }
        """
        return ExtensionV14Bindings.decodeView(from: Data(json.utf8))?.view ?? ExtensionView(sections: [], fallback: "Matrix")
    }()

    // i18n-ignore
    private static let rfc44LLMDecodeJSON = """
    {
      "title": "LLM Decode Bottleneck (7B BF16 · A100)",
      "display_mode": "inline",
      "fallback": "7B BF16 decode on A100 (ridge 156 FLOP/B): B=32 is 30.87 FLOP/B (Memory-Bound); B=256 is 198.05 FLOP/B (Compute-Bound).",
      "model": {
        "batch": 256,
        "weights_gb": 14,
        "kv_gb_per_seq": 0.016,
        "flops_per_tok_g": 14,
        "peak_tflops": 312,
        "mem_bw_tbs": 2.0,
        "ridge_point": 156
      },
      "sections": [
        {
          "key": "controls",
          "items": [
            {
              "type": "control_bar",
              "key": "batch-picker",
              "kind": "pills",
              "label": "Batch Size",
              "bind": "batch",
              "options": [
                { "label": "B = 1", "value": 1 },
                { "label": "B = 32", "value": 32 },
                { "label": "B = 128", "value": 128 },
                { "label": "B = 256", "value": 256 }
              ]
            }
          ]
        },
        {
          "key": "metrics",
          "items": [
            {
              "type": "stat_grid",
              "key": "decode-stats",
              "stats": [
                {
                  "label": "Arithmetic Intensity",
                  "value": { "$expr": ["fmt", "{0} FLOP/B", ["fixed", ["div", ["mul", ["get", "batch"], ["get", "flops_per_tok_g"]], ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]]], 2]] },
                  "detail": { "$expr": ["if", ["gte", ["div", ["mul", ["get", "batch"], ["get", "flops_per_tok_g"]], ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]]], ["get", "ridge_point"]], "Compute-Bound", "Memory-Bound"] },
                  "tone": { "$expr": ["if", ["gte", ["div", ["mul", ["get", "batch"], ["get", "flops_per_tok_g"]], ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]]], ["get", "ridge_point"]], "positive", "caution"] }
                },
                {
                  "label": "Compute Util",
                  "value": { "$expr": ["percent", ["clamp", ["div", ["mul", ["get", "batch"], ["get", "flops_per_tok_g"]], ["mul", ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]], ["get", "ridge_point"]]], 0, 1], 1] },
                  "detail": "vs 312 TFLOPS"
                },
                {
                  "label": "Throughput",
                  "value": { "$expr": ["fmt", "{0} tok/s", ["fixed", ["div", ["mul", ["get", "batch"], 1000], ["max", ["div", ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]], ["get", "mem_bw_tbs"]], ["div", ["mul", ["get", "batch"], ["get", "flops_per_tok_g"]], ["get", "peak_tflops"]]]], 0]] },
                  "detail": "max(HBM, ALU)"
                }
              ]
            }
          ]
        },
        {
          "key": "visuals",
          "items": [
            {
              "type": "formula",
              "key": "ai-formula",
              "title": "Live Arithmetic Intensity",
              "terms": [
                { "kind": "symbol", "text": "AI" },
                { "kind": "op", "text": "=" },
                {
                  "kind": "fraction",
                  "num": [{ "kind": "value", "text": { "$expr": ["fmt", "{0} × 14 GF", ["get", "batch"]] }, "color": "blue" }],
                  "den": [{ "kind": "value", "text": { "$expr": ["fmt", "14 + {0} GB", ["fixed", ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]], 2]] }, "color": "amber" }]
                },
                { "kind": "op", "text": "=" },
                {
                  "kind": "value",
                  "text": { "$expr": ["fmt", "{0} FLOP/B", ["fixed", ["div", ["mul", ["get", "batch"], ["get", "flops_per_tok_g"]], ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]]], 2]] },
                  "tone": { "$expr": ["if", ["gte", ["div", ["mul", ["get", "batch"], ["get", "flops_per_tok_g"]], ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]]], ["get", "ridge_point"]], "positive", "caution"] }
                }
              ]
            },
            {
              "type": "cell_strip",
              "key": "traffic-split",
              "title": "HBM Traffic Split (Weights vs KV Cache)",
              "cells": [
                {
                  "id": "weights",
                  "label": "Weights (14 GB)",
                  "value": { "$expr": ["percent", ["div", ["get", "weights_gb"], ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]]], 1] },
                  "color": "blue",
                  "active": true,
                  "width_ratio": { "$expr": ["div", ["get", "weights_gb"], ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]]] }
                },
                {
                  "id": "kv",
                  "label": "KV Cache",
                  "value": { "$expr": ["fmt", "{0} GB", ["fixed", ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]], 2]] },
                  "color": "amber",
                  "active": true,
                  "width_ratio": { "$expr": ["div", ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]], ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]]] }
                }
              ]
            },
            {
              "type": "diagram",
              "key": "roofline-bar",
              "alt": "Roofline arithmetic intensity position relative to A100 156 FLOP/B ridge",
              "view_box": [0, 0, 320, 68],
              "aspect": "wide",
              "nodes": [
                { "kind": "rect", "x": 12, "y": 22, "w": 296, "h": 14, "rx": 4, "fill_color": "gray", "opacity": 0.2 },
                {
                  "kind": "rect",
                  "x": 12,
                  "y": 22,
                  "w": { "$expr": ["mul", 296, ["clamp", ["div", ["div", ["mul", ["get", "batch"], ["get", "flops_per_tok_g"]], ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]]], 220], 0.02, 1]] },
                  "h": 14,
                  "rx": 4,
                  "fill_tone": { "$expr": ["if", ["gte", ["div", ["mul", ["get", "batch"], ["get", "flops_per_tok_g"]], ["add", ["get", "weights_gb"], ["mul", ["get", "batch"], ["get", "kv_gb_per_seq"]]]], ["get", "ridge_point"]], "positive", "caution"] }
                },
                { "kind": "line", "x": 222, "y": 12, "x2": 222, "y2": 44, "stroke_color": "red", "stroke_width": 2 },
                { "kind": "text", "x": 222, "y": 58, "text": "A100 Ridge (156)", "text_anchor": "middle", "fill_color": "red" }
              ]
            }
          ]
        }
      ]
    }
    """
}
#endif
