package persona.core.domain

import java.net.URLDecoder
import java.util.Locale
import persona.core.contracts.api.PeopleLookupPrefix

/** One plain-text `@handle` candidate with its `[start, end)` range in the scanned string. */
data class PersonTextRef(
    val start: Int,
    val end: Int,
    val query: String,
    val source: String? = null,
)

/** Parsed candidate from an inline code span or an explicit `persona://person/...` link. */
data class PersonCandidate(
    val query: String,
    val source: String? = null,
)

/**
 * Pure candidate extraction for inline person pills, mirroring `web/src/lib/person-refs.ts`
 * (`docs/extensions/extensions.md` "Looking up people").
 *
 * Supports:
 * - Bare inline code handles (e.g. `` `alice_chen` ``, `` `alice.1024` ``, `` `@alice` ``)
 * - Explicit inline code shorthands using active provider-declared prefixes from `/api/v1/people-lookup/state`
 * - Plain-text `@handle` mentions outside code, links, and email addresses
 * - Explicit `persona://person/<source>/<id>` or `persona://person/<id>` URIs
 *
 * Strictly filters out fenced code blocks, paths, multi-segment domains, file extensions,
 * pure digits, hex hashes, version strings, ALL_CAPS constants, camelCase/PascalCase symbols
 * (unless `@`-prefixed), common code keywords, and overly long tokens.
 */
object PersonRefs {
    private val CODE_STOPWORDS = setOf(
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
    )

    private val FILE_EXT_RE = Regex(
        """\.(?:ts|tsx|js|jsx|mjs|cjs|go|py|rb|rs|java|kt|swift|c|cc|cpp|h|hpp|cs|php|sh|zsh|bash|json|yaml|yml|toml|xml|html|css|scss|less|md|txt|csv|log|sql|db|env|lock|png|jpg|jpeg|gif|webp|svg|pdf|zip|tar|gz|dmg|apk|ipa|exe|dll|so|dylib|wasm|map|min)$""",
        RegexOption.IGNORE_CASE,
    )

    private val HANDLE_RE = Regex("^[A-Za-z][A-Za-z0-9._-]{1,39}$")

    private val NON_PERSON_SHAPE_RE = Regex("""^(?:\d+|[0-9a-f]{7,40}|v\d+(?:\.\d+)+)$""", RegexOption.IGNORE_CASE)

    private val MULTI_DOT_RE = Regex("""\..*\.""")

    private val DISALLOWED_CODE_CHARS_RE = Regex("""[\s/\\:=<>()\[\]{};,'"`!?*#$%^&+|~]""")

    private val ALL_CAPS_RE = Regex("^[A-Z][A-Z0-9_]+$")

    private val CAMEL_INTERNAL_UPPER_RE = Regex("[a-z][A-Z]")

    private val PASCAL_INTERNAL_UPPER_RE = Regex("^[A-Z][a-z]+[A-Z]")

    /** Hub `people_lookup` query upper bound in Unicode code points (matches `maxQueryRunes = 128`
     *  in `server/internal/extmgr/peoplelookup/service.go` and `people_lookup.schema.json`). */
    const val MAX_QUERY_CODE_POINTS = 128

    // Up to 128 * 12 = 1536 raw ASCII chars for worst-case percent-encoded 4-byte UTF-8 code points
    // before enforcing the decoded 128-code-point bound (full query for source-scoped URIs, bare ID for
    // source-less URIs so older-hub bare-ID fallback in PeopleLookupRepository stays reachable).
    private val PERSONA_PERSON_RE = Regex(
        """^persona://person/(?:([a-z0-9][a-z0-9_-]{0,31})/)?([^/?#\s]{1,1536})$""",
        RegexOption.IGNORE_CASE,
    )

    private val EXPLICIT_PREFIX_RE = Regex(
        """^([a-z0-9][a-z0-9_-]{0,31}):@?([A-Za-z0-9][A-Za-z0-9._-]{0,62}[A-Za-z0-9])$""",
        RegexOption.IGNORE_CASE,
    )

    private val TEXT_AT_MENTION_RE = Regex(
        """(^|[^A-Za-z0-9._%+-])@([A-Za-z][A-Za-z0-9._-]{0,38}[A-Za-z0-9])(?![A-Za-z0-9_-]|\.[A-Za-z0-9])""",
    )

    private val FENCE_BLOCK_RE = Regex(
        """^[ \t]*(?:`{3,}|~{3,})[^\n]*\n[\s\S]*?(?:^[ \t]*(?:`{3,}|~{3,})[ \t]*$|\z)""",
        RegexOption.MULTILINE,
    )

    private val PERSONA_LINK_SCAN_RE = Regex(
        """persona://person/(?:[a-z0-9][a-z0-9_-]{0,31}/)?[^/?#\s)"'`<>]+""",
        RegexOption.IGNORE_CASE,
    )

    private val INLINE_CODE_SCAN_RE = Regex("""(?<!`)`([^`\n]{2,64})`(?!`)""")

    private fun parseExplicitPrefixPerson(raw: String, allowedPrefixes: Set<PeopleLookupPrefix>): PersonCandidate? {
        if (allowedPrefixes.isEmpty()) return null
        val m = EXPLICIT_PREFIX_RE.matchEntire(raw) ?: return null
        val prefix = PeopleLookupPrefix.parseOrNull(m.groupValues[1]) ?: return null
        if (prefix !in allowedPrefixes) return null
        val id = m.groupValues[2]
        if (".." in id || "__" in id || "--" in id) return null
        return PersonCandidate(query = "${prefix.raw}:$id", source = prefix.raw)
    }

