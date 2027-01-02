import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import { projectGraphLayoutOrFallback } from './CoreProjections.ts';
import type { GraphComponent, GraphEdge, GraphFrame, GraphPoint, GraphRenderLayout } from './ViewGraphRender.ts';

const layouts = new BackgroundProjection();

export function bindGraphLayoutCore(worker: ProjectionWorker | undefined): void { layouts.bind(worker); }
export function clearGraphLayoutCore(): void { layouts.clear(); }

// Only topology affects placement. Never retain actions, links or edge labels in the task or cache.
function snapshot(graph: GraphComponent, override: string[] | undefined): string {
  const edges = graph.edges || [], folded = override || graph.folded || [];
  if (!graph.nodes.length || graph.nodes.length > 300 || edges.length > 600 || folded.length > 300 ||
    (graph.layout !== undefined && graph.layout !== 'tree' && graph.layout !== 'layered') ||
    (graph.direction !== undefined && graph.direction !== 'right' && graph.direction !== 'down')) return '';
  let remaining = 32768;
  const nodes: Record<string, string>[] = [], pairs: Record<string, string>[] = [], folds: string[] = [];
  for (const node of graph.nodes) {
    if (typeof node.id !== 'string' || !node.id || node.id.length > 256 ||
      (node.group !== undefined && (typeof node.group !== 'string' || node.group.length > 120))) return '';
    const group = node.group || '';
    remaining -= node.id.length + group.length;
    if (remaining < 0) return '';
    nodes.push({ 'id': node.id, 'group': group });
  }
  for (const edge of edges) {
    if (typeof edge.from !== 'string' || typeof edge.to !== 'string') return '';
    remaining -= edge.from.length + edge.to.length;
    if (remaining < 0) return '';
    pairs.push({ 'from': edge.from, 'to': edge.to });
  }
  for (const id of folded) {
    if (typeof id !== 'string' || id.length > 256) return '';
    remaining -= id.length;
    if (remaining < 0) return '';
    folds.push(id);
  }
  const request: Record<string, Object> = { 'nodes': nodes, 'edges': pairs, 'folded': folds,
    'layout': graph.layout || 'tree', 'direction': graph.direction || 'right' };
  return JSON.stringify(request);
}

// Rust writes the ID maps in sorted order, coordinates as doubles and depths/counts as integers.
// Encode the cold answer exactly, including numeric-looking and prototype-named keys. A duplicate
// key, changed coordinate or any other wire difference must fail admission before JSON.parse.
function coordinate(n: number): string { return Number.isInteger(n) ? `${n}.0` : String(n); }
function pair(x: number, y: number): string { return `[${coordinate(x)},${coordinate(y)}]`; }

function encoding(local: GraphRenderLayout): string {
  const at: string[] = [], depth: string[] = [], folds: string[] = [];
  for (const id of local.order.slice().sort()) {
    const point = local.at.get(id);
    if (!point) return '';
    const key = JSON.stringify(id) + ':';
    at.push(key + pair(point.x, point.y));
    depth.push(key + String(local.depth.get(id)));
    if (local.folds.has(id)) folds.push(key + String(local.folds.get(id)));
  }
  const edges = local.edges.map((edge: GraphEdge): string[] => [edge.from, edge.to]);
  return `{"at":{${at.join(',')}},"size":${pair(local.width, local.height)},"edges":${JSON.stringify(edges)},` +
    `"order":${JSON.stringify(local.order)},"depth":{${depth.join(',')}},"folds":{${folds.join(',')}},` +
    `"frames":${JSON.stringify(local.frames)}}`;
}

interface LayoutReply {
  at: Record<string, number[]>;
  size: number[];
  edges: string[][];
  order: string[];
  depth: Record<string, number>;
  folds: Record<string, number>;
  frames: GraphFrame[];
}

function validPair(value: number[]): boolean {
  return Array.isArray(value) && value.length === 2 && value.every((n: number): boolean => Number.isFinite(n) && n >= 0);
}

function decode(raw: string, graph: GraphComponent): GraphRenderLayout | undefined {
  const result = JSON.parse(raw) as LayoutReply;
  const order = result.order;
  if (!validPair(result.size) || !Array.isArray(order) || !order.length || order.length > graph.nodes.length ||
    Object.keys(result.at).length !== order.length || Object.keys(result.depth).length !== order.length) return undefined;
  const at = new Map<string, GraphPoint>(), depth = new Map<string, number>(), folds = new Map<string, number>();
  for (const id of order) {
    const point = result.at[id], level = result.depth[id];
    if (typeof id !== 'string' || at.has(id) || !validPair(point) || point[0] >= result.size[0] || point[1] >= result.size[1] ||
      !Number.isSafeInteger(level) || level < 0 || level >= order.length) return undefined;
    at.set(id, { x: point[0], y: point[1] });
    depth.set(id, level);
    if (Object.prototype.hasOwnProperty.call(result.folds, id)) {
      const count = result.folds[id];
      if (!Number.isSafeInteger(count) || count < 0 || count > graph.nodes.length) return undefined;
      folds.set(id, count);
    }
  }
  // Drawn edges are an ordered subsequence. Always use this view's objects, even on a cache hit.
  const edges: GraphEdge[] = [];
  for (const edge of graph.edges || []) {
    const next = result.edges[edges.length];
    if (next && next[0] === edge.from && next[1] === edge.to) edges.push(edge);
  }
  if (edges.length !== result.edges.length || folds.size !== Object.keys(result.folds).length) return undefined;
  return { at, width: result.size[0], height: result.size[1], edges, order, depth, folds, frames: result.frames };
}

export function projectedGraphLayout(graph: GraphComponent, override: string[] | undefined,
  pureTS: () => GraphRenderLayout): GraphRenderLayout {
  if (!layouts.enabled) return pureTS();
  const input = snapshot(graph, override);
  if (!input || input.length > 65536) return pureTS();
  return projectGraphLayoutOrFallback(input, (raw: string) => decode(raw, graph), (): GraphRenderLayout => {
    const local = pureTS();
    if (layouts.canSubmit) layouts.read(input, encoding(local));
    return local;
  }, layouts);
}
