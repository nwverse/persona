import { LengthMetrics } from '@kit.ArkUI';
import type { ExtensionPresentation } from '../core/ExtensionPresentation';
import type { ExtensionViewRecord } from '../core/ExtensionViewTree';
import {
  parseSafeSvgPath,
  resolveCellStrip,
  resolveControlBar,
  resolveDiagram,
  resolveFormula,
  resolveMatrixGrid,
  resolveV14CanvasInkHex,
  resolveV14CanvasStrokeHex,
  resolveV14SemanticHex,
  resolveV14SemanticWashHex
} from '../core/ViewV14Render';
import type {
  ResolvedCellItem,
  ResolvedControlBar,
  ResolvedControlBarOption,
  ResolvedDiagram,
  ResolvedDiagramNode,
  ResolvedFormula,
  ResolvedFormulaTerm,
  ResolvedMatrixGrid,
  SvgPathCommand
} from '../core/ViewV14Render';
import { Colors } from '../design/Colors';
import { PhoneStyle } from '../design/PhoneStyle';
import { Tokens } from '../design/Tokens';
import { Haptics } from '../platform/Haptics';
import { NativeEnvironment, nativeEnvironment } from '../platform/NativeEnvironment';

function currentDataModel(presentation: ExtensionPresentation): Record<string, Object> {
  return presentation.dataModel || {};
}

/** UI v14 `cell_strip`: proportional byte/lane/traffic strip with `$expr` bindings. */
@ComponentV2
export struct AssistantCellStripView {
  @Require @Param model: ExtensionPresentation;
  @Require @Param item: ExtensionViewRecord;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private resolved() {
    const _rev = this.model.dataModelRevision || 0;
    return resolveCellStrip(this.item, currentDataModel(this.model));
  }

  private hasWeightedRatios(cells: ResolvedCellItem[]): boolean {
    for (let i = 0; i < cells.length; i++) {
      if (cells[i].widthRatio > 0) return true;
    }
    return false;
  }

  private cellWeight(cell: ResolvedCellItem, weighted: boolean): number {
    if (!weighted) return 1;
    return Math.max(5, Math.round((cell.widthRatio > 0 ? cell.widthRatio : 0.1) * 100));
  }

