// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { storeDraft, setQuotes, storedQuotes } from "./drafts";
import { setWindowDraftWriter } from "./draft-persistence";
import { persistSpaceProDraft, restoreSpaceProDrafts } from "./spacepro-drafts";

const makeOrigin = (letter: string) => `http://p-${letter.repeat(32)}.persona.localhost:41000`;
function open(origin: string, pathname = "/", native = true) {
  vi.stubGlobal("location", new URL(pathname, origin));
  vi.stubGlobal("navigator", { userAgent: native ? "fixture PersonaSpacePro/1" : "ordinary browser" });
}

beforeEach(() => localStorage.clear());
afterEach(() => { setWindowDraftWriter(undefined); vi.unstubAllGlobals(); });

it("restores only saved composer words and quote lists into a fresh window and clears sent drafts", async () => {
  let values: Record<string, string> = {};
  const writes: Array<{ key: string; value: string | null; changedAt: number }> = [];
  const transport = vi.fn(async (path: string, init: RequestInit) => {
    expect(path).toBe("/__workspace/drafts");
    expect(init.credentials).toBe("same-origin");
    expect(new Headers(init.headers).has("Authorization")).toBe(false);
    if (init.method === "POST") {
      const change = JSON.parse(String(init.body)) as (typeof writes)[number];
      writes.push(change);
      if (change.value === null) delete values[change.key]; else values[change.key] = change.value;
      return new Response(null, { status: 204 });
    }
    return Response.json({ ...values, "persona.token": "invalid fixture" });
  });
  vi.stubGlobal("fetch", transport);
  open(makeOrigin("a"));
  await restoreSpaceProDrafts();
  storeDraft("computer/session", "一段未发送的文字");
  setQuotes("computer/session", [{ text: "所选行" }]);
  expect(writes.map(w => w.key)).toEqual(["draft:computer/session", "quote:computer/session"]);
  localStorage.clear();
  open(makeOrigin("b"));
  await restoreSpaceProDrafts();
  expect(localStorage.getItem("draft:computer/session")).toBe("一段未发送的文字");
  expect(storedQuotes("computer/session")[0]?.text).toBe("所选行");
  expect(localStorage.getItem("persona.token")).toBeNull();

  storeDraft("computer/session", "");
  setQuotes("computer/session", []);
  await restoreSpaceProDrafts();
  expect(localStorage.getItem("draft:computer/session")).toBeNull();
  expect(storedQuotes("computer/session")).toEqual([]);
  expect(writes.every((r, i) => i === 0 || r.changedAt > writes[i - 1].changedAt)).toBe(true);

  values = {};
  localStorage.setItem("draft:another", "previous window");
  localStorage.setItem("ordinary-setting", "preserved");
  await restoreSpaceProDrafts();
  expect(localStorage.getItem("draft:another")).toBeNull();
  expect(localStorage.getItem("ordinary-setting")).toBe("preserved");
});

it("leaves ordinary browsers and standalone screen windows on their existing local behavior", async () => {
  const transport = vi.fn();
  vi.stubGlobal("fetch", transport);
  for (const [url, path, native] of [
    ["https://hub.example", "/", true], [makeOrigin("d"), "/screen/fixture", true], [makeOrigin("a"), "/", false],
  ] as const) {
    open(url, path, native);
    storeDraft("m/s", "local only");
    await restoreSpaceProDrafts();
    expect(localStorage.getItem("draft:m/s")).toBe("local only");
  }
  open(makeOrigin("a"));
  persistSpaceProDraft("persona.token", { getItem: () => { throw new Error("should not read"); } });
  expect(transport).not.toHaveBeenCalled();
});

it("keeps an already open window usable if the keystore is unavailable", async () => {
  open(makeOrigin("a"));
  localStorage.setItem("draft:m/s", "typed during recovery");
  vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new Error("fixture unavailable")));
  await restoreSpaceProDrafts();
  expect(localStorage.getItem("draft:m/s")).toBe("typed during recovery");
});
