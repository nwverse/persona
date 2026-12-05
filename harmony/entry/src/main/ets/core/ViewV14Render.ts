/**
 * Pure TypeScript/ArkTS rendering & layout helpers for UI v14's 5 native primitives:
 * `cell_strip`, `matrix_grid`, `diagram`, `formula`, `control_bar`.
 *
 * Zero ArkUI imports so HarmonyOS host unit tests verify every evaluation, clamping,
 * SVG-path allowlist command, and Canvas draw primitive directly.
 */

import {
  resolveBindableBoolean,
  resolveBindableColor,
  resolveBindableNumber,
  resolveBindableString,
  resolveBindableTone
} from './ViewExpr.ts';

export const DIAGRAM_ALLOWED_KINDS: readonly string[] = ['rect', 'circle', 'line', 'path', 'text', 'group'];
const DIAGRAM_KIND_SET: Set<string> = new Set<string>(DIAGRAM_ALLOWED_KINDS);
const DIAGRAM_MAX_NODES: number = 128;
const DIAGRAM_MAX_DEPTH: number = 8;
const DIAGRAM_MAX_PATH_LEN: number = 4096;

export interface ResolvedCellItem {
  readonly id: string;
  readonly label: string;
  readonly value: string;
  readonly tone: string;
  readonly color: string;
  readonly active: boolean;
  readonly widthRatio: number;
}

export interface ResolvedCellStrip {
  readonly title: string;
  readonly caption: string;
  readonly cells: ResolvedCellItem[];
}

export interface ResolvedMatrixGrid {
  readonly title: string;
  readonly columns: number;
  readonly rowLabels: string[];
  readonly colLabels: string[];
  readonly cells: ResolvedCellItem[];
}

export interface ResolvedDiagramNode {
  readonly kind: string;
  readonly x: number;
  readonly y: number;
  readonly x2: number;
  readonly y2: number;
  readonly w: number;
  readonly h: number;
  readonly r: number;
  readonly rx: number;
  readonly d: string;
  readonly text: string;
  readonly textAnchor: string;
  readonly fillTone: string;
  readonly fillColor: string;
  readonly strokeTone: string;
  readonly strokeColor: string;
  readonly strokeWidth: number;
  readonly opacity: number;
  readonly children: ResolvedDiagramNode[];
}

export interface ResolvedDiagram {
  readonly alt: string;
  readonly viewBoxX: number;
  readonly viewBoxY: number;
  readonly viewBoxW: number;
  readonly viewBoxH: number;
  readonly aspectRatio: number;
  readonly nodes: ResolvedDiagramNode[];
}

export interface ResolvedFormulaTerm {
  readonly kind: string;
  readonly text: string;
  readonly sub: string;
  readonly sup: string;
  readonly tone: string;
  readonly color: string;
  readonly num: ResolvedFormulaTerm[];
  readonly den: ResolvedFormulaTerm[];
  readonly children: ResolvedFormulaTerm[];
}

export interface ResolvedFormula {
  readonly title: string;
  readonly caption: string;
  readonly terms: ResolvedFormulaTerm[];
}

export interface ResolvedControlBarOption {
  readonly label: string;
  readonly value: string | number | boolean;
}

export interface ResolvedControlBar {
  readonly kind: 'pills' | 'slider';
  readonly label: string;
  readonly bind: string;
  readonly options: ResolvedControlBarOption[];
  readonly min: number;
  readonly max: number;
  readonly step: number;
  readonly unit: string;
}

export interface SvgPathCommand {
  readonly cmd: string;
  readonly args: number[];
}

