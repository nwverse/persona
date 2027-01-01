import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  codePersonCandidate,
  extractMarkdownPersonCandidates,
  findTextPersonRefs,
  parsePersonaPersonHref,
} from "./person-refs";

type FixtureString = string | { prefix: string; repeat: string; count: number };

function expandFixtureString(v: FixtureString): string {
  return typeof v === "string" ? v : v.prefix + v.repeat.repeat(v.count);
}

const peopleLookupBoundsFixture = JSON.parse(
  readFileSync(new URL("../../../spec/fixtures/people-lookup-bounds/cases.json", import.meta.url), "utf8"),
) as {
  version: number;
  parse_href_cases: {
    name: string;
    input: { href: FixtureString };
    expected: { query: FixtureString; source: string | null } | null;
  }[];
};

describe("person-refs candidate extraction", () => {
  it("accepts plausible handles and @mentions while rejecting code, paths, domains, and numbers", () => {
    expect(codePersonCandidate("alice_chen")).toEqual({ query: "alice_chen" });
    expect(codePersonCandidate("octo-cat")).toEqual({ query: "octo-cat" });
    expect(codePersonCandidate("@octocat")).toEqual({ query: "@octocat" });
    expect(codePersonCandidate("alice.z")).toEqual({ query: "alice.z" });

    // Without provider-declared prefixes, `<prefix>:<id>` shorthands are rejected (fail closed).
    expect(codePersonCandidate("github:octocat")).toBeNull();
    expect(codePersonCandidate("dir:alice_chen")).toBeNull();

    // With provider-declared prefixes (including third-party prefixes like `dir`), `<prefix>:<id>` is accepted.
    const declared = ["github", "gh", "dir"];
    expect(codePersonCandidate("github:octocat", declared)).toEqual({ query: "github:octocat", source: "github" });
    expect(codePersonCandidate("gh:octo-cat", declared)).toEqual({ query: "gh:octo-cat", source: "gh" });
    expect(codePersonCandidate("GH:@octocat", declared)).toEqual({ query: "gh:octocat", source: "gh" });
    expect(codePersonCandidate("dir:alice.42", declared)).toEqual({ query: "dir:alice.42", source: "dir" });
    // Undeclared prefix stays rejected even when other prefixes are active.
    expect(codePersonCandidate("other:alice", declared)).toBeNull();

    for (const bad of [
      "src/app.tsx",
      "README.md",
      "config.json",
      "a.b.c",
      "123456",
      "deadbeef123",
      "v1.2.3",
      "MAX_RETRIES",
      "useState",
      "PathLinks",
      "return",
      "const",
      "localhost",
      "localhost:8080",
      "http://example.com",
      "https://github.com/octocat",
      "C:\\Users\\alice",
      "a:b",
      "foo:bar",
      "type:string",
      "github:a",
      "github:-bad",
      "github:bad-",
      "github:a..b",
      "github:foo/bar",
      "foo bar",
      "--flag",
      "a",
    ]) {
      expect(codePersonCandidate(bad, declared), `expected ${bad} to be rejected`).toBeNull();
    }
  });

  it("parses explicit persona://person/<source>/<id> and source-less persona://person/<id> links preserving intent", () => {
    expect(parsePersonaPersonHref("persona://person/github/octocat")).toEqual({
      query: "persona://person/github/octocat",
      source: "github",
    });
    expect(parsePersonaPersonHref("persona://person/lark/u_42")).toEqual({
      query: "persona://person/lark/u_42",
      source: "lark",
    });
    expect(parsePersonaPersonHref("persona://person/alice_chen")).toEqual({
      query: "persona://person/alice_chen",
      source: undefined,
    });
    expect(parsePersonaPersonHref("https://github.com/octocat")).toBeNull();
  });

  it("enforces the 128-rune full-query upper bound on persona://person/... links without affecting sibling candidates", () => {
    // Source-less: "persona://person/" is 17 runes -> max id is 111 runes (17 + 111 = 128).
    const maxSourcelessId = "a".repeat(111);
    expect(parsePersonaPersonHref(`persona://person/${maxSourcelessId}`)).toEqual({
      query: `persona://person/${maxSourcelessId}`,
      source: undefined,
    });
    expect(parsePersonaPersonHref(`persona://person/${"a".repeat(112)}`)).toBeNull();
    // 120-char ID would expand to 137 runes and previously caused hub 400 on the whole batch.
    const longId120 = "u".repeat(120);
    expect(parsePersonaPersonHref(`persona://person/${longId120}`)).toBeNull();

    // Source-scoped: "persona://person/github/" is 24 runes -> max id is 104 runes (24 + 104 = 128).
    const maxGithubId = "b".repeat(104);
    expect(parsePersonaPersonHref(`persona://person/github/${maxGithubId}`)).toEqual({
      query: `persona://person/github/${maxGithubId}`,
      source: "github",
    });
    expect(parsePersonaPersonHref(`persona://person/github/${"b".repeat(105)}`)).toBeNull();
    expect(parsePersonaPersonHref(`persona://person/lark/${longId120}`)).toBeNull();

    // Astral Unicode code points count as 1 rune each (matching Go utf8.RuneCountInString), not 2 UTF-16 code units.
    // "persona://person/" (17) + 111 astral code points = 128 runes (239 UTF-16 code units) -> accepted.
    const maxAstralId = "😀".repeat(111);
    expect(parsePersonaPersonHref(`persona://person/${maxAstralId}`)).toEqual({
      query: `persona://person/${maxAstralId}`,
      source: undefined,
    });
    expect(parsePersonaPersonHref(`persona://person/${"😀".repeat(112)}`)).toBeNull();

    // Percent-encoded UTF-8 whose decoded full URI fits within 128 runes is accepted; over 128 decoded runes is rejected.
    // 50-rune '€' encodes to 450 ASCII chars (> 384) while decoded full URI is 17 + 50 = 67 runes (<= 128).
    const encodedFits = encodeURIComponent("€".repeat(50));
    expect(parsePersonaPersonHref(`persona://person/${encodedFits}`)).toEqual({
      query: `persona://person/${"€".repeat(50)}`,
      source: undefined,
    });
    // Worst-case 111 percent-encoded 4-byte UTF-8 code points (1332 ASCII chars -> 17 + 111 = 128 runes).
    const encodedMaxAstral = encodeURIComponent("😀".repeat(111));
    expect(parsePersonaPersonHref(`persona://person/${encodedMaxAstral}`)).toEqual({
      query: `persona://person/${"😀".repeat(111)}`,
      source: undefined,
    });
    expect(parsePersonaPersonHref(`persona://person/${encodeURIComponent("😀".repeat(112))}`)).toBeNull();

    // Markdown batch extraction drops only the overlong link and keeps valid sibling candidates intact.
    const md = [
      `[TooLong](persona://person/${longId120})`,
      `[TooLongScoped](persona://person/lark/${longId120})`,
      `[Valid](persona://person/alice_chen)`,
      `and \`bob_li\`.`,
    ].join(" ");
    expect(extractMarkdownPersonCandidates(md)).toEqual(["persona://person/alice_chen", "bob_li"]);
  });

  it("finds plain-text @mentions without matching email addresses", () => {
    const refs = findTextPersonRefs("Ask @octocat and send mail to bob@example.com, cc @alice_chen.");
    expect(refs.map((r) => r.query)).toEqual(["@octocat", "@alice_chen"]);
  });

  it("extracts candidates from Markdown using declared prefixes while skipping fenced code blocks", () => {
    const md = [
      "Please sync with `alice_chen`, `github:octocat`, `dir:bob_li`, `unknown:charlie`, @octocat, [Dana](persona://person/dana), and [Carol](persona://person/lark/u_carol).",
      "Ignore `src/index.ts`, `useState`, `return`, `localhost:8080`, and `type:string`.",
      "```ts",
      "const secret_user = '@inside_fence';",
      "```",
    ].join("\n");
    expect(extractMarkdownPersonCandidates(md, ["github", "dir"])).toEqual([
      "persona://person/dana",
      "persona://person/lark/u_carol",
      "alice_chen",
      "github:octocat",
      "dir:bob_li",
      "@octocat",
    ]);
  });

  it("replays every shared spec/fixtures/people-lookup-bounds parse_href case", () => {
    expect(peopleLookupBoundsFixture.version).toBe(1);
    expect(peopleLookupBoundsFixture.parse_href_cases.length).toBeGreaterThan(0);
    for (const tc of peopleLookupBoundsFixture.parse_href_cases) {
      const actual = parsePersonaPersonHref(expandFixtureString(tc.input.href));
      const expected = tc.expected
        ? {
            query: expandFixtureString(tc.expected.query),
            source: tc.expected.source ?? undefined,
          }
        : null;
      expect(actual, tc.name).toEqual(expected);
    }
  });
});
