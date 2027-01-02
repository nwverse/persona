import { BackgroundProjection } from './BackgroundProjection.ts';
import type { ProjectionWorker } from './BackgroundProjection.ts';
import type { ForwardFields, ForwardOrigin, ParsedForwardPrefix } from './ChatForwardWire.ts';
import { projectForwardOrFallback } from './CoreProjections.ts';

// A list of sent messages must not queue work behind a pending read or delay encoding a draft.
const prefixes = new BackgroundProjection();
const blocks = new BackgroundProjection();
const metadata = ['role', 'author', 'chat', 'project', 'machine', 'time'];

export function bindForwardCore(worker: ProjectionWorker | undefined): void {
  prefixes.bind(worker);
  blocks.bind(worker);
}

export function clearForwardCore(): void {
  prefixes.clear();
  blocks.clear();
}

interface WireBlock {
  title: string;
  url: string;
  msg: string;
  attributes: Record<string, string>;
  text: string;
}

interface ReadBlock extends WireBlock {
  kind: string;
  origin?: ForwardOrigin;
}

interface ReadReply {
  blocks: ReadBlock[];
  groups: number[][];
  rest: string;
}

function supported(value: string): boolean {
  return typeof value === 'string' && value.length <= 32768 && !/[\ud800-\udfff]/u.test(value);
}

// The TS encoder intentionally omits empty optional attributes and never sends local image or
// transfer handles. Build the request from its allowlist, not the draft object.
function writeInput(source: ForwardFields): string {
  if (source.kind !== 'forward') return '';
  const attributes: Record<string, string> = {};
  const value = (key: string): string => typeof source[key] === 'string' ? source[key] as string : '';
  const block: WireBlock = { title: value('title'), url: value('url'), msg: value('msg'), attributes, text: value('text') };
  if (!block.url || !block.msg || block.text.length > 20000) return '';
  let remaining = 32768;
  for (const field of [block.title, block.url, block.msg, block.text]) {
    remaining -= field.length;
    if (remaining < 0 || !supported(field)) return '';
  }
  for (const key of metadata) {
    const field = value(key);
    remaining -= field.length;
    if (remaining < 0 || !supported(field)) return '';
    if (field) attributes[key] = field;
  }
  const request: Record<string, Object> = { 'operation': 'write', 'blocks': [block] };
  return JSON.stringify(request);
}

function decodeBlock(raw: string): string | undefined {
  const xml = JSON.parse(raw) as string;
  if (typeof xml !== 'string' || !xml.startsWith('<persona-context kind="forward" ') || !xml.endsWith('\n</persona-context>')) return undefined;
  return xml;
}

export function projectedForwardBlock(source: ForwardFields, tag: string,
  pureTS: (source: ForwardFields, tag: string) => string): string {
  if (!blocks.enabled || tag !== 'persona-context') return pureTS(source, tag);
  const request = writeInput(source);
  if (!request || request.length > 65536) return pureTS(source, tag);
  return projectForwardOrFallback(request, decodeBlock, (): string => {
    const local = pureTS(source, tag);
    if (blocks.canSubmit) blocks.read(request, JSON.stringify(local));
    return local;
  }, blocks);
}

function extraField(key: string): boolean {
  return /^[\w-]+$/.test(key) && !['kind', 'title', 'url', 'msg', 'text', '__proto__', 'constructor', 'prototype'].includes(key);
}

// Restore the client's field order and fresh mutable records. Native attributes have sorted keys.
function fields(block: ReadBlock): ForwardFields | undefined {
  if (!block || typeof block.kind !== 'string' || typeof block.title !== 'string' || typeof block.url !== 'string' ||
    typeof block.msg !== 'string' || typeof block.text !== 'string' || !block.attributes ||
    typeof block.attributes !== 'object' || Array.isArray(block.attributes)) return undefined;
  const entry: ForwardFields = { 'kind': block.kind, 'title': block.title, 'url': block.url, 'msg': block.msg };
  for (const key of metadata) {
    if (typeof block.attributes[key] === 'string') entry[key] = block.attributes[key];
  }
  for (const key of Object.keys(block.attributes)) {
    if (!extraField(key) || typeof block.attributes[key] !== 'string') return undefined;
    entry[key] = block.attributes[key];
  }
  entry.text = block.text;
  return entry;
}

type OriginReader = (entry: ForwardFields) => ForwardOrigin | undefined;
type GroupReader = (entries: ForwardFields[]) => ForwardFields[][];

function expectedRead(local: ParsedForwardPrefix, origin: OriginReader, group: GroupReader): string {
  const entries = local.entries;
  if (!entries.length || entries.length > 30 || !entries.some((entry: ForwardFields) => entry.kind === 'forward')) return '';
  const projected: ReadBlock[] = [];
  for (const entry of entries) {
    const attributes: Record<string, string> = {};
    for (const key of Object.keys(entry).sort()) {
      if (extraField(key)) attributes[key] = entry[key] as string;
    }
    const block: ReadBlock = { kind: entry.kind as string, title: entry.title as string, url: entry.url as string,
      msg: entry.msg as string, attributes, text: entry.text as string };
    // Missing fields are not empty attributes. Leave noncanonical order, shapes and separators local.
    if (JSON.stringify(fields(block)) !== JSON.stringify(entry)) return '';
    if (entry.kind === 'forward') block.origin = origin(entry);
    projected.push(block);
  }
  const groups = group(entries).map((rows: ForwardFields[]) => rows.map((entry: ForwardFields) => entries.indexOf(entry)));
  const expected: ReadReply = { blocks: projected, groups, rest: local.rest };
  return JSON.stringify(expected);
}

function decodePrefix(raw: string): ParsedForwardPrefix | undefined {
  const reply = JSON.parse(raw) as ReadReply;
  if (!Array.isArray(reply.blocks) || !reply.blocks.length || reply.blocks.length > 30 ||
    !Array.isArray(reply.groups) || typeof reply.rest !== 'string') return undefined;
  const entries: ForwardFields[] = [];
  for (const block of reply.blocks) {
    const entry = fields(block);
    if (!entry) return undefined;
    entries.push(entry);
  }
  return { entries, rest: reply.rest };
}

export function projectedForwardPrefix(message: string, pureTS: (input: string) => ParsedForwardPrefix,
  origin: OriginReader, group: GroupReader): ParsedForwardPrefix {
  if (!prefixes.enabled || typeof message !== 'string' || !message.startsWith('<persona-context ') ||
    !supported(message) || !message.includes('kind="forward"')) return pureTS(message);
  return projectForwardOrFallback(message, decodePrefix, (): ParsedForwardPrefix => {
    const local = pureTS(message);
    if (prefixes.canSubmit) {
      const expected = expectedRead(local, origin, group);
      const request: Record<string, string> = { 'operation': 'read', 'message': message };
      if (expected && expected.length <= 65536) prefixes.read(JSON.stringify(request), expected, message);
    }
    return local;
  }, prefixes);
}