function asRecord(value: Object | null | undefined): Record<string, Object> | undefined {
  if (value === null || value === undefined || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function asArray(value: Object | null | undefined): Object[] {
  return Array.isArray(value) ? value as Object[] : [];
}

function textVal(rec: Record<string, Object>, key: string, fallback: string = ''): string {
  const v = rec[key];
  return typeof v === 'string' ? v as string : fallback;
}

function numVal(rec: Record<string, Object>, key: string, fallback: number = 0): number {
  const v = rec[key];
  return typeof v === 'number' && Number.isFinite(v as number) ? v as number : fallback;
}

/** Semantic hex colors for ArkUI Canvas / Shape rendering matching HarmonyOS `Colors` light & dark themes. */
export function resolveV14SemanticHex(tone: string, color: string, dark: boolean): string {
  if (tone === 'positive') return dark ? '#30D158' : '#1D7A4C';
  if (tone === 'caution') return dark ? '#FFB224' : '#9B5500';
  if (tone === 'danger') return dark ? '#FF6369' : '#BA1A1A';
  if (tone === 'accent') return dark ? '#0A84FF' : '#007AFF';
  if (tone === 'neutral') return dark ? '#ACACB3' : '#62636C';

  if (color === 'blue') return dark ? '#4C88FF' : '#0064C8';
  if (color === 'green') return dark ? '#30D158' : '#1D7A4C';
  if (color === 'amber' || color === 'orange') return dark ? '#FFB224' : '#D97706';
  if (color === 'red') return dark ? '#FF6369' : '#BA1A1A';
  if (color === 'purple' || color === 'indigo') return dark ? '#9C94FF' : '#5B4FD6';
  if (color === 'teal' || color === 'cyan') return dark ? '#2A9798' : '#27747F';
  if (color === 'pink') return dark ? '#FF6B9A' : '#D6336C';
  if (color === 'gray') return dark ? '#636366' : '#8E8E93';
  return dark ? '#ACACB3' : '#62636C';
}

export function resolveV14CanvasStrokeHex(dark: boolean): string {
  return dark ? '#ACACB3' : '#62636C';
}

export function resolveV14CanvasInkHex(dark: boolean): string {
  return dark ? '#F5F5F7' : '#19191D';
}

export function resolveV14SemanticWashHex(tone: string, color: string, dark: boolean): string {
  if (tone === 'positive' || color === 'green') return dark ? 'rgba(48,209,88,0.20)' : 'rgba(29,122,76,0.14)';
  if (tone === 'caution' || color === 'amber' || color === 'orange') return dark ? 'rgba(255,178,36,0.20)' : 'rgba(217,119,6,0.14)';
  if (tone === 'danger' || color === 'red') return dark ? 'rgba(255,99,105,0.20)' : 'rgba(186,26,26,0.14)';
  if (tone === 'accent' || color === 'blue') return dark ? 'rgba(76,136,255,0.22)' : 'rgba(0,100,200,0.14)';
  if (color === 'purple' || color === 'indigo') return dark ? 'rgba(156,148,255,0.20)' : 'rgba(91,79,214,0.14)';
  if (color === 'teal' || color === 'cyan') return dark ? 'rgba(42,151,152,0.20)' : 'rgba(39,116,127,0.14)';
  if (color === 'pink') return dark ? 'rgba(255,107,154,0.20)' : 'rgba(214,51,108,0.14)';
  return dark ? 'rgba(142,142,147,0.20)' : 'rgba(142,142,147,0.14)';
}

function resolveCellItem(raw: Object, index: number, model: Record<string, Object>): ResolvedCellItem {
  const rec = asRecord(raw) || {};
  const id = textVal(rec, 'id', 'cell-' + String(index));
  const label = resolveBindableString(rec['label'], model, '');
  const value = resolveBindableString(rec['value'], model, '');
  const tone = resolveBindableTone(rec['tone'], model, '');
  const color = resolveBindableColor(rec['color'], model, '');
  const active = resolveBindableBoolean(rec['active'], model, false);
  const rawRatio = resolveBindableNumber(rec['width_ratio'], model, 0);
  const widthRatio = rawRatio > 0 ? Math.max(0.05, Math.min(1, rawRatio)) : 0;
  return {
    id: id,
    label: label,
    value: value,
    tone: tone,
    color: color,
    active: active,
    widthRatio: widthRatio
  };
}

export function resolveCellStrip(item: Record<string, Object>, model: Record<string, Object>): ResolvedCellStrip {
  const rawCells = asArray(item['cells']).slice(0, 64);
  const cells: ResolvedCellItem[] = [];
  for (let i = 0; i < rawCells.length; i++) {
    cells.push(resolveCellItem(rawCells[i], i, model));
  }
  return {
    title: resolveBindableString(item['title'], model, ''),
    caption: resolveBindableString(item['caption'], model, ''),
    cells: cells
  };
}

export function resolveMatrixGrid(item: Record<string, Object>, model: Record<string, Object>): ResolvedMatrixGrid {
  const rawCols = Math.trunc(numVal(item, 'columns', 1));
  const columns = Math.max(1, Math.min(16, rawCols));
  const rowLabels: string[] = [];
  const rawRowLabels = asArray(item['row_labels']).slice(0, 16);
  for (let i = 0; i < rawRowLabels.length; i++) {
    rowLabels.push(resolveBindableString(rawRowLabels[i], model, ''));
  }
  const colLabels: string[] = [];
  const rawColLabels = asArray(item['col_labels']).slice(0, 16);
  for (let i = 0; i < rawColLabels.length; i++) {
    colLabels.push(resolveBindableString(rawColLabels[i], model, ''));
  }
  const rawCells = asArray(item['cells']).slice(0, 256);
  const cells: ResolvedCellItem[] = [];
  for (let i = 0; i < rawCells.length; i++) {
    cells.push(resolveCellItem(rawCells[i], i, model));
  }
  return {
    title: resolveBindableString(item['title'], model, ''),
    columns: columns,
    rowLabels: rowLabels,
    colLabels: colLabels,
    cells: cells
  };
}

function resolveDiagramNodeList(
  rawNodes: Object[],
  model: Record<string, Object>,
  depth: number,
  counter: { count: number }
): ResolvedDiagramNode[] {
  if (depth > DIAGRAM_MAX_DEPTH) return [];
  const out: ResolvedDiagramNode[] = [];
  for (let i = 0; i < rawNodes.length && counter.count < DIAGRAM_MAX_NODES; i++) {
    const rec = asRecord(rawNodes[i]);
    if (!rec) continue;
    const kind = textVal(rec, 'kind');
    if (!DIAGRAM_KIND_SET.has(kind)) continue;
    counter.count++;
    const rawD = textVal(rec, 'd');
    const safeD = rawD.length <= DIAGRAM_MAX_PATH_LEN ? rawD : '';
    const anchor = textVal(rec, 'text_anchor', 'start');
    const safeAnchor = anchor === 'middle' || anchor === 'end' ? anchor : 'start';
    const rawOpacity = resolveBindableNumber(rec['opacity'], model, 1);
    const opacity = Math.max(0, Math.min(1, rawOpacity));
    const rawStrokeW = resolveBindableNumber(rec['stroke_width'], model, 1);
    const strokeWidth = Math.max(0, Math.min(32, rawStrokeW));
    const children = kind === 'group'
      ? resolveDiagramNodeList(asArray(rec['children']).slice(0, 64), model, depth + 1, counter)
      : [];
    out.push({
      kind: kind,
      x: resolveBindableNumber(rec['x'], model, 0),
      y: resolveBindableNumber(rec['y'], model, 0),
      x2: resolveBindableNumber(rec['x2'], model, 0),
      y2: resolveBindableNumber(rec['y2'], model, 0),
      w: Math.max(0, resolveBindableNumber(rec['w'], model, 0)),
      h: Math.max(0, resolveBindableNumber(rec['h'], model, 0)),
      r: Math.max(0, resolveBindableNumber(rec['r'], model, 0)),
      rx: Math.max(0, resolveBindableNumber(rec['rx'], model, 0)),
      d: safeD,
      text: resolveBindableString(rec['text'], model, ''),
      textAnchor: safeAnchor,
      fillTone: resolveBindableTone(rec['fill_tone'], model, ''),
      fillColor: resolveBindableColor(rec['fill_color'], model, ''),
      strokeTone: resolveBindableTone(rec['stroke_tone'], model, ''),
      strokeColor: resolveBindableColor(rec['stroke_color'], model, ''),
      strokeWidth: strokeWidth,
      opacity: opacity,
      children: children
    });
  }
  return out;
}

export function resolveDiagram(item: Record<string, Object>, model: Record<string, Object>): ResolvedDiagram {
  const vb = asArray(item['view_box']);
  const x = vb.length === 4 && typeof vb[0] === 'number' && Number.isFinite(vb[0] as number) ? vb[0] as number : 0;
  const y = vb.length === 4 && typeof vb[1] === 'number' && Number.isFinite(vb[1] as number) ? vb[1] as number : 0;
  const rawW = vb.length === 4 && typeof vb[2] === 'number' && Number.isFinite(vb[2] as number) ? vb[2] as number : 320;
  const rawH = vb.length === 4 && typeof vb[3] === 'number' && Number.isFinite(vb[3] as number) ? vb[3] as number : 120;
  const w = rawW > 0 ? rawW : 320;
  const h = rawH > 0 ? rawH : 120;
  const aspect = textVal(item, 'aspect', '');
  let aspectRatio = w / h;
  if (aspect === 'square') aspectRatio = 1;
  else if (aspect === 'wide') aspectRatio = Math.max(16 / 9, w / h);
  else if (aspect === 'portrait') aspectRatio = 3 / 4;
  else if (aspect === 'landscape') aspectRatio = 4 / 3;
  const counter = { count: 0 };
  const nodes = resolveDiagramNodeList(asArray(item['nodes']).slice(0, DIAGRAM_MAX_NODES), model, 1, counter);
  return {
    alt: textVal(item, 'alt', ''),
    viewBoxX: x,
    viewBoxY: y,
    viewBoxW: w,
    viewBoxH: h,
    aspectRatio: Math.max(0.5, Math.min(6, aspectRatio)),
    nodes: nodes
  };
}

/**
 * Parses a safe subset of SVG path `d` commands (`M/m`, `L/l`, `H/h`, `V/v`, `C/c`, `Q/q`, `Z/z`)
 * for deterministic ArkUI `CanvasRenderingContext2D` drawing.
 */
export function parseSafeSvgPath(d: string): SvgPathCommand[] {
  if (!d || d.length > DIAGRAM_MAX_PATH_LEN) return [];
  const commands: SvgPathCommand[] = [];
  const tokenRe = /([MmLlHhVvCcQqZz])|([-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]?\d+)?)/g;
  let currentCmd = '';
  let currentArgs: number[] = [];
  let match: RegExpExecArray | null = tokenRe.exec(d);
  while (match !== null) {
    if (match[1]) {
      if (currentCmd) {
        commands.push({ cmd: currentCmd, args: currentArgs });
      }
      currentCmd = match[1];
      currentArgs = [];
    } else if (match[2] && currentCmd) {
      const n = Number(match[2]);
      if (Number.isFinite(n)) currentArgs.push(n);
    }
    match = tokenRe.exec(d);
  }
  if (currentCmd) {
    commands.push({ cmd: currentCmd, args: currentArgs });
  }
  return commands;
}

const FORMULA_ALLOWED_KINDS: Set<string> = new Set<string>(['symbol', 'op', 'value', 'fraction', 'group']);

function resolveFormulaTerms(rawTerms: Object[], model: Record<string, Object>, depth: number): ResolvedFormulaTerm[] {
  if (depth > 6) return [];
  const out: ResolvedFormulaTerm[] = [];
  for (let i = 0; i < rawTerms.length; i++) {
    const rec = asRecord(rawTerms[i]);
    if (!rec) continue;
    const kind = textVal(rec, 'kind');
    if (!FORMULA_ALLOWED_KINDS.has(kind)) continue;
    out.push({
      kind: kind,
      text: resolveBindableString(rec['text'], model, ''),
      sub: resolveBindableString(rec['sub'], model, ''),
      sup: resolveBindableString(rec['sup'], model, ''),
      tone: resolveBindableTone(rec['tone'], model, ''),
      color: resolveBindableColor(rec['color'], model, ''),
      num: kind === 'fraction' ? resolveFormulaTerms(asArray(rec['num']).slice(0, 16), model, depth + 1) : [],
      den: kind === 'fraction' ? resolveFormulaTerms(asArray(rec['den']).slice(0, 16), model, depth + 1) : [],
      children: kind === 'group' ? resolveFormulaTerms(asArray(rec['children']).slice(0, 16), model, depth + 1) : []
    });
  }
  return out;
}

export function resolveFormula(item: Record<string, Object>, model: Record<string, Object>): ResolvedFormula {
  return {
    title: resolveBindableString(item['title'], model, ''),
    caption: resolveBindableString(item['caption'], model, ''),
    terms: resolveFormulaTerms(asArray(item['terms']).slice(0, 32), model, 1)
  };
}

export function resolveControlBar(item: Record<string, Object>): ResolvedControlBar | undefined {
  const kind = textVal(item, 'kind');
  const bind = textVal(item, 'bind');
  if (!bind || (kind !== 'pills' && kind !== 'slider')) return undefined;
  const rawOptions = asArray(item['options']).slice(0, 8);
  const options: ResolvedControlBarOption[] = [];
  for (let i = 0; i < rawOptions.length; i++) {
    const rec = asRecord(rawOptions[i]);
    if (!rec) continue;
    const label = textVal(rec, 'label');
    const rawVal = rec['value'];
    if (!label) continue;
    if (typeof rawVal === 'string' || typeof rawVal === 'boolean' ||
      (typeof rawVal === 'number' && Number.isFinite(rawVal as number))) {
      options.push({ label: label, value: rawVal as string | number | boolean });
    }
  }
  const min = numVal(item, 'min', 0);
  const max = numVal(item, 'max', 100);
  const rawStep = numVal(item, 'step', 1);
  const step = rawStep > 0 ? rawStep : 1;
  return {
    kind: kind as 'pills' | 'slider',
    label: textVal(item, 'label', ''),
    bind: bind,
    options: options,
    min: min,
    max: max > min ? max : min + step,
    step: step,
    unit: textVal(item, 'unit', '')
  };
}
