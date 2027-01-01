import Foundation

/// A `@handle` mention found in plain prose outside code spans, links, and email addresses.
public nonisolated struct PersonTextRef: Equatable, Hashable, Sendable {
    /// UTF-16 start offset (inclusive) in the scanned string.
    public var start: Int
    /// UTF-16 end offset (exclusive) in the scanned string.
    public var end: Int
    /// Query sent to `POST /api/v1/people-lookup/resolve`.
    public var query: String
    /// Optional explicit source prefix (e.g. `"github"`, `"lark"`) from `persona://person/<source>/<id>`.
    public var source: String?

    public init(start: Int, end: Int, query: String, source: String? = nil) {
        self.start = start
        self.end = end
        self.query = query
        self.source = source
    }

    public var range: NSRange { NSRange(location: start, length: max(0, end - start)) }
}

/// Pure candidate extraction and Markdown rewriting for inline person pills (`people_lookup`, #51808).
/// Mirrors `web/src/lib/person-refs.ts` so iOS and Web apply the exact same strict anti-false-positive filters.
public nonisolated enum PersonRefs {
    /// Placeholder inserted before a matched person's display name inside a person-pill link so the inline
    /// `TextRenderer` draws the circular avatar + subtle rounded capsule around the run without shifting line breaks.
    /// Uses two figure spaces (`\u{2007}\u{2007}`) plus a zero-width mark (`\u{2060}` word joiner) so it never collides
    /// with `PathMarkdown.mark` (`\u{2007}\u{2007}`), keeps the avatar glued to the name, and strips cleanly on copy.
    public static let pillMark = "\u{2007}\u{2007}\u{2060}"

    /// Parsed candidate query and optional source prefix.
    public struct Candidate: Equatable, Hashable, Sendable {
        public var query: String
        public var source: String?

        public init(query: String, source: String? = nil) {
            self.query = query
            self.source = source
        }
    }

    /// Exact code/programming keywords and common technical tokens that must never be queried as person handles.
    private static let codeStopwords: Set<String> = [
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
    ]

    private static let fileExtRegex = try! NSRegularExpression(
        pattern: #"\.(?:ts|tsx|js|jsx|mjs|cjs|go|py|rb|rs|java|kt|swift|c|cc|cpp|h|hpp|cs|php|sh|zsh|bash|json|yaml|yml|toml|xml|html|css|scss|less|md|txt|csv|log|sql|db|env|lock|png|jpg|jpeg|gif|webp|svg|pdf|zip|tar|gz|dmg|apk|ipa|exe|dll|so|dylib|wasm|map|min)$"#,
        options: .caseInsensitive
    )
    private static let handleRegex = try! NSRegularExpression(pattern: #"^[A-Za-z][A-Za-z0-9._-]{1,39}$"#)
    private static let nonPersonShapeRegex = try! NSRegularExpression(
        pattern: #"^(?:\d+|[0-9a-f]{7,40}|v\d+(?:\.\d+)+)$"#,
        options: .caseInsensitive
    )
    private static let multiDotRegex = try! NSRegularExpression(pattern: #"\..*\."#)
    private static let disallowedCodeCharsRegex = try! NSRegularExpression(pattern: #"[\s/\\:=<>()\[\]{};,'"`!?*#$%^&+|~]"#)
    private static let allCapsRegex = try! NSRegularExpression(pattern: #"^[A-Z][A-Z0-9_]+$"#)
    private static let internalUpperRegex = try! NSRegularExpression(pattern: #"[a-z][A-Z]"#)
    private static let pascalCaseRegex = try! NSRegularExpression(pattern: #"^[A-Z][a-z]+[A-Z]"#)
    private static let personaPersonHrefRegex = try! NSRegularExpression(
        pattern: #"^persona://person/(?:([a-z0-9][a-z0-9_-]{0,31})/)?([^/?#\s]{1,128})$"#,
        options: .caseInsensitive
    )
    private static let textAtMentionRegex = try! NSRegularExpression(
        pattern: #"(^|[^A-Za-z0-9._%+-])@([A-Za-z][A-Za-z0-9._-]{0,38}[A-Za-z0-9])(?![A-Za-z0-9_-]|\.[A-Za-z0-9])"#
    )
    private static let explicitPersonaLinkRegex = try! NSRegularExpression(
        pattern: #"persona://person/(?:[a-z0-9][a-z0-9_-]{0,31}/)?[^/?#\s)"'`<>]{1,128}"#,
        options: .caseInsensitive
    )
    private static let markdownLinkRegex = try! NSRegularExpression(
        pattern: #"(?<!!)\[([^\]]+)\]\(\s*<?(persona://person/[^)\s>]+)>?\s*(?:"[^"]*")?\)"#,
        options: .caseInsensitive
    )

    private static func matches(_ regex: NSRegularExpression, in text: String) -> Bool {
        let range = NSRange(location: 0, length: (text as NSString).length)
        return regex.firstMatch(in: text, range: range) != nil
    }

    /// Parse an explicit `persona://person/<source>/<id>` or `persona://person/<id>` URI.
    public static func parsePersonaPersonHref(_ href: String) -> Candidate? {
        let trimmed = href.trimmingCharacters(in: .whitespacesAndNewlines)
        let ns = trimmed as NSString
        guard let m = personaPersonHrefRegex.firstMatch(in: trimmed, range: NSRange(location: 0, length: ns.length)) else {
            return nil
        }
        let sourceRange = m.range(at: 1)
        let source = sourceRange.location != NSNotFound ? ns.substring(with: sourceRange).lowercased() : nil
        let rawID = ns.substring(with: m.range(at: 2))
        let decoded = (rawID.removingPercentEncoding ?? rawID).trimmingCharacters(in: .whitespacesAndNewlines)
        guard !decoded.isEmpty, decoded.count <= 128,
              !decoded.contains("\r"), !decoded.contains("\n"), !decoded.contains("\0") else {
            return nil
        }
        let query = source.map { "persona://person/\($0)/\(decoded)" } ?? decoded
        return Candidate(query: query, source: source)
    }

    /// Whether a bare inline `` `token` `` is a plausible person handle candidate.
    public static func codePersonCandidate(_ raw: String) -> Candidate? {
        let s = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard s.count >= 2, s.count <= 64 else { return nil }
        if matches(disallowedCodeCharsRegex, in: s) {
            return parsePersonaPersonHref(s)
        }
        let hasAt = s.hasPrefix("@")
        let core = hasAt ? String(s.dropFirst()) : s
        guard core.count >= 2, core.count <= 40 else { return nil }
        guard matches(handleRegex, in: core) else { return nil }
        if core.hasSuffix(".") || core.hasSuffix("-") || core.hasSuffix("_") { return nil }
        if core.contains("..") || core.contains("__") || core.contains("--") { return nil }
        if matches(multiDotRegex, in: core) { return nil }
        if matches(fileExtRegex, in: core) { return nil }
        if matches(nonPersonShapeRegex, in: core) { return nil }
        if matches(allCapsRegex, in: core) { return nil }
        if !hasAt && matches(internalUpperRegex, in: core) { return nil }
        if !hasAt && matches(pascalCaseRegex, in: core) { return nil }
        if codeStopwords.contains(core.lowercased()) { return nil }
        return Candidate(query: hasAt ? "@\(core)" : core)
    }

    /// Find `@handle` mentions in plain prose (excluding email addresses and trailing punctuation).
    public static func findTextPersonRefs(_ text: String) -> [PersonTextRef] {
        guard !text.isEmpty, text.contains("@") else { return [] }
        let ns = text as NSString
        var refs: [PersonTextRef] = []
        for match in textAtMentionRegex.matches(in: text, range: NSRange(location: 0, length: ns.length)) {
            let leadRange = match.range(at: 1)
            let handleRange = match.range(at: 2)
            guard handleRange.location != NSNotFound else { continue }
            let handle = ns.substring(with: handleRange)
            guard let candidate = codePersonCandidate("@\(handle)") else { continue }
            let start = match.range.location + leadRange.length
            let end = start + 1 + handleRange.length
            refs.append(PersonTextRef(start: start, end: end, query: candidate.query))
        }
        return refs
    }

    /// Scan raw Markdown source and collect deduplicated candidate queries outside fenced/indented code blocks.
    public static func extractMarkdownPersonCandidates(_ source: String) -> [String] {
        guard !source.isEmpty else { return [] }
        var queries: [String] = []
        var seen = Set<String>()
        func add(_ q: String) {
            if seen.insert(q).inserted { queries.append(q) }
        }

        let lines = nonCodeBlockLines(source)
        for line in lines {
            let ns = line as NSString
            let full = NSRange(location: 0, length: ns.length)

            // 1. Explicit persona://person/... links anywhere outside code fences.
            if line.localizedCaseInsensitiveContains("persona://person/") {
                for m in explicitPersonaLinkRegex.matches(in: line, range: full) {
                    if let parsed = parsePersonaPersonHref(ns.substring(with: m.range)) {
                        add(parsed.query)
                    }
                }
            }

            // 2. Inline code spans `token`.
            let codeSpans = line.contains("`") ? PathMarkdown.codeSpans(Array(line.utf16)) : []
            for span in codeSpans {
                var inner = ns.substring(with: span.inner)
                if inner.count > 2, inner.hasPrefix(" "), inner.hasSuffix(" "), !inner.allSatisfy({ $0 == " " }) {
                    inner = String(inner.dropFirst().dropLast())
                }
                if let cand = codePersonCandidate(inner) {
                    add(cand.query)
                }
            }

            // 3. Plain-text @handle mentions (with inline code spans and protected Markdown links blanked out).
            if line.contains("@") {
                let protected = PathMarkdown.protectedRanges(in: line)
                let blocked = codeSpans.map(\.whole) + protected
                for ref in findTextPersonRefs(line) {
                    if !blocked.contains(where: { NSIntersectionRange($0, ref.range).length > 0 }) {
                        add(ref.query)
                    }
                }
            }
        }
        return queries
    }

    private static func nonCodeBlockLines(_ source: String) -> [String] {
        var out: [String] = []
        var fence: MarkdownFence?
        for line in source.split(separator: "\n", omittingEmptySubsequences: false).map(String.init) {
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            if let f = fence {
                if f.isClosed(by: trimmed) { fence = nil }
                continue
            }
            if let f = MarkdownFence.opening(trimmed) {
                fence = f
                continue
            }
            if line.hasPrefix("    ") || line.hasPrefix("\t") { continue }
            out.append(line)
        }
        return out
    }
}

/// Internal URL scheme for matched inline person pills (`persona-person:<percent-encoded-query>`).
/// Tapping a pill opens the native `PersonCardSheet` / popover via the chat's `openURL` handler.
public nonisolated enum PersonPillURL {
    public static let scheme = "persona-person"

    public static func make(query: String) -> URL? {
        guard !query.isEmpty,
              let encoded = query.addingPercentEncoding(withAllowedCharacters: .alphanumerics) else { return nil }
        return URL(string: "\(scheme):\(encoded)")
    }

    public static func parse(_ url: URL) -> String? {
        guard url.scheme?.lowercased() == scheme else { return nil }
        let payload = String(url.absoluteString.dropFirst(scheme.count + 1))
        guard let decoded = payload.removingPercentEncoding, !decoded.isEmpty else { return nil }
        return decoded
    }
}

/// Rewrites matched person candidates in Markdown into inline `persona-person:` links carrying `PersonRefs.pillMark`
/// + the resolved display `name` (never the raw handle/id). Skips fenced/indented code blocks, existing links
/// (such as `PathMarkdown` file links or web links), formulas, and unmatched tokens.
public nonisolated enum PersonMarkdown {
    public struct Replacement: Equatable, Sendable {
        public var query: String
        public var displayName: String

        public init(query: String, displayName: String) {
            self.query = query
            self.displayName = displayName
        }
    }

    /// Rewrites `source` by replacing matched explicit `persona://person/...` links, inline code spans, and plain-text
    /// `@handle` mentions with `[<pillMark><escaped displayName>](persona-person:<encoded-query>)`.
    /// Returns the rewritten Markdown and the set of queries that were actually rewritten.
    public static func linked(_ source: String, resolved: [String: String]) -> (markdown: String, matched: Set<String>) {
        guard !source.isEmpty, !resolved.isEmpty else { return (source, []) }
        var outLines: [String] = []
        var matched = Set<String>()
        var fence: MarkdownFence?
        let lines = source.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
        outLines.reserveCapacity(lines.count)

        for line in lines {
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            if let f = fence {
                if f.isClosed(by: trimmed) { fence = nil }
                outLines.append(line)
                continue
            }
            if let f = MarkdownFence.opening(trimmed) {
                fence = f
                outLines.append(line)
                continue
            }
            if line.hasPrefix("    ") || line.hasPrefix("\t") {
                outLines.append(line)
                continue
            }
            let (rewritten, lineMatched) = rewriteLine(line, resolved: resolved)
            outLines.append(rewritten)
            matched.formUnion(lineMatched)
        }
        guard !matched.isEmpty else { return (source, []) }
        return (outLines.joined(separator: "\n"), matched)
    }

    private static func rewriteLine(_ line: String, resolved: [String: String]) -> (String, Set<String>) {
        let ns = line as NSString
        guard ns.length > 0 else { return (line, []) }
        let full = NSRange(location: 0, length: ns.length)

        var replacements: [(range: NSRange, query: String, name: String)] = []

        let codeSpans = line.contains("`") ? PathMarkdown.codeSpans(Array(line.utf16)) : []
        let protectedAll = PathMarkdown.protectedRanges(in: line)
            .filter { r in !codeSpans.contains { NSLocationInRange(r.location, $0.whole) } }

        // 1. Explicit Markdown links `[label](persona://person/...)` whose destination resolves.
        var explicitLinkRanges: [NSRange] = []
        if line.localizedCaseInsensitiveContains("persona://person/") {
            for m in markdownPersonLinkRegex.matches(in: line, range: full) {
                guard !codeSpans.contains(where: { NSIntersectionRange($0.whole, m.range).length > 0 }) else { continue }
                let href = ns.substring(with: m.range(at: 2))
                guard let parsed = PersonRefs.parsePersonaPersonHref(href),
                      let name = resolved[parsed.query], !name.isEmpty else { continue }
                replacements.append((m.range, parsed.query, name))
                explicitLinkRanges.append(m.range)
            }
        }

        // Protected ranges excluding explicit persona://person/... links we just claimed.
        let blockedForCodeAndText = protectedAll.filter { r in
            !explicitLinkRanges.contains(where: { NSIntersectionRange($0, r).length > 0 })
        }

        // 2. Bare `persona://person/...` URLs outside links and code spans.
        if line.localizedCaseInsensitiveContains("persona://person/") {
            for m in barePersonLinkRegex.matches(in: line, range: full) {
                let r = m.range
                if codeSpans.contains(where: { NSIntersectionRange($0.whole, r).length > 0 }) { continue }
                if explicitLinkRanges.contains(where: { NSIntersectionRange($0, r).length > 0 }) { continue }
                if blockedForCodeAndText.contains(where: { NSIntersectionRange($0, r).length > 0 }) { continue }
                let href = ns.substring(with: r)
                guard let parsed = PersonRefs.parsePersonaPersonHref(href),
                      let name = resolved[parsed.query], !name.isEmpty else { continue }
                replacements.append((r, parsed.query, name))
            }
        }

        // 3. Inline code spans `` `handle` `` outside existing links (e.g. file links or web links).
        for span in codeSpans {
            if blockedForCodeAndText.contains(where: { NSIntersectionRange($0, span.whole).length > 0 }) { continue }
            if explicitLinkRanges.contains(where: { NSIntersectionRange($0, span.whole).length > 0 }) { continue }
            if PathMarkdown.afterBang(span.whole.location, in: ns) { continue }
            var inner = ns.substring(with: span.inner)
            if inner.count > 2, inner.hasPrefix(" "), inner.hasSuffix(" "), !inner.allSatisfy({ $0 == " " }) {
                inner = String(inner.dropFirst().dropLast())
            }
            guard let cand = PersonRefs.codePersonCandidate(inner),
                  let name = resolved[cand.query], !name.isEmpty else { continue }
            replacements.append((span.whole, cand.query, name))
        }

        // 4. Plain-text `@handle` mentions outside code spans and links.
        if line.contains("@") {
            let blockedForText = codeSpans.map(\.whole) + protectedAll
            for ref in PersonRefs.findTextPersonRefs(line) {
                if blockedForText.contains(where: { NSIntersectionRange($0, ref.range).length > 0 }) { continue }
                guard let name = resolved[ref.query], !name.isEmpty else { continue }
                replacements.append((ref.range, ref.query, name))
            }
        }

        guard !replacements.isEmpty else { return (line, []) }
        replacements.sort { $0.range.location < $1.range.location }

        var out = ""
        var cursor = 0
        var matched = Set<String>()
        for rep in replacements {
            guard rep.range.location >= cursor,
                  let url = PersonPillURL.make(query: rep.query) else { continue }
            out += ns.substring(with: NSRange(location: cursor, length: rep.range.location - cursor))
            let escaped = PathMarkdown.escaped(rep.name)
            out += "[\(PersonRefs.pillMark)\(escaped)](\(url.absoluteString))"
            cursor = NSMaxRange(rep.range)
            matched.insert(rep.query)
        }
        guard !matched.isEmpty else { return (line, []) }
        out += ns.substring(from: cursor)
        return (out, matched)
    }

    private static let markdownPersonLinkRegex = try! NSRegularExpression(
        pattern: #"(?<!!)\[([^\]]+)\]\(\s*<?(persona://person/[^)\s>]+)>?\s*(?:"[^"]*")?\)"#,
        options: .caseInsensitive
    )
    private static let barePersonLinkRegex = try! NSRegularExpression(
        pattern: #"persona://person/(?:[a-z0-9][a-z0-9_-]{0,31}/)?[^/?#\s)"'`<>]{1,128}"#,
        options: .caseInsensitive
    )
}
