// Pure candidate extraction for inline person pills (docs/extensions/extensions.md "Looking up people").
// Kept DOM-free so both the Markdown worker (if needed) and main-thread renderers can share it without extra weight.

export type PersonTextRef = {
  /** Start offset (inclusive) in the source string. */
  start: number;
  /** End offset (exclusive) in the source string. */
  end: number;
  /** Query sent to POST /api/v1/people-lookup/resolve. */
  query: string;
  /** Optional explicit source prefix (e.g. "github", "lark") from persona://person/<source>/<id>. */
  source?: string;
};

/** Exact code/programming keywords and common technical tokens that must never be queried as person handles. */
const CODE_STOPWORDS = new Set([
  "true", "false", "null", "none", "nil", "nan", "undefined", "void", "auto", "var", "let", "const",
  "func", "function", "def", "class", "struct", "enum", "type", "interface", "trait", "impl", "mod",
  "package", "import", "export", "from", "return", "yield", "async", "await", "try", "catch", "finally",
  "throw", "throws", "raise", "if", "else", "elif", "for", "while", "do", "switch", "case", "default",
  "break", "continue", "goto", "new", "delete", "this", "self", "super", "static", "public", "private",
  "protected", "final", "abstract", "override", "readonly", "mutable", "extern", "unsafe", "inline",
  "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "float",
  "float32", "float64", "double", "bool", "boolean", "byte", "rune", "char", "str", "string", "bytes",
  "any", "unknown", "never", "object", "array", "list", "dict", "map", "set", "tuple", "slice", "chan",
  "error", "err", "ok", "res", "req", "ctx", "cfg", "env", "args", "argv", "argc", "stdin", "stdout",
  "stderr", "main", "init", "test", "spec", "mock", "stub", "fake", "todo", "fixme", "note", "warn",
  "info", "debug", "trace", "fatal", "panic", "assert", "expect", "describe", "before", "after",
  "get", "post", "put", "patch", "head", "options", "http", "https", "json", "yaml", "toml", "xml",
  "html", "css", "scss", "sql", "utf8", "ascii", "base64", "sha256", "uuid", "url", "uri", "api", "rpc",
  "cli", "sdk", "mcp", "ui", "ux", "id", "ids", "key", "keys", "val", "value", "values", "data", "item",
  "items", "row", "rows", "col", "cols", "node", "nodes", "tree", "root", "leaf", "path", "paths",
  "file", "files", "dir", "dirs", "src", "dist", "build", "out", "tmp", "temp", "log", "logs", "cache",
  "store", "state", "props", "hooks", "index", "config", "settings", "options", "params", "query",
  "result", "results", "response", "request", "header", "headers", "body", "status", "code", "message",
  "messages", "event", "events", "action", "actions", "handler", "service", "client", "server", "hub",
  "manager", "worker", "agent", "agents", "session", "sessions", "machine", "machines", "extension",
  "extensions", "plugin", "plugins", "module", "modules", "component", "components", "view", "views",
  "page", "pages", "card", "cards", "button", "input", "label", "title", "name", "names", "user", "users",
  "admin", "guest", "owner", "member", "members", "group", "groups", "chat", "chats", "room", "thread",
  "inbox", "draft", "reply", "send", "read", "write", "open", "close", "start", "stop", "run", "exec",
  "call", "load", "save", "sync", "push", "pull", "fetch", "merge", "rebase", "commit", "branch", "tag",
  "diff", "patch", "stash", "clone", "fork", "issue", "issues", "release", "deploy", "version", "latest",
  "master", "origin", "upstream", "localhost", "example", "foobar", "foo", "bar", "baz", "qux",
  "npm", "pnpm", "yarn", "pip", "cargo", "make", "cmake", "docker", "git", "ssh", "curl", "wget", "grep",
  "sed", "awk", "cat", "echo", "chmod", "chown", "mkdir", "rmdir", "ls", "cd", "pwd", "cp", "mv", "rm",
  "python", "python3", "golang", "rust", "swift", "kotlin", "java", "typescript", "javascript", "react",
  "vite", "vitest", "pytest", "eslint", "prettier", "tailwind", "postgres", "sqlite", "redis", "nginx",
  "linux", "darwin", "macos", "windows", "android", "ios", "web", "desktop", "mobile",
]);

