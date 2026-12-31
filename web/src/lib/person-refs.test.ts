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
      "Please sync with `alice_chen`, @octocat, and [Carol](persona://person/lark/u_carol).",
      "Ignore `src/index.ts`, `useState`, and `return`.",
      "```ts",
      "const secret_user = '@inside_fence';",
      "```",
    ].join("\n");
    expect(extractMarkdownPersonCandidates(md)).toEqual([
      "persona://person/lark/u_carol",
      "alice_chen",
      "@octocat",
    ]);
  });
});
