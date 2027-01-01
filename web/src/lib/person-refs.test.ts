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
    expect(codePersonCandidate("github:octocat")).toEqual({ query: "github:octocat", source: "github" });
    expect(codePersonCandidate("gh:octo-cat")).toEqual({ query: "gh:octo-cat", source: "gh" });
    expect(codePersonCandidate("GH:@octocat")).toEqual({ query: "gh:octocat", source: "gh" });
    expect(codePersonCandidate("lark:alice_chen")).toEqual({ query: "lark:alice_chen", source: "lark" });
    expect(codePersonCandidate("feishu:ou_12345")).toEqual({ query: "feishu:ou_12345", source: "feishu" });
    expect(codePersonCandidate("larkx:alice.42")).toEqual({ query: "larkx:alice.42", source: "larkx" });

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
      expect(codePersonCandidate(bad), `expected ${bad} to be rejected`).toBeNull();
    }
  });

  it("parses explicit persona://person/<source>/<id> and persona://person/<id> links", () => {
    expect(parsePersonaPersonHref("persona://person/github/octocat")).toEqual({
      query: "persona://person/github/octocat",
      source: "github",
    });
    expect(parsePersonaPersonHref("persona://person/lark/u_42")).toEqual({
      query: "persona://person/lark/u_42",
      source: "lark",
    });
    expect(parsePersonaPersonHref("persona://person/alice_chen")).toEqual({
      query: "alice_chen",
      source: undefined,
    });
    expect(parsePersonaPersonHref("https://github.com/octocat")).toBeNull();
  });

  it("finds plain-text @mentions without matching email addresses", () => {
    const refs = findTextPersonRefs("Ask @octocat and send mail to bob@example.com, cc @alice_chen.");
    expect(refs.map((r) => r.query)).toEqual(["@octocat", "@alice_chen"]);
  });

  it("extracts candidates from Markdown while skipping fenced code blocks", () => {
    const md = [
      "Please sync with `alice_chen`, `github:octocat`, `lark:bob_li`, @octocat, and [Carol](persona://person/lark/u_carol).",
      "Ignore `src/index.ts`, `useState`, `return`, `localhost:8080`, and `type:string`.",
      "```ts",
      "const secret_user = '@inside_fence';",
      "```",
    ].join("\n");
    expect(extractMarkdownPersonCandidates(md)).toEqual([
      "persona://person/lark/u_carol",
      "alice_chen",
      "github:octocat",
      "lark:bob_li",
      "@octocat",
    ]);
  });
});
