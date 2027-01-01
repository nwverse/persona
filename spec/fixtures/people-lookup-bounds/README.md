# `people_lookup` query bounds and URI parsing

Shared boundary fixtures for `persona://person/...` URI parsing, 128-code-point query bounds (`maxQueryRunes = 128` in `server/internal/extmgr/peoplelookup/service.go` and `schema/extension/people_lookup.schema.json`), older-hub bare-ID fallback, and Hub `providerWireQuery` rewriting.

Replayed by:
- **Server (Go)**: `server/internal/extmgr/peoplelookup/service_test.go` (`TestPeopleLookupQueryBoundsFixtures`)
- **Web (TypeScript)**: `web/src/lib/person-refs.test.ts` and `web/src/lib/people-lookup.test.tsx`
- **Android (Kotlin)**: `android/core/domain/src/test/kotlin/persona/core/domain/PersonRefsTest.kt` and `android/core/data/src/test/kotlin/persona/core/data/PeopleLookupRepositoryTest.kt`

## Rules

| Rule | Cases |
| --- | --- |
| Source-less `persona://person/<id>` parsing allows decoded bare IDs up to 128 Unicode code points (`111`, `112`, `120`, `128` accepted; `129` rejected) so older-hub bare-ID fallback remains reachable in `resolveBatch`. | `sourceless_111_fits`, `sourceless_112_parsed_for_legacy_fallback`, `sourceless_120_parsed_for_legacy_fallback`, `sourceless_128_parsed_for_legacy_fallback`, `sourceless_129_rejected` |
| Source-scoped `persona://person/<source>/<id>` parsing enforces the exact 128-code-point full-query bound immediately (`24 + 104 = 128` fits for `github`; `105` and `lark` + `120` rejected). | `scoped_github_104_fits`, `scoped_github_105_rejected`, `scoped_lark_120_rejected` |
| Code points (Go runes / JSON Schema `maxLength`), not UTF-16 code units, govern the 128-rune bound (astral `😀` counts as 1 code point). | `sourceless_astral_111_fits`, `sourceless_astral_128_parsed`, `sourceless_astral_129_rejected` |
| Percent-encoded UTF-8 IDs up to worst-case 4-byte expansion (`128 * 12 = 1536` raw ASCII chars) decode before the 128-code-point check. | `percent_encoded_euro_50_fits`, `percent_encoded_astral_128_fits`, `percent_encoded_astral_129_rejected` |
| Control characters (`\r`, `\n`, `\u0000`) and malformed URIs are rejected. | `control_newline_rejected`, `extra_segment_rejected`, `non_persona_scheme_rejected` |
| Client `resolveBatch` enforces `<= 128` Unicode code points on the final wire query *after* older-hub bare-ID fallback: older hubs (`supports_sourceless_uri: false`) send 112–128-rune bare IDs and skip 129+ bare IDs; newer hubs (`supports_sourceless_uri: true`) send `<= 111`-rune source-less URIs and skip 112–128-rune source-less URIs without failing sibling candidates. | `legacy_hub_120_bare_fallback`, `legacy_hub_128_bare_fallback`, `legacy_hub_129_bare_skipped`, `modern_hub_111_sourceless_sent`, `modern_hub_112_sourceless_skipped`, `modern_hub_120_sourceless_skipped` |
| Hub `providerWireQuery` enforces `<= 128` runes after rewriting source-less URIs or source-scoped bare queries, never fabricates a prefix when `prefixes` is empty, and never double-wraps already-scoped URIs. | `hub_sourceless_gh_108_fits`, `hub_sourceless_gh_109_skipped`, `hub_sourceless_prefixless_110_bare`, `hub_scoped_bare_gh_108_fits`, `hub_scoped_bare_gh_109_skipped`, `hub_scoped_bare_prefixless_120_kept`, `hub_already_scoped_unchanged` |

## Format

`cases.json` uses `{"version": 1, "parse_href_cases": [...], "client_wire_cases": [...], "provider_wire_cases": [...]}`.
String inputs use compact `{"prefix": "...", "repeat": "x", "count": N}` descriptors where long repeated strings would otherwise bloat the fixture; consumers expand `prefix + repeat.repeat(count)`.

All data is synthetic.

## Verification

- Go: `cd server && go test -race -count=1 ./internal/extmgr/peoplelookup/... -v`
- Web: `cd web && npx vitest run src/lib/person-refs.test.ts src/lib/people-lookup.test.tsx`
- Android: `cd android && ./gradlew :core:domain:test :core:data:testDebugUnitTest --tests persona.core.domain.PersonRefsTest --tests persona.core.data.PeopleLookupRepositoryTest`