  build() {
    Column({ space: Tokens.fine }) {
      if (this.resolved().title) {
        Text(this.resolved().title)
          .fontSize(Tokens.typeSize('secondary', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .width('100%')
      }
      if (this.hasWeightedRatios(this.resolved().cells) && this.resolved().cells.length <= 6) {
        Row({ space: 4 }) {
          ForEach(this.resolved().cells, (cell: ResolvedCellItem) => {
            Column({ space: 2 }) {
              Text(cell.label)
                .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('caption'))
                .maxFontScale(Tokens.typeMaxScale('caption'))
                .fontColor(Colors.ink)
                .maxLines(1)
                .textOverflow({ overflow: TextOverflow.Ellipsis })
                .width('100%')
              if (cell.value) {
                Text(cell.value)
                  .fontSize(Tokens.typeSize('badge', this.compact || this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('badge'))
                  .maxFontScale(Tokens.typeMaxScale('badge'))
                  .fontWeight(FontWeight.Medium)
                  .fontFeature(Tokens.tabularNumerals)
                  .fontColor(resolveV14SemanticHex(cell.tone, cell.color, this.env.dark))
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
                  .width('100%')
              }
            }
            .layoutWeight(this.cellWeight(cell, true))
            .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.fine, bottom: Tokens.fine })
            .backgroundColor(cell.active ? resolveV14SemanticWashHex(cell.tone, cell.color, this.env.dark) : Colors.control)
            .borderRadius(Tokens.radiusControl)
            .border({
              width: cell.active ? 1 : PhoneStyle.surfaceEdgeWidth(0.5),
              color: cell.active ? resolveV14SemanticHex(cell.tone, cell.color, this.env.dark) : Colors.hairlineGlass,
              radius: Tokens.radiusControl
            })
            .alignItems(HorizontalAlign.Start)
          }, (cell: ResolvedCellItem, index: number) => cell.id + ':' + String(index) + ':' + cell.value)
        }
        .width('100%')
      } else {
        Scroll() {
          Row({ space: 4 }) {
            ForEach(this.resolved().cells, (cell: ResolvedCellItem) => {
              Column({ space: 2 }) {
                Text(cell.label)
                  .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontWeight(cell.active ? FontWeight.Medium : FontWeight.Normal)
                  .fontColor(Colors.ink)
                  .maxLines(1)
                if (cell.value) {
                  Text(cell.value)
                    .fontSize(Tokens.typeSize('badge', this.compact || this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('badge'))
                    .maxFontScale(Tokens.typeMaxScale('badge'))
                    .fontFeature(Tokens.tabularNumerals)
                    .fontColor(resolveV14SemanticHex(cell.tone, cell.color, this.env.dark))
                    .maxLines(1)
                }
              }
              .constraintSize({ minWidth: 44 })
              .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.fine, bottom: Tokens.fine })
              .backgroundColor(cell.active ? resolveV14SemanticWashHex(cell.tone, cell.color, this.env.dark) : Colors.control)
              .borderRadius(Tokens.radiusControl)
              .border({
                width: cell.active ? 1 : PhoneStyle.surfaceEdgeWidth(0.5),
                color: cell.active ? resolveV14SemanticHex(cell.tone, cell.color, this.env.dark) : Colors.hairlineGlass,
                radius: Tokens.radiusControl
              })
              .alignItems(HorizontalAlign.Center)
            }, (cell: ResolvedCellItem, index: number) => cell.id + ':' + String(index) + ':' + cell.value)
          }
        }
        .scrollable(ScrollDirection.Horizontal)
        .scrollBar(BarState.Off)
        .width('100%')
      }
      if (this.resolved().caption) {
        Text(this.resolved().caption)
          .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('assistant.v14.cell_strip')
  }
}

/** UI v14 `matrix_grid`: 2D tiled matrix with optional row/column labels and `$expr` bindings. */
@ComponentV2
export struct AssistantMatrixGridView {
  @Require @Param model: ExtensionPresentation;
  @Require @Param item: ExtensionViewRecord;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private resolved(): ResolvedMatrixGrid {
    const _rev = this.model.dataModelRevision || 0;
    return resolveMatrixGrid(this.item, currentDataModel(this.model));
  }

  private rowIndices(grid: ResolvedMatrixGrid): number[] {
    const count = Math.ceil(grid.cells.length / grid.columns);
    const out: number[] = [];
    for (let r = 0; r < count; r++) out.push(r);
    return out;
  }

  private rowCells(grid: ResolvedMatrixGrid, rowIndex: number): ResolvedCellItem[] {
    const start = rowIndex * grid.columns;
    return grid.cells.slice(start, start + grid.columns);
  }

