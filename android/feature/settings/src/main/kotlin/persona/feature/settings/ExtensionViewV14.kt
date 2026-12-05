package persona.feature.settings

import androidx.compose.foundation.Canvas
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.widthIn
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Slider
import androidx.compose.material3.SliderDefaults
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Immutable
import androidx.compose.runtime.staticCompositionLocalOf
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.geometry.CornerRadius
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.Path
import androidx.compose.ui.graphics.drawscope.DrawScope
import androidx.compose.ui.graphics.drawscope.Stroke
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.text.TextMeasurer
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.drawText
import androidx.compose.ui.text.font.FontStyle
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.rememberTextMeasurer
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.doubleOrNull
import persona.core.contracts.api.ExtensionViewItem
import persona.core.contracts.generated.ExtensionCellItem
import persona.core.contracts.generated.ExtensionCellStripComponent
import persona.core.contracts.generated.ExtensionControlBarComponent
import persona.core.contracts.generated.ExtensionDiagramComponent
import persona.core.contracts.generated.ExtensionDiagramNode
import persona.core.contracts.generated.ExtensionFormulaComponent
import persona.core.contracts.generated.ExtensionFormulaTerm
import persona.core.contracts.generated.ExtensionMatrixGridComponent
import persona.core.designsystem.JChip
import persona.core.designsystem.JHue
import persona.core.designsystem.PersonaPalette
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.StatusColors
import persona.core.designsystem.Tokens
import persona.core.designsystem.rowPadding
import persona.core.designsystem.hue
import persona.core.designsystem.tone
import persona.core.domain.views.ViewExpr
import kotlin.math.roundToInt

/** Live client-local UI v14 reactive model state supplied by [AssistantViewCard] or a v14 view host. */
@Immutable
internal data class ReactiveViewModelState(
    val model: Map<String, JsonElement> = emptyMap(),
    val onBind: (bind: String, value: JsonElement) -> Unit = { _, _ -> },
    val interactive: Boolean = true,
)

internal val LocalReactiveViewModel = staticCompositionLocalOf { ReactiveViewModelState() }

private fun resolveCellColors(
    palette: PersonaPalette,
    toneName: String?,
    colorName: String?,
): StatusColors? {
    colorName?.let { name -> JHue.of(name)?.let { return palette.hue(it) } }
    toneName?.let { name -> return palette.tone(ExtensionViewText.tone(name)) }
    return null
}

private fun resolveVectorColor(
    palette: PersonaPalette,
    toneName: String?,
    colorName: String?,
    opacity: Float,
): Color? {
    val base = colorName?.let { name -> JHue.of(name)?.let { palette.hue(it).dot } }
        ?: toneName?.let { name -> palette.tone(ExtensionViewText.tone(name)).dot }
        ?: return null
    return base.copy(alpha = (base.alpha * opacity).coerceIn(0f, 1f))
}