    /** Extracts `<id>` from a source-less `persona://person/<id>` query, or null otherwise. */
    fun sourcelessPersonaPersonId(query: String): String? {
        if (!query.startsWith("persona://person/", ignoreCase = true)) return null
        val rest = query.substring("persona://person/".length)
        if (rest.isEmpty() || '/' in rest) return null
        val id = rest.trim()
        return id.takeIf { it.isNotEmpty() }
    }

    /** Parses an explicit `persona://person/<source>/<id>` or source-less `persona://person/<id>` URI,
     *  preserving the full URI so providers keep explicit person intent. Source-scoped URIs enforce the
     *  128-code-point full-query bound immediately; source-less URIs enforce the 128-code-point bare ID
     *  bound here so older hubs (which fall back to bare `<id>` in `PeopleLookupRepository.resolveBatch`)
     *  can still resolve 112–128-code-point IDs, while `resolveBatch` enforces the final 128-code-point
     *  wire bound after fallback. */
    fun parsePersonaPersonHref(href: String): PersonCandidate? {
        val m = PERSONA_PERSON_RE.matchEntire(href.trim()) ?: return null
        val source = m.groupValues[1].takeIf { it.isNotEmpty() }?.lowercase(Locale.ROOT)
        val rawId = m.groupValues[2]
        val id = runCatching { URLDecoder.decode(rawId.replace("+", "%2B"), "UTF-8") }
            .getOrDefault(rawId)
            .trim()
        if (id.isEmpty() || id.any { it == '\r' || it == '\n' || it == '\u0000' }) return null
        val query = if (source != null) "persona://person/$source/$id" else "persona://person/$id"
        val bounded = if (source != null) query else id
        if (bounded.codePointCount(0, bounded.length) > MAX_QUERY_CODE_POINTS) return null
        return PersonCandidate(query = query, source = source)
    }

    /** Returns a [PersonCandidate] if an inline code span token [raw] is a plausible person handle, or null.
     *  When [allowedPrefixes] is non-empty (from active `people_lookup` provider state), also accepts
     *  `<prefix>:<id>` shorthands whose prefix is declared by a running provider. */
    fun codePersonCandidate(raw: String, allowedPrefixes: Set<PeopleLookupPrefix> = emptySet()): PersonCandidate? {
        val s = raw.trim()
        if (s.length < 2 || s.length > 64) return null
        if (DISALLOWED_CODE_CHARS_RE.containsMatchIn(s)) {
            return parsePersonaPersonHref(s) ?: parseExplicitPrefixPerson(s, allowedPrefixes)
        }
        val hasAt = s.startsWith("@")
        val core = if (hasAt) s.substring(1) else s
        if (core.length < 2 || core.length > 40) return null
        if (!HANDLE_RE.matches(core)) return null
        if (core.endsWith(".") || core.endsWith("-") || core.endsWith("_")) return null
        if (".." in core || "__" in core || "--" in core) return null
        if (MULTI_DOT_RE.containsMatchIn(core)) return null
        if (FILE_EXT_RE.containsMatchIn(core)) return null
        if (NON_PERSON_SHAPE_RE.matches(core)) return null
        if (ALL_CAPS_RE.matches(core)) return null
        if (!hasAt && CAMEL_INTERNAL_UPPER_RE.containsMatchIn(core)) return null
        if (!hasAt && PASCAL_INTERNAL_UPPER_RE.containsMatchIn(core)) return null
        if (core.lowercase(Locale.ROOT) in CODE_STOPWORDS) return null
        return PersonCandidate(query = if (hasAt) "@$core" else core)
    }

    /** Finds `@handle` mentions in plain text (outside code spans, links, and email addresses). */
    fun findTextPersonRefs(text: String): List<PersonTextRef> {
        if (text.isEmpty() || '@' !in text) return emptyList()
        val refs = ArrayList<PersonTextRef>()
        for (match in TEXT_AT_MENTION_RE.findAll(text)) {
            val lead = match.groupValues[1]
            val handle = match.groupValues[2]
            val candidate = codePersonCandidate("@$handle") ?: continue
            val start = match.range.first + lead.length
            val end = start + 1 + handle.length
            refs.add(PersonTextRef(start = start, end = end, query = candidate.query, source = candidate.source))
        }
        return refs
    }

    /** Collects unique candidate queries from Markdown [source], skipping fenced code blocks. */
    fun extractMarkdownCandidates(source: String, allowedPrefixes: Set<PeopleLookupPrefix> = emptySet()): List<String> {
        if (source.isEmpty()) return emptyList()
        val queries = LinkedHashSet<String>()
        val withoutFences = FENCE_BLOCK_RE.replace(source, "\n")

        for (m in PERSONA_LINK_SCAN_RE.findAll(withoutFences)) {
            parsePersonaPersonHref(m.value)?.let { queries.add(it.query) }
        }

        for (m in INLINE_CODE_SCAN_RE.findAll(withoutFences)) {
            codePersonCandidate(m.groupValues[1], allowedPrefixes)?.let { queries.add(it.query) }
        }

        val plainText = INLINE_CODE_SCAN_RE.replace(withoutFences, " ")
        for (ref in findTextPersonRefs(plainText)) {
            queries.add(ref.query)
        }

        return queries.toList()
    }
}
