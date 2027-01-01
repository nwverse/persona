import { describe, expect, it } from "vitest";
import {
  codePersonCandidate,
  extractMarkdownPersonCandidates,
  findTextPersonRefs,
  parsePersonaPersonHref,
} from "./person-refs";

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
});