  build() {
    Column({ space: Tokens.fine }) {
      if (this.resolved().title) {
        Text(this.resolved().title)
          .fontSize(Tokens.typeSize('secondary', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .width('100%')
      }
      Scroll() {
        Column({ space: 4 }) {
          if (this.resolved().colLabels.length > 0) {
            Row({ space: 4 }) {
              if (this.resolved().rowLabels.length > 0) {
                Blank().width(56)
              }
              ForEach(this.resolved().colLabels, (colLabel: string) => {
                Text(colLabel)
                  .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .fontWeight(FontWeight.Medium)
                  .textAlign(TextAlign.Center)
                  .width(64)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }, (colLabel: string, index: number) => 'col:' + String(index) + ':' + colLabel)
            }
          }
          ForEach(this.rowIndices(this.resolved()), (rowIdx: number) => {
            Row({ space: 4 }) {
              if (this.resolved().rowLabels.length > 0) {
                Text(rowIdx < this.resolved().rowLabels.length ? this.resolved().rowLabels[rowIdx] : '')
                  .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                  .minFontScale(Tokens.typeMinScale('caption'))
                  .maxFontScale(Tokens.typeMaxScale('caption'))
                  .fontColor(Colors.secondary)
                  .fontWeight(FontWeight.Medium)
                  .width(56)
                  .maxLines(1)
                  .textOverflow({ overflow: TextOverflow.Ellipsis })
              }
              ForEach(this.rowCells(this.resolved(), rowIdx), (cell: ResolvedCellItem) => {
                Column({ space: 2 }) {
                  Text(cell.label)
                    .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
                    .minFontScale(Tokens.typeMinScale('caption'))
                    .maxFontScale(Tokens.typeMaxScale('caption'))
                    .fontWeight(cell.active ? FontWeight.Medium : FontWeight.Normal)
                    .fontColor(Colors.ink)
                    .maxLines(1)
                    .textOverflow({ overflow: TextOverflow.Ellipsis })
                  if (cell.value) {
                    Text(cell.value)
                      .fontSize(Tokens.typeSize('badge', this.compact || this.env.isCompactSlab))
                      .minFontScale(Tokens.typeMinScale('badge'))
                      .maxFontScale(Tokens.typeMaxScale('badge'))
                      .fontFeature(Tokens.tabularNumerals)
                      .fontColor(resolveV14SemanticHex(cell.tone, cell.color, this.env.dark))
                      .maxLines(1)
                  }
                }
                .width(64)
                .padding({ left: 4, right: 4, top: 6, bottom: 6 })
                .backgroundColor(cell.active ? resolveV14SemanticWashHex(cell.tone, cell.color, this.env.dark) : Colors.control)
                .borderRadius(Tokens.radiusControl)
                .border({
                  width: cell.active ? 1 : PhoneStyle.surfaceEdgeWidth(0.5),
                  color: cell.active ? resolveV14SemanticHex(cell.tone, cell.color, this.env.dark) : Colors.hairlineGlass,
                  radius: Tokens.radiusControl
                })
                .alignItems(HorizontalAlign.Center)
              }, (cell: ResolvedCellItem, cIdx: number) => cell.id + ':' + String(rowIdx) + ':' + String(cIdx) + ':' + cell.value)
            }
            .alignItems(VerticalAlign.Center)
          }, (rowIdx: number) => 'row:' + String(rowIdx))
        }
        .alignItems(HorizontalAlign.Start)
      }
      .scrollable(ScrollDirection.Horizontal)
      .scrollBar(BarState.Off)
      .width('100%')
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('assistant.v14.matrix_grid')
  }
}

/** UI v14 `diagram`: ArkUI native `Canvas` renderer restricted to the 6 allowlisted vector kinds. */
@ComponentV2
export struct AssistantDiagramView {
  @Require @Param model: ExtensionPresentation;
  @Require @Param item: ExtensionViewRecord;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private settings: RenderingContextSettings = new RenderingContextSettings(true);
  private ctx: CanvasRenderingContext2D = new CanvasRenderingContext2D(this.settings);
  private canvasReady: boolean = false;

  private resolved(): ResolvedDiagram {
    const _rev = this.model.dataModelRevision || 0;
    return resolveDiagram(this.item, currentDataModel(this.model));
  }

  @Monitor('model.dataModelRevision', 'item', 'env.dark')
  redrawOnStateChange(): void {
    if (this.canvasReady) {
      this.drawDiagram();
    }
  }

  private drawRoundedRect(x: number, y: number, w: number, h: number, r: number): void {
    const radius = Math.max(0, Math.min(r, w / 2, h / 2));
    this.ctx.beginPath();
    this.ctx.moveTo(x + radius, y);
    this.ctx.lineTo(x + w - radius, y);
    this.ctx.quadraticCurveTo(x + w, y, x + w, y + radius);
    this.ctx.lineTo(x + w, y + h - radius);
    this.ctx.quadraticCurveTo(x + w, y + h, x + w - radius, y + h);
    this.ctx.lineTo(x + radius, y + h);
    this.ctx.quadraticCurveTo(x, y + h, x, y + h - radius);
    this.ctx.lineTo(x, y + radius);
    this.ctx.quadraticCurveTo(x, y, x + radius, y);
    this.ctx.closePath();
  }

  private traceSvgPath(commands: SvgPathCommand[]): void {
    this.ctx.beginPath();
    let cx = 0;
    let cy = 0;
    for (let i = 0; i < commands.length; i++) {
      const c = commands[i];
      const a = c.args;
      if ((c.cmd === 'M' || c.cmd === 'm') && a.length >= 2) {
        cx = c.cmd === 'm' ? cx + a[0] : a[0];
        cy = c.cmd === 'm' ? cy + a[1] : a[1];
        this.ctx.moveTo(cx, cy);
      } else if ((c.cmd === 'L' || c.cmd === 'l') && a.length >= 2) {
        for (let k = 0; k + 1 < a.length; k += 2) {
          cx = c.cmd === 'l' ? cx + a[k] : a[k];
          cy = c.cmd === 'l' ? cy + a[k + 1] : a[k + 1];
          this.ctx.lineTo(cx, cy);
        }
      } else if ((c.cmd === 'H' || c.cmd === 'h') && a.length >= 1) {
        cx = c.cmd === 'h' ? cx + a[0] : a[0];
        this.ctx.lineTo(cx, cy);
      } else if ((c.cmd === 'V' || c.cmd === 'v') && a.length >= 1) {
        cy = c.cmd === 'v' ? cy + a[0] : a[0];
        this.ctx.lineTo(cx, cy);
      } else if ((c.cmd === 'Q' || c.cmd === 'q') && a.length >= 4) {
        const qx = c.cmd === 'q' ? cx + a[0] : a[0];
        const qy = c.cmd === 'q' ? cy + a[1] : a[1];
        cx = c.cmd === 'q' ? cx + a[2] : a[2];
        cy = c.cmd === 'q' ? cy + a[3] : a[3];
        this.ctx.quadraticCurveTo(qx, qy, cx, cy);
      } else if ((c.cmd === 'C' || c.cmd === 'c') && a.length >= 6) {
        const x1 = c.cmd === 'c' ? cx + a[0] : a[0];
        const y1 = c.cmd === 'c' ? cy + a[1] : a[1];
        const x2 = c.cmd === 'c' ? cx + a[2] : a[2];
        const y2 = c.cmd === 'c' ? cy + a[3] : a[3];
        cx = c.cmd === 'c' ? cx + a[4] : a[4];
        cy = c.cmd === 'c' ? cy + a[5] : a[5];
        this.ctx.bezierCurveTo(x1, y1, x2, y2, cx, cy);
      } else if (c.cmd === 'Z' || c.cmd === 'z') {
        this.ctx.closePath();
      }
    }
  }

  private drawNodes(nodes: ResolvedDiagramNode[], dark: boolean): void {
    for (let i = 0; i < nodes.length; i++) {
      const node = nodes[i];
      this.ctx.save();
      this.ctx.globalAlpha = node.opacity;
      const hasFill = !!(node.fillTone || node.fillColor);
      const hasStroke = !!(node.strokeTone || node.strokeColor);
      const fillHex = resolveV14SemanticHex(node.fillTone, node.fillColor, dark);
      const strokeHex = resolveV14SemanticHex(node.strokeTone, node.strokeColor, dark);
      if (hasFill) this.ctx.fillStyle = fillHex;
      if (hasStroke) {
        this.ctx.strokeStyle = strokeHex;
        this.ctx.lineWidth = node.strokeWidth > 0 ? node.strokeWidth : 1;
      }

      if (node.kind === 'group') {
        this.ctx.translate(node.x, node.y);
        this.drawNodes(node.children, dark);
      } else if (node.kind === 'rect') {
        if (node.rx > 0) {
          this.drawRoundedRect(node.x, node.y, node.w, node.h, node.rx);
          if (hasFill) this.ctx.fill();
          if (hasStroke) this.ctx.stroke();
        } else {
          if (hasFill) this.ctx.fillRect(node.x, node.y, node.w, node.h);
          if (hasStroke) this.ctx.strokeRect(node.x, node.y, node.w, node.h);
        }
      } else if (node.kind === 'circle') {
        this.ctx.beginPath();
        this.ctx.arc(node.x, node.y, node.r, 0, Math.PI * 2);
        if (hasFill) this.ctx.fill();
        if (hasStroke) this.ctx.stroke();
      } else if (node.kind === 'line') {
        this.ctx.beginPath();
        this.ctx.moveTo(node.x, node.y);
        this.ctx.lineTo(node.x2, node.y2);
        if (!hasStroke) {
          this.ctx.strokeStyle = resolveV14CanvasStrokeHex(dark);
          this.ctx.lineWidth = node.strokeWidth > 0 ? node.strokeWidth : 1;
        }
        this.ctx.stroke();
      } else if (node.kind === 'path' && node.d) {
        this.traceSvgPath(parseSafeSvgPath(node.d));
        if (hasFill) this.ctx.fill();
        if (hasStroke) this.ctx.stroke();
      } else if (node.kind === 'text' && node.text) {
        this.ctx.font = '11px sans-serif';
        this.ctx.fillStyle = hasFill ? fillHex : resolveV14CanvasInkHex(dark);
        this.ctx.textAlign = node.textAnchor === 'middle' ? 'center' : node.textAnchor === 'end' ? 'right' : 'left';
        this.ctx.fillText(node.text, node.x, node.y);
      }
      this.ctx.restore();
    }
  }

  private drawDiagram(): void {
    const diagram = this.resolved();
    const width = this.ctx.width;
    const height = this.ctx.height;
    if (width <= 0 || height <= 0) return;
    this.ctx.clearRect(0, 0, width, height);
    const scaleX = width / diagram.viewBoxW;
    const scaleY = height / diagram.viewBoxH;
    const scale = Math.min(scaleX, scaleY);
    const offsetX = (width - diagram.viewBoxW * scale) / 2 - diagram.viewBoxX * scale;
    const offsetY = (height - diagram.viewBoxH * scale) / 2 - diagram.viewBoxY * scale;
    this.ctx.save();
    this.ctx.translate(offsetX, offsetY);
    this.ctx.scale(scale, scale);
    this.drawNodes(diagram.nodes, this.env.dark);
    this.ctx.restore();
  }

  build() {
    Column({ space: Tokens.fine }) {
      Canvas(this.ctx)
        .width('100%')
        .aspectRatio(this.resolved().aspectRatio)
        .constraintSize({ minHeight: 56, maxHeight: 320 })
        .backgroundColor(Colors.control)
        .borderRadius(Tokens.radiusControl)
        .accessibilityText(this.resolved().alt)
        .onReady((): void => {
          this.canvasReady = true;
          this.drawDiagram();
        })
        .id('assistant.v14.diagram.canvas')
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('assistant.v14.diagram')
  }
}

/** UI v14 `formula`: structured math/compute formula renderer with live `$expr` substitution. */
@ComponentV2
export struct AssistantFormulaView {
  @Require @Param model: ExtensionPresentation;
  @Require @Param item: ExtensionViewRecord;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private resolved(): ResolvedFormula {
    const _rev = this.model.dataModelRevision || 0;
    return resolveFormula(this.item, currentDataModel(this.model));
  }

  @Builder
  private renderTerm(term: ResolvedFormulaTerm) {
    if (term.kind === 'fraction') {
      Column({ space: 2 }) {
        Row({ space: 4 }) {
          ForEach(term.num, (child: ResolvedFormulaTerm) => {
            this.renderLeafTerm(child)
          }, (child: ResolvedFormulaTerm, idx: number) => 'num:' + String(idx) + ':' + child.text)
        }
        .alignItems(VerticalAlign.Center)
        Divider().strokeWidth(1).color(Colors.secondary).width('100%')
        Row({ space: 4 }) {
          ForEach(term.den, (child: ResolvedFormulaTerm) => {
            this.renderLeafTerm(child)
          }, (child: ResolvedFormulaTerm, idx: number) => 'den:' + String(idx) + ':' + child.text)
        }
        .alignItems(VerticalAlign.Center)
      }
      .alignItems(HorizontalAlign.Center)
      .padding({ left: 6, right: 6 })
    } else if (term.kind === 'group') {
      Row({ space: 4 }) {
        ForEach(term.children, (child: ResolvedFormulaTerm) => {
          this.renderLeafTerm(child)
        }, (child: ResolvedFormulaTerm, idx: number) => 'grp:' + String(idx) + ':' + child.text)
      }
      .alignItems(VerticalAlign.Center)
    } else {
      this.renderLeafTerm(term)
    }
  }

  @Builder
  private renderLeafTerm(term: ResolvedFormulaTerm) {
    Row({ space: 1 }) {
      Text(term.text)
        .fontSize(Tokens.typeSize(term.kind === 'value' ? 'secondary' : 'bodyUi', this.compact || this.env.isCompactSlab))
        .minFontScale(Tokens.typeMinScale('secondary'))
        .maxFontScale(Tokens.typeMaxScale('secondary'))
        .fontWeight(term.kind === 'value' || term.kind === 'symbol' ? FontWeight.Medium : FontWeight.Normal)
        .fontFeature(Tokens.tabularNumerals)
        .fontColor(
          term.tone || term.color
            ? resolveV14SemanticHex(term.tone, term.color, this.env.dark)
            : (term.kind === 'op' ? Colors.secondary : Colors.ink)
        )
      if (term.sub) {
        Text(term.sub)
          .fontSize(Tokens.typeSize('caption', true))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .margin({ top: 6 })
      }
      if (term.sup) {
        Text(term.sup)
          .fontSize(Tokens.typeSize('caption', true))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .margin({ bottom: 6 })
      }
    }
    .padding(term.kind === 'value' ? { left: 6, right: 6, top: 2, bottom: 2 } : 0)
    .backgroundColor(term.kind === 'value' ? resolveV14SemanticWashHex(term.tone, term.color, this.env.dark) : Color.Transparent)
    .borderRadius(term.kind === 'value' ? 6 : 0)
    .alignItems(VerticalAlign.Center)
  }

  build() {
    Column({ space: Tokens.fine }) {
      if (this.resolved().title) {
        Text(this.resolved().title)
          .fontSize(Tokens.typeSize('secondary', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('secondary'))
          .maxFontScale(Tokens.typeMaxScale('secondary'))
          .fontWeight(FontWeight.Medium)
          .fontColor(Colors.ink)
          .width('100%')
      }
      Scroll() {
        Row({ space: 6 }) {
          ForEach(this.resolved().terms, (term: ResolvedFormulaTerm) => {
            this.renderTerm(term)
          }, (term: ResolvedFormulaTerm, idx: number) => 'term:' + String(idx) + ':' + term.kind + ':' + term.text)
        }
        .alignItems(VerticalAlign.Center)
        .padding({ left: Tokens.spaceS, right: Tokens.spaceS, top: Tokens.spaceS, bottom: Tokens.spaceS })
      }
      .scrollable(ScrollDirection.Horizontal)
      .scrollBar(BarState.Off)
      .width('100%')
      .backgroundColor(Colors.control)
      .borderRadius(Tokens.radiusControl)
      if (this.resolved().caption) {
        Text(this.resolved().caption)
          .fontSize(Tokens.typeSize('caption', this.compact || this.env.isCompactSlab))
          .minFontScale(Tokens.typeMinScale('caption'))
          .maxFontScale(Tokens.typeMaxScale('caption'))
          .fontColor(Colors.secondary)
          .width('100%')
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('assistant.v14.formula')
  }
}

/** UI v14 `control_bar`: zero-roundtrip local reactive `pills` and `slider` bound directly to `View.model`. */
@ComponentV2
export struct AssistantControlBarView {
  @Require @Param model: ExtensionPresentation;
  @Require @Param item: ExtensionViewRecord;
  @Param compact: boolean = false;
  @Local private env: NativeEnvironment = nativeEnvironment;

  private resolved(): ResolvedControlBar | undefined {
    return resolveControlBar(this.item);
  }

  private currentValue(bind: string): Object | undefined {
    const _rev = this.model.dataModelRevision || 0;
    const data = currentDataModel(this.model);
    return data[bind];
  }

  private currentNumeric(bar: ResolvedControlBar): number {
    const cur = this.currentValue(bar.bind);
    if (typeof cur === 'number' && Number.isFinite(cur as number)) {
      return Math.max(bar.min, Math.min(bar.max, cur as number));
    }
    return bar.min;
  }

  private optionSelected(bar: ResolvedControlBar, opt: ResolvedControlBarOption): boolean {
    const cur = this.currentValue(bar.bind);
    return cur === opt.value;
  }

  private selectValue(bind: string, value: string | number | boolean): void {
    Haptics.selection();
    this.model.setDataModelValue?.(bind, value as Object);
  }

  build() {
    Column({ space: Tokens.fine }) {
      if (this.resolved()) {
        if (this.resolved()!.label) {
          Row({ space: Tokens.gap }) {
            Text(this.resolved()!.label)
              .fontSize(Tokens.typeSize('secondary', this.compact || this.env.isCompactSlab))
              .minFontScale(Tokens.typeMinScale('secondary'))
              .maxFontScale(Tokens.typeMaxScale('secondary'))
              .fontWeight(FontWeight.Medium)
              .fontColor(Colors.ink)
              .layoutWeight(1)
            if (this.resolved()!.kind === 'slider') {
              Text(String(this.currentNumeric(this.resolved()!)) + (this.resolved()!.unit ? ' ' + this.resolved()!.unit : ''))
                .fontSize(Tokens.typeSize('secondary', this.compact || this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('secondary'))
                .maxFontScale(Tokens.typeMaxScale('secondary'))
                .fontFeature(Tokens.tabularNumerals)
                .fontWeight(FontWeight.Medium)
                .fontColor(Colors.link)
            }
          }
          .width('100%')
        }
        if (this.resolved()!.kind === 'pills') {
          Flex({
            wrap: FlexWrap.Wrap,
            alignItems: ItemAlign.Center,
            alignContent: FlexAlign.Center,
            space: { main: LengthMetrics.vp(Tokens.fine), cross: LengthMetrics.vp(Tokens.fine) }
          }) {
            ForEach(this.resolved()!.options, (opt: ResolvedControlBarOption) => {
              Button(opt.label, {
                buttonStyle: this.optionSelected(this.resolved()!, opt) ? ButtonStyleMode.EMPHASIZED : ButtonStyleMode.NORMAL
              })
                .fontSize(Tokens.typeSize('buttonSecondary', this.compact || this.env.isCompactSlab))
                .minFontScale(Tokens.typeMinScale('buttonSecondary'))
                .maxFontScale(Tokens.typeMaxScale('buttonSecondary'))
                .constraintSize({ minHeight: 36 })
                .padding({ left: Tokens.spaceM, right: Tokens.spaceM, top: 6, bottom: 6 })
                .onClick((): void => {
                  this.selectValue(this.resolved()!.bind, opt.value);
                })
            }, (opt: ResolvedControlBarOption, idx: number) => String(idx) + ':' + opt.label + ':' + String(opt.value))
          }
          .width('100%')
        } else if (this.resolved()!.kind === 'slider') {
          Slider({
            value: this.currentNumeric(this.resolved()!),
            min: this.resolved()!.min,
            max: this.resolved()!.max,
            step: this.resolved()!.step
          })
            .width('100%')
            .onChange((val: number): void => {
              this.selectValue(this.resolved()!.bind, val);
            })
        }
      }
    }
    .width('100%')
    .alignItems(HorizontalAlign.Start)
    .id('assistant.v14.control_bar')
  }
}
