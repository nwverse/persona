# `people_lookup` query bounds and URI parsing

Shared boundary fixtures for `persona://person/...` URI parsing, 128-code-point query bounds (`maxQueryRunes = 128` in `server/internal/extmgr/peoplelookup/service.go` and `schema/extension/people_lookup.schema.json`), older-hub bare-ID fallback, and Hub `providerWireQuery` rewriting.

Replayed by:
- **Server (Go)**: `server/internal/extmgr/peoplelookup/service_test.go` (`TestPeopleLookupQueryBoundsFixtures`)
- **Web (TypeScript)**: `web/src/lib/person-refs.test.ts` and `web/src/lib/people-lookup.test.tsx`
- **Android (Kotlin)**: `android/core/domain/src/test/kotlin/persona/core/domain/PersonRefsTest.kt` and `android/core/data/src/test/kotlin/persona/core/data/PeopleLookupRepositoryTest.kt`

## Rules

| Rule | Cases |
| --- | --- |
| Full normalized `persona://person/<id>` query must be `<= 128` Unicode code points (`17 + 111 = 128` fits; `112` or `120` overflows and returns `null`). | `sourceless_111_fits`, `sourceless_112_rejected`, `sourceless_120_rejected` |
| Full normalized `persona://person/<source>/<id>` query must be `<= 128` Unicode code points (`24 + 104 = 128` fits for `github`; `105` overflows). | `scoped_github_104_fits`, `scoped_github_105_rejected`, `scoped_lark_120_rejected` |
| Code points (Go runes / JSON Schema `maxLength`), not UTF-16 code units, govern the 128-rune bound (astral `😀` counts as 1 code point). | `sourceless_astral_111_fits`, `sourceless_astral_112_rejected` |
| Percent-encoded UTF-8 IDs up to worst-case 4-byte expansion (`111 * 12 = 1332` raw ASCII chars) decode before the 128-code-point check. | `percent_encoded_euro_50_fits`, `percent_encoded_astral_111_fits`, `percent_encoded_astral_112_rejected` |
| Control characters (`\r`, `\n`, `\u0000`) and malformed URIs are rejected. | `control_newline_rejected`, `extra_segment_rejected`, `non_persona_scheme_rejected` |
| Legacy older-hub (`supports_sourceless_uri: false`) bare-ID fallback vs newer-hub (`supports_sourceless_uri: true`) wire bound skips only overlong wire queries without failing sibling candidates. | `legacy_hub_120_bare_fallback`, `modern_hub_120_sourceless_skipped`, `legacy_hub_129_bare_skipped` |
| Hub `providerWireQuery` enforces `<= 128` runes after rewriting source-less URIs or source-scoped bare queries, never fabricates a prefix when `prefixes` is empty, and never double-wraps already-scoped URIs. | `hub_sourceless_gh_108_fits`, `hub_sourceless_gh_109_skipped`, `hub_sourceless_prefixless_110_bare`, `hub_scoped_bare_gh_108_fits`, `hub_scoped_bare_gh_109_skipped`, `hub_scoped_bare_prefixless_120_kept`, `hub_already_scoped_unchanged` |

## Format

`cases.json` uses `{"version": 1, "parse_href_cases": [...], "client_wire_cases": [...], "provider_wire_cases": [...]}`.
String inputs use compact `{"prefix": "...", "repeat": "x", "count": N}` descriptors where long repeated strings would otherwise bloat the fixture; consumers expand `prefix + repeat.repeat(count)`.

All data is synthetic.

## Verification

- Go: `cd server && go test -race -count=1 ./internal/extmgr/peoplelookup/... -v`
- Web: `cd web && npx vitest run src/lib/person-refs.test.ts src/lib/people-lookup.test.tsx`
- Android: `cd android && ./gradlew :core:domain:test :core:data:testDebugUnitTest --tests persona.core.domain.PersonRefsTest --tests persona.core.data.PeopleLookupRepositoryTest`