/** UI v14 `cell_strip`: horizontal strip of proportional or uniform cells. */
@Composable
internal fun ExtensionCellStrip(
    item: ExtensionViewItem,
    modifier: Modifier = Modifier,
    compact: Boolean = false,
) {
    val strip: ExtensionCellStripComponent = item.cellStrip ?: return
    val reactive = LocalReactiveViewModel.current
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val title = item.title?.takeIf { it.isNotBlank() }
    val caption = item.caption?.takeIf { it.isNotBlank() }
    val cells = strip.cells.take(64)
    if (cells.isEmpty()) return

    val hasProportionalWidths = cells.any { it.widthRatio != null }
    val scrollable = !hasProportionalWidths && cells.size > 6

    val content: @Composable () -> Unit = {
        Column(
            Modifier.fillMaxWidth().padding(
                horizontal = if (compact) Tokens.Space.flush else rowPadding,
                vertical = if (compact) Tokens.Space.xs else Tokens.Space.m,
            ),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            if (title != null) {
                Text(title, style = type.caption, color = palette.ink2, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
            val rowModifier = if (scrollable) {
                Modifier.fillMaxWidth().horizontalScroll(rememberScrollState())
            } else {
                Modifier.fillMaxWidth()
            }
            Row(rowModifier, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                cells.forEach { cell ->
                    val ratio = cell.widthRatio?.let { ViewExpr.evalNumber(it, reactive.model) }
                        ?.takeIf { it.isFinite() && it > 0.0 }?.toFloat()?.coerceIn(0.08f, 10f)
                    val cellMod = when {
                        scrollable -> Modifier.widthIn(min = Tokens.Size.box64)
                        hasProportionalWidths -> Modifier.weight(ratio ?: 0.2f)
                        else -> Modifier.weight(1f)
                    }
                    CellBox(cell, reactive.model, cellMod)
                }
            }
            if (caption != null) {
                Text(caption, style = type.caption, color = palette.ink3)
            }
        }
    }
    if (compact) content() else ItemPanel(modifier) { content() }
}

@Composable
private fun CellBox(
    cell: ExtensionCellItem,
    model: Map<String, JsonElement>,
    modifier: Modifier = Modifier,
) {
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val shape = RoundedCornerShape(Tokens.Radius.badge)
    val label = ViewExpr.evalString(cell.label, model, "")
    val value = cell.value?.let { ViewExpr.evalString(it, model, "") }?.takeIf { it.isNotEmpty() }
    val toneName = cell.tone?.let { ViewExpr.evalTone(it, model) }
    val colorName = cell.color?.let { ViewExpr.evalColor(it, model) }
    val active = cell.active?.let { ViewExpr.evalBoolean(it, model, false) } ?: false
    val role = resolveCellColors(palette, toneName, colorName)

    val fill = when {
        role != null && active -> role.tint
        role != null -> role.tint.copy(alpha = role.tint.alpha * 0.55f)
        active -> palette.accentSoft
        else -> palette.sunken
    }
    val stroke = when {
        role != null && active -> role.dot
        active -> palette.accent
        else -> palette.line
    }
    val valueColor = role?.text ?: if (active) palette.accent else palette.ink

    Column(
        modifier
            .clip(shape)
            .background(fill)
            .border(Tokens.Size.hairline, stroke, shape)
            .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.s),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        Text(
            label,
            style = type.micro,
            color = palette.ink2,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
        if (value != null) {
            Text(
                value,
                style = type.callout.copy(fontWeight = FontWeight.SemiBold),
                color = valueColor,
                maxLines = 1,
                overflow = TextOverflow.Ellipsis,
            )
        }
    }
}

/** UI v14 `matrix_grid`: 2D grid of cells with optional row and column labels. */
@Composable
internal fun ExtensionMatrixGrid(
    item: ExtensionViewItem,
    modifier: Modifier = Modifier,
    compact: Boolean = false,
) {
    val grid: ExtensionMatrixGridComponent = item.matrixGrid ?: return
    val reactive = LocalReactiveViewModel.current
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val cols = grid.columns.coerceIn(1, 16)
    val cells = grid.cells.take(256)
    if (cells.isEmpty()) return
    val rows = (cells.size + cols - 1) / cols
    val rowLabels = grid.rowLabels.orEmpty().map { ViewExpr.evalString(it, reactive.model, "") }
    val colLabels = grid.colLabels.orEmpty().map { ViewExpr.evalString(it, reactive.model, "") }
    val hasRowLabels = rowLabels.any { it.isNotEmpty() }
    val title = item.title?.takeIf { it.isNotBlank() }
    val scrollable = cols > 4

    val content: @Composable () -> Unit = {
        Column(
            Modifier.fillMaxWidth().padding(
                horizontal = if (compact) Tokens.Space.flush else rowPadding,
                vertical = if (compact) Tokens.Space.xs else Tokens.Space.m,
            ),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            if (title != null) {
                Text(title, style = type.caption, color = palette.ink2, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
            val gridModifier = if (scrollable) Modifier.fillMaxWidth().horizontalScroll(rememberScrollState()) else Modifier.fillMaxWidth()
            Column(gridModifier, verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                if (colLabels.isNotEmpty()) {
                    Row(Modifier.fillMaxWidth(), horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                        if (hasRowLabels) Spacer(Modifier.width(Tokens.Space.xxl))
                        for (c in 0 until cols) {
                            val lbl = colLabels.getOrNull(c).orEmpty()
                            val cellMod = if (scrollable) Modifier.widthIn(min = Tokens.Size.box64) else Modifier.weight(1f)
                            Text(lbl, cellMod, style = type.micro, color = palette.ink3, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        }
                    }
                }
                for (r in 0 until rows) {
                    Row(
                        Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                        verticalAlignment = Alignment.CenterVertically,
                    ) {
                        if (hasRowLabels) {
                            Text(
                                rowLabels.getOrNull(r).orEmpty(),
                                Modifier.width(Tokens.Space.xxl),
                                style = type.micro,
                                color = palette.ink3,
                                maxLines = 1,
                                overflow = TextOverflow.Ellipsis,
                            )
                        }
                        for (c in 0 until cols) {
                            val cellMod = if (scrollable) Modifier.widthIn(min = Tokens.Size.box64) else Modifier.weight(1f)
                            val cell = cells.getOrNull(r * cols + c)
                            if (cell != null) CellBox(cell, reactive.model, cellMod) else Spacer(cellMod)
                        }
                    }
                }
            }
        }
    }
    if (compact) content() else ItemPanel(modifier) { content() }
}

/** UI v14 `diagram`: allowlisted declarative vector primitives rendered directly via Compose `Canvas`. */
@Composable
internal fun ExtensionDiagram(
    item: ExtensionViewItem,
    modifier: Modifier = Modifier,
    compact: Boolean = false,
) {
    val diagram: ExtensionDiagramComponent = item.diagram ?: return
    val reactive = LocalReactiveViewModel.current
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val measurer = rememberTextMeasurer()
    if (diagram.viewBox.size != 4) return
    val vbX = diagram.viewBox[0].toFloat()
    val vbY = diagram.viewBox[1].toFloat()
    val vbW = diagram.viewBox[2].toFloat().takeIf { it > 0f } ?: return
    val vbH = diagram.viewBox[3].toFloat().takeIf { it > 0f } ?: return

    val aspectRatio = when (diagram.aspect) {
        "square" -> 1f
        "portrait" -> 3f / 4f
        "landscape" -> 4f / 3f
        "wide" -> (vbW / vbH).coerceIn(1.6f, 6f)
        else -> (vbW / vbH).coerceIn(0.6f, 6f)
    }
    val labelStyle = type.micro

    val content: @Composable () -> Unit = {
        Box(
            Modifier
                .fillMaxWidth()
                .padding(
                    horizontal = if (compact) Tokens.Space.flush else rowPadding,
                    vertical = if (compact) Tokens.Space.xs else Tokens.Space.m,
                )
                .semantics { contentDescription = diagram.alt },
        ) {
            Canvas(Modifier.fillMaxWidth().aspectRatio(aspectRatio)) {
                val scale = minOf(size.width / vbW, size.height / vbH)
                val offsetX = (size.width - vbW * scale) / 2f - vbX * scale
                val offsetY = (size.height - vbH * scale) / 2f - vbY * scale
                diagram.nodes.take(128).forEach { node ->
                    drawDiagramNode(
                        node = node,
                        model = reactive.model,
                        palette = palette,
                        measurer = measurer,
                        labelStyle = labelStyle,
                        scale = scale,
                        originX = offsetX,
                        originY = offsetY,
                        parentOpacity = 1f,
                        depth = 1,
                    )
                }
            }
        }
    }
    if (compact) content() else ItemPanel(modifier) { content() }
}

private fun DrawScope.drawDiagramNode(
    node: ExtensionDiagramNode,
    model: Map<String, JsonElement>,
    palette: PersonaPalette,
    measurer: TextMeasurer,
    labelStyle: TextStyle,
    scale: Float,
    originX: Float,
    originY: Float,
    parentOpacity: Float,
    depth: Int,
) {
    if (depth > 16) return
    val opacity = ((node.opacity?.let { ViewExpr.evalNumber(it, model)?.toFloat() } ?: 1f).coerceIn(0f, 1f) * parentOpacity)
    if (opacity <= 0f) return

    val x = (node.x?.let { ViewExpr.evalNumber(it, model)?.toFloat() } ?: 0f)
    val y = (node.y?.let { ViewExpr.evalNumber(it, model)?.toFloat() } ?: 0f)
    val fill = resolveVectorColor(
        palette,
        node.fillTone?.let { ViewExpr.evalTone(it, model) },
        node.fillColor?.let { ViewExpr.evalColor(it, model) },
        opacity,
    )
    val stroke = resolveVectorColor(
        palette,
        node.strokeTone?.let { ViewExpr.evalTone(it, model) },
        node.strokeColor?.let { ViewExpr.evalColor(it, model) },
        opacity,
    )
    val strokePx = ((node.strokeWidth?.let { ViewExpr.evalNumber(it, model)?.toFloat() } ?: 1.5f).coerceIn(0.5f, 24f)) * scale

    when (node.kind) {
        "rect" -> {
            val w = (node.w?.let { ViewExpr.evalNumber(it, model)?.toFloat() } ?: 0f).coerceAtLeast(0f)
            val h = (node.h?.let { ViewExpr.evalNumber(it, model)?.toFloat() } ?: 0f).coerceAtLeast(0f)
            val rx = (node.rx?.let { ViewExpr.evalNumber(it, model)?.toFloat() } ?: 0f).coerceAtLeast(0f) * scale
            val topLeft = Offset(originX + x * scale, originY + y * scale)
            val rectSize = Size(w * scale, h * scale)
            val corner = CornerRadius(rx, rx)
            if (fill != null) drawRoundRect(fill, topLeft, rectSize, corner)
            if (stroke != null) drawRoundRect(stroke, topLeft, rectSize, corner, style = Stroke(width = strokePx))
        }
        "circle" -> {
            val r = (node.r?.let { ViewExpr.evalNumber(it, model)?.toFloat() } ?: 0f).coerceAtLeast(0f) * scale
            val center = Offset(originX + x * scale, originY + y * scale)
            if (fill != null) drawCircle(fill, r, center)
            if (stroke != null) drawCircle(stroke, r, center, style = Stroke(width = strokePx))
        }
        "line" -> {
            val x2 = (node.x2?.let { ViewExpr.evalNumber(it, model)?.toFloat() } ?: x)
            val y2 = (node.y2?.let { ViewExpr.evalNumber(it, model)?.toFloat() } ?: y)
            val lineColor = stroke ?: fill ?: palette.ink2.copy(alpha = opacity)
            drawLine(
                color = lineColor,
                start = Offset(originX + x * scale, originY + y * scale),
                end = Offset(originX + x2 * scale, originY + y2 * scale),
                strokeWidth = strokePx,
            )
        }
        "path" -> {
            val d = node.d?.takeIf { it.isNotBlank() } ?: return
            val path = parseSvgPath(d, originX, originY, scale)
            if (fill != null) drawPath(path, fill)
            if (stroke != null) drawPath(path, stroke, style = Stroke(width = strokePx))
        }
        "text" -> {
            val text = node.text?.let { ViewExpr.evalString(it, model, "") }?.takeIf { it.isNotEmpty() } ?: return
            val textColor = fill ?: stroke ?: palette.ink.copy(alpha = opacity)
            val measured = measurer.measure(text, style = labelStyle.copy(color = textColor), maxLines = 1)
            val anchorX = originX + x * scale
            val drawX = when (node.textAnchor) {
                "middle" -> anchorX - measured.size.width / 2f
                "end" -> anchorX - measured.size.width.toFloat()
                else -> anchorX
            }.coerceIn(0f, (size.width - measured.size.width).coerceAtLeast(0f))
            val drawY = (originY + y * scale - measured.size.height * 0.75f)
                .coerceIn(0f, (size.height - measured.size.height).coerceAtLeast(0f))
            drawText(measured, topLeft = Offset(drawX, drawY))
        }
        "group" -> {
            val childOriginX = originX + x * scale
            val childOriginY = originY + y * scale
            node.children.orEmpty().take(64).forEach { child ->
                drawDiagramNode(child, model, palette, measurer, labelStyle, scale, childOriginX, childOriginY, opacity, depth + 1)
            }
        }
    }
}

/** Pure, bounded SVG path `d` subset parser (`M/m/L/l/H/h/V/v/Q/q/C/c/Z/z`) mapped into Compose [Path]. */
internal fun parseSvgPath(d: String, originX: Float, originY: Float, scale: Float): Path {
    val path = Path()
    val tokens = SvgPathTokenRegex.findAll(d.take(4096)).map { it.value }.toList()
    var i = 0
    var cmd = ' '
    var curX = 0f
    var curY = 0f
    var startX = 0f
    var startY = 0f

    fun nextFloat(): Float? = tokens.getOrNull(i)?.toFloatOrNull()?.also { i++ }
    fun sx(x: Float) = originX + x * scale
    fun sy(y: Float) = originY + y * scale

    while (i < tokens.size) {
        val tok = tokens[i]
        if (tok.length == 1 && tok[0].isLetter()) {
            cmd = tok[0]
            i++
            if (cmd == 'Z' || cmd == 'z') {
                path.close()
                curX = startX
                curY = startY
            }
            continue
        }
        when (cmd) {
            'M', 'm' -> {
                val x = nextFloat() ?: break
                val y = nextFloat() ?: break
                curX = if (cmd == 'm') curX + x else x
                curY = if (cmd == 'm') curY + y else y
                startX = curX; startY = curY
                path.moveTo(sx(curX), sy(curY))
                cmd = if (cmd == 'm') 'l' else 'L'
            }
            'L', 'l' -> {
                val x = nextFloat() ?: break
                val y = nextFloat() ?: break
                curX = if (cmd == 'l') curX + x else x
                curY = if (cmd == 'l') curY + y else y
                path.lineTo(sx(curX), sy(curY))
            }
            'H', 'h' -> {
                val x = nextFloat() ?: break
                curX = if (cmd == 'h') curX + x else x
                path.lineTo(sx(curX), sy(curY))
            }
            'V', 'v' -> {
                val y = nextFloat() ?: break
                curY = if (cmd == 'v') curY + y else y
                path.lineTo(sx(curX), sy(curY))
            }
            'Q', 'q' -> {
                val x1 = nextFloat() ?: break; val y1 = nextFloat() ?: break
                val x2 = nextFloat() ?: break; val y2 = nextFloat() ?: break
                val cx = if (cmd == 'q') curX + x1 else x1
                val cy = if (cmd == 'q') curY + y1 else y1
                curX = if (cmd == 'q') curX + x2 else x2
                curY = if (cmd == 'q') curY + y2 else y2
                path.quadraticTo(sx(cx), sy(cy), sx(curX), sy(curY))
            }
            'C', 'c' -> {
                val x1 = nextFloat() ?: break; val y1 = nextFloat() ?: break
                val x2 = nextFloat() ?: break; val y2 = nextFloat() ?: break
                val x3 = nextFloat() ?: break; val y3 = nextFloat() ?: break
                val c1x = if (cmd == 'c') curX + x1 else x1; val c1y = if (cmd == 'c') curY + y1 else y1
                val c2x = if (cmd == 'c') curX + x2 else x2; val c2y = if (cmd == 'c') curY + y2 else y2
                curX = if (cmd == 'c') curX + x3 else x3; curY = if (cmd == 'c') curY + y3 else y3
                path.cubicTo(sx(c1x), sy(c1y), sx(c2x), sy(c2y), sx(curX), sy(curY))
            }
            else -> i++
        }
    }
    return path
}

private val SvgPathTokenRegex = Regex("[MmLlHhVvQqCcZz]|[-+]?(?:\\d+\\.?\\d*|\\.\\d+)(?:[eE][-+]?\\d+)?")

/** UI v14 `formula`: structured mathematical and compute formula block with live `$expr` slots. */
@Composable
internal fun ExtensionFormula(
    item: ExtensionViewItem,
    modifier: Modifier = Modifier,
    compact: Boolean = false,
) {
    val formula: ExtensionFormulaComponent = item.formula ?: return
    val reactive = LocalReactiveViewModel.current
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val shapes = PersonaTheme.shapes
    val title = item.title?.takeIf { it.isNotBlank() }
    val caption = item.caption?.takeIf { it.isNotBlank() }
    val terms = formula.terms.take(32)
    if (terms.isEmpty()) return

    val content: @Composable () -> Unit = {
        Column(
            Modifier.fillMaxWidth().padding(
                horizontal = if (compact) Tokens.Space.flush else rowPadding,
                vertical = if (compact) Tokens.Space.xs else Tokens.Space.m,
            ),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            if (title != null) {
                Text(title, style = type.caption, color = palette.ink2, maxLines = 2, overflow = TextOverflow.Ellipsis)
            }
            Row(
                Modifier
                    .fillMaxWidth()
                    .clip(shapes.controlShape)
                    .background(palette.sunken)
                    .horizontalScroll(rememberScrollState())
                    .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.m),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                terms.forEach { term -> FormulaTermNode(term, reactive.model, depth = 1) }
            }
            if (caption != null) {
                Text(caption, style = type.caption, color = palette.ink3)
            }
        }
    }
    if (compact) content() else ItemPanel(modifier) { content() }
}

@Composable
private fun FormulaTermNode(term: ExtensionFormulaTerm, model: Map<String, JsonElement>, depth: Int) {
    if (depth > 8) return
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val text = term.text?.let { ViewExpr.evalString(it, model, "") }.orEmpty()
    val sub = term.sub?.let { ViewExpr.evalString(it, model, "") }?.takeIf { it.isNotEmpty() }
    val sup = term.sup?.let { ViewExpr.evalString(it, model, "") }?.takeIf { it.isNotEmpty() }
    val role = resolveCellColors(
        palette,
        term.tone?.let { ViewExpr.evalTone(it, model) },
        term.color?.let { ViewExpr.evalColor(it, model) },
    )

    when (term.kind) {
        "symbol" -> Row(verticalAlignment = Alignment.CenterVertically) {
            Text(text, style = type.bodyStrong.copy(fontStyle = FontStyle.Italic), color = role?.text ?: palette.ink, maxLines = 1)
            if (sup != null || sub != null) {
                Column(Modifier.padding(start = Tokens.Space.xxs)) {
                    if (sup != null) Text(sup, style = type.micro, color = palette.ink2, maxLines = 1)
                    if (sub != null) Text(sub, style = type.micro, color = palette.ink2, maxLines = 1)
                }
            }
        }
        "op" -> Text(text, style = type.bodyStrong, color = palette.ink2, maxLines = 1)
        "value" -> {
            val pill = RoundedCornerShape(Tokens.Radius.badge)
            Row(
                Modifier
                    .clip(pill)
                    .background(role?.tint ?: palette.surfaceOpaque)
                    .border(Tokens.Size.hairline, role?.dot?.copy(alpha = 0.45f) ?: palette.line, pill)
                    .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xs),
                verticalAlignment = Alignment.CenterVertically,
            ) {
                Text(text, style = type.code.copy(fontWeight = FontWeight.SemiBold), color = role?.text ?: palette.ink, maxLines = 1)
                if (sup != null || sub != null) {
                    Column(Modifier.padding(start = Tokens.Space.xxs)) {
                        if (sup != null) Text(sup, style = type.micro, color = role?.text ?: palette.ink2, maxLines = 1)
                        if (sub != null) Text(sub, style = type.micro, color = role?.text ?: palette.ink2, maxLines = 1)
                    }
                }
            }
        }
        "fraction" -> Column(
            horizontalAlignment = Alignment.CenterHorizontally,
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                term.num.orEmpty().take(16).forEach { FormulaTermNode(it, model, depth + 1) }
            }
            Box(Modifier.widthIn(min = Tokens.Size.box64).height(Tokens.Size.hairline).background(palette.ink2))
            Row(verticalAlignment = Alignment.CenterVertically, horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs)) {
                term.den.orEmpty().take(16).forEach { FormulaTermNode(it, model, depth + 1) }
            }
        }
        "group" -> Row(
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
        ) {
            Text("(", style = type.body, color = palette.ink3)
            term.children.orEmpty().take(16).forEach { FormulaTermNode(it, model, depth + 1) }
            Text(")", style = type.body, color = palette.ink3)
        }
    }
}

/** UI v14 `control_bar`: zero-roundtrip local reactive `pills` and `slider` controls bound to `View.model`. */
@OptIn(ExperimentalLayoutApi::class)
@Composable
internal fun ExtensionControlBar(
    item: ExtensionViewItem,
    modifier: Modifier = Modifier,
    compact: Boolean = false,
) {
    val bar: ExtensionControlBarComponent = item.controlBar ?: return
    val reactive = LocalReactiveViewModel.current
    val palette = PersonaTheme.palette
    val type = PersonaTheme.type
    val currentValue = reactive.model[bar.bind]
    val label = bar.label?.takeIf { it.isNotBlank() }

    val content: @Composable () -> Unit = {
        Column(
            Modifier.fillMaxWidth().padding(
                horizontal = if (compact) Tokens.Space.flush else rowPadding,
                vertical = if (compact) Tokens.Space.xs else Tokens.Space.m,
            ),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            when (bar.kind) {
                "pills" -> {
                    if (label != null) {
                        Text(label, style = type.caption, color = palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
                    }
                    FlowRow(
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    ) {
                        bar.options.orEmpty().take(8).forEach { option ->
                            val selected = ViewExpr.valuesEqual(currentValue, option.value)
                            JChip(
                                text = option.label,
                                selected = selected,
                                onClick = if (reactive.interactive) ({ reactive.onBind(bar.bind, option.value) }) else null,
                            )
                        }
                    }
                }
                "slider" -> {
                    val min = (bar.min ?: 0.0).toFloat()
                    val max = (bar.max ?: 100.0).coerceAtLeast(min + 0.0001).toFloat()
                    val step = bar.step?.takeIf { it.isFinite() && it > 0.0 }?.toFloat()
                    val numericCurrent = ((currentValue as? JsonPrimitive)?.doubleOrNull?.toFloat() ?: min).coerceIn(min, max)
                    val formatted = ExtensionViewText.number(numericCurrent.toDouble(), bar.step) +
                        (bar.unit?.takeIf { it.isNotBlank() }?.let { if (it == "%" || it.startsWith("°")) it else " $it" } ?: "")
                    Row(Modifier.fillMaxWidth(), verticalAlignment = Alignment.CenterVertically) {
                        Text(label.orEmpty(), Modifier.weight(1f), style = type.caption, color = palette.ink2, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        Text(formatted, style = type.callout.copy(fontWeight = FontWeight.SemiBold), color = palette.accent, maxLines = 1)
                    }
                    val steps = if (step != null && step > 0f) {
                        (((max - min) / step).roundToInt() - 1).coerceIn(0, 100)
                    } else 0
                    Slider(
                        value = numericCurrent,
                        onValueChange = { raw ->
                            val snapped = if (step != null && step > 0f) {
                                (min + ((raw - min) / step).roundToInt() * step).coerceIn(min, max)
                            } else raw
                            val asDouble = snapped.toDouble()
                            val jsonVal = if (asDouble == asDouble.toLong().toDouble()) JsonPrimitive(asDouble.toLong()) else JsonPrimitive(asDouble)
                            reactive.onBind(bar.bind, jsonVal)
                        },
                        valueRange = min..max,
                        steps = steps,
                        enabled = reactive.interactive,
                        colors = SliderDefaults.colors(
                            thumbColor = palette.accent,
                            activeTrackColor = palette.accent,
                            inactiveTrackColor = palette.line,
                        ),
                    )
                }
            }
        }
    }
    if (compact) content() else ItemPanel(modifier) { content() }
}