/** Common file extensions that indicate a filename rather than a person handle (e.g. "app.ts", "README.md"). */
const FILE_EXT_RE = /\.(?:ts|tsx|js|jsx|mjs|cjs|go|py|rb|rs|java|kt|swift|c|cc|cpp|h|hpp|cs|php|sh|zsh|bash|json|yaml|yml|toml|xml|html|css|scss|less|md|txt|csv|log|sql|db|env|lock|png|jpg|jpeg|gif|webp|svg|pdf|zip|tar|gz|dmg|apk|ipa|exe|dll|so|dylib|wasm|map|min)$/i;

/** Strict handle pattern: ASCII letter start, 2..40 chars of letters/digits/._-, ending in letter or digit. */
const HANDLE_RE = /^[A-Za-z][A-Za-z0-9._-]{1,39}$/;

/** Pure digits, hex hashes, or version strings like v1.2.3. */
const NON_PERSON_SHAPE_RE = /^(?:\d+|[0-9a-f]{7,40}|v\d+(?:\.\d+)+)$/i;

/** Multi-segment dotted paths/domains (2+ dots like a.b.c or example.com.cn). */
const MULTI_DOT_RE = /\..*\./;

/** Hub `people_lookup` query upper bound in Unicode code points (matches `maxQueryRunes = 128`
 *  in `server/internal/extmgr/peoplelookup/service.go` and `people_lookup.schema.json`). */
export function isValidPeopleLookupQuery(q: string): boolean {
  return Boolean(q) && ![...q].slice(128).length && !/[\r\n\0]/.test(q);
}

/** Explicit persona://person/<source>/<id> or persona://person/<id> URL.
 *  Allows up to 128 * 12 = 1536 raw ASCII chars for worst-case percent-encoded 4-byte UTF-8 code points
 *  before enforcing the decoded 128-code-point bound (full query for source-scoped URIs, bare ID for
 *  source-less URIs so older-hub bare-ID fallback in `resolveBatch` stays reachable). */
const PERSONA_PERSON_RE = /^persona:\/\/person\/(?:([a-z0-9][a-z0-9_-]{0,31})\/)?([^/?#\s]{1,1536})$/i;

/** Generic `<prefix>:<id>` shorthand syntax in inline code. The prefix itself is validated
 *  strictly against the active provider-declared prefixes from `GET /api/v1/people-lookup/state`
 *  so no vendor IDs are hardcoded in client code and ordinary `host:port`, `type:string`,
 *  `http://...`, or JSON/YAML `key:val` code tokens are never treated as person candidates. */
const EXPLICIT_PREFIX_RE = /^([a-z0-9][a-z0-9_-]{0,31}):@?([A-Za-z0-9][A-Za-z0-9._-]{0,62}[A-Za-z0-9])$/i;

/** Manifest-valid `people_lookup` source prefix (`^[a-z0-9][a-z0-9_-]{0,31}$`). */
const VALID_PREFIX_RE = /^[a-z0-9][a-z0-9_-]{0,31}$/;

/** Canonicalize raw provider-declared prefixes from `/api/v1/people-lookup/state` into a
 *  deduplicated, sorted lowercase list (the single normalization helper shared by Web callers). */
export function normalizePeopleLookupPrefixes(rawPrefixes?: Iterable<string>): string[] {
  if (!rawPrefixes) return [];
  const set = new Set<string>();
  for (const raw of rawPrefixes) {
    const p = raw.trim().toLowerCase();
    if (p && VALID_PREFIX_RE.test(p)) set.add(p);
  }
  return [...set].sort();
}

function prefixSetOf(allowedPrefixes?: Iterable<string>): Set<string> | null {
  if (!allowedPrefixes) return null;
  const list = normalizePeopleLookupPrefixes(allowedPrefixes);
  return list.length > 0 ? new Set(list) : null;
}

/** Parse an explicit `<prefix>:<id>` shorthand when `<prefix>` is declared by an active provider. */
function parseExplicitPrefixPerson(raw: string, allowedPrefixes?: ReadonlySet<string> | null): { query: string; source: string } | null {
  if (!allowedPrefixes || allowedPrefixes.size === 0) return null;
  const m = EXPLICIT_PREFIX_RE.exec(raw);
  if (!m) return null;
  const source = m[1].toLowerCase();
  if (!allowedPrefixes.has(source)) return null;
  const id = m[2];
  if (id.includes("..") || id.includes("__") || id.includes("--")) return null;
  return { query: `${source}:${id}`, source };
}

/** Extract `<id>` from a source-less `persona://person/<id>` query, or null for source-scoped URIs / other strings. */
export function sourcelessPersonaPersonID(query: string): string | null {
  if (!query.toLowerCase().startsWith("persona://person/")) return null;
  const rest = query.slice("persona://person/".length);
  if (!rest || rest.includes("/")) return null;
  const id = rest.trim();
  return id || null;
}

/** Parse an explicit persona://person/... URI. Preserves the full URI (including source-less
 *  `persona://person/<id>`) so providers retain explicit person intent. Source-scoped URIs enforce
 *  the 128-code-point full-query bound immediately; source-less URIs enforce the 128-code-point bare
 *  ID bound here so older hubs (which fall back to bare `<id>` in `resolveBatch`) still resolve
 *  112–128-code-point IDs, while `resolveBatch` enforces the 128-code-point wire bound after fallback. */
export function parsePersonaPersonHref(href: string): { query: string; source?: string } | null {
  const m = PERSONA_PERSON_RE.exec(href.trim());
  if (!m) return null;
  const source = m[1]?.toLowerCase();
  let id: string;
  try {
    id = decodeURIComponent(m[2]).trim();
  } catch {
    id = m[2].trim();
  }
  if (!id) return null;
  const query = source ? `persona://person/${source}/${id}` : `persona://person/${id}`;
  return isValidPeopleLookupQuery(source ? query : id) ? { query, source } : null;
}

/** Whether a bare inline `<code>` token is a plausible person handle candidate (strict filter to avoid code noise).
 *  When `allowedPrefixes` is supplied (from active `people_lookup` provider state), also accepts `<prefix>:<id>`
 *  shorthands whose prefix is declared by a running provider. */
export function codePersonCandidate(
  raw: string,
  allowedPrefixes?: Iterable<string>,
): { query: string; source?: string } | null {
  const s = raw.trim();
  if (!s || s.length < 2 || s.length > 64) return null;
  // Never match whitespace, paths, URLs, flags, env vars, or punctuation-heavy expressions,
  // except explicit `persona://person/...` URIs and provider-declared `<prefix>:<id>` shorthands.
  if (/[\s/\\:=<>()[\]{};,'"`!?*#$%^&+|~]/.test(s)) {
    const allowed = prefixSetOf(allowedPrefixes);
    return parsePersonaPersonHref(s) ?? parseExplicitPrefixPerson(s, allowed);
  }
  const hasAt = s.startsWith("@");
  const core = hasAt ? s.slice(1) : s;
  if (!core || core.length < 2 || core.length > 40) return null;
  if (!HANDLE_RE.test(core)) return null;
  if (core.endsWith(".") || core.endsWith("-") || core.endsWith("_")) return null;
  if (core.includes("..") || core.includes("__") || core.includes("--")) return null;
  if (MULTI_DOT_RE.test(core)) return null;
  if (FILE_EXT_RE.test(core)) return null;
  if (NON_PERSON_SHAPE_RE.test(core)) return null;
  // ALL_CAPS identifiers (like MAX_RETRIES or HTTP_OK) are constants, not handles.
  if (/^[A-Z][A-Z0-9_]+$/.test(core)) return null;
  // camelCase or PascalCase code identifiers with internal uppercase letters (e.g. useState, PathLinks)
  // are almost always code symbols unless explicitly prefixed with @.
  if (!hasAt && /[a-z][A-Z]/.test(core)) return null;
  if (!hasAt && /^[A-Z][a-z]+[A-Z]/.test(core)) return null;
  if (CODE_STOPWORDS.has(core.toLowerCase())) return null;
  return { query: hasAt ? `@${core}` : core };
}

/** Find `@handle` mentions in a plain text node (outside code/links/email addresses).
 *  Strips trailing sentence punctuation (`.`, `-`, `_`) so `@alice_chen.` matches `@alice_chen`. */
const TEXT_AT_MENTION_RE = /(^|[^A-Za-z0-9._%+-])@([A-Za-z][A-Za-z0-9._-]{0,38}[A-Za-z0-9])(?![A-Za-z0-9_-]|\.[A-Za-z0-9])/g;

export function findTextPersonRefs(text: string): PersonTextRef[] {
  if (!text || !text.includes("@")) return [];
  const refs: PersonTextRef[] = [];
  TEXT_AT_MENTION_RE.lastIndex = 0;
  let match: RegExpExecArray | null;
  while ((match = TEXT_AT_MENTION_RE.exec(text)) !== null) {
    const lead = match[1];
    const handle = match[2];
    const candidate = codePersonCandidate(`@${handle}`);
    if (!candidate) continue;
    const start = match.index + lead.length;
    const end = start + 1 + handle.length;
    refs.push({ start, end, query: candidate.query });
  }
  return refs;
}

/** Split plain text at matched `@handle` refs. Unmatched refs remain plain text. */
export function splitTextPersonRefs(
  text: string,
  refs: PersonTextRef[],
  matched: (query: string) => boolean,
): (string | PersonTextRef)[] {
  const parts: (string | PersonTextRef)[] = [];
  let cursor = 0;
  for (const ref of refs) {
    if (!matched(ref.query)) continue;
    if (ref.start > cursor) parts.push(text.slice(cursor, ref.start));
    parts.push(ref);
    cursor = ref.end;
  }
  if (cursor < text.length) parts.push(text.slice(cursor));
  return parts.length ? parts : [text];
}

/** Quick raw-string scan of Markdown source to collect unique candidate queries for batch prefetch.
 *  Skips fenced code blocks so code examples never trigger lookups. */
export function extractMarkdownPersonCandidates(source: string, allowedPrefixes?: Iterable<string>): string[] {
  if (!source) return [];
  const allowed = prefixSetOf(allowedPrefixes);
  const queries = new Set<string>();
  // Strip fenced code blocks (```...``` or ~~~...~~~) before scanning.
  const withoutFences = source.replace(/^[ \t]*(?:`{3,}|~{3,})[^\n]*\n[\s\S]*?(?:^[ \t]*(?:`{3,}|~{3,})[ \t]*$|\Z)/gm, "\n");

  // 1. Explicit persona://person/... links anywhere outside fences.
  const personaLinkRe = /persona:\/\/person\/(?:[a-z0-9][a-z0-9_-]{0,31}\/)?[^/?#\s)"'`<>]+/gi;
  for (const m of withoutFences.matchAll(personaLinkRe)) {
    const parsed = parsePersonaPersonHref(m[0]);
    if (parsed) queries.add(parsed.query);
  }

  // 2. Inline code spans `token`.
  const inlineCodeRe = /(?<!`)`([^`\n]{2,64})`(?!`)/g;
  for (const m of withoutFences.matchAll(inlineCodeRe)) {
    const cand = codePersonCandidate(m[1], allowed ?? undefined);
    if (cand) queries.add(cand.query);
  }

  // 3. Plain-text @handle mentions (with inline code removed so we don't double-scan).
  const plainText = withoutFences.replace(inlineCodeRe, " ");
  for (const ref of findTextPersonRefs(plainText)) {
    queries.add(ref.query);
  }

  return [...queries];
}
