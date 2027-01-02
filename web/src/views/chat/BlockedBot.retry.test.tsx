// @vitest-environment jsdom
// "Try again" and the check of a chat whose bot is open again, against a block that comes while their answer is out (#52035): an answer
// from before it clears nothing, and who asks after it asks anew. Only the hub is made up here.
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { personalAgentDraftKey, type AgentSession } from "../../lib/agents";
import { handleUnauthorized, setToken } from "../../lib/api";
import { checkRow, resetBotBlockedForTests, voided } from "../../lib/bot-blocked";
import { again, botNews, bots, shut, shutChanged } from "../../lib/bot-shut";
import { storedPageDraft, storePageDraft } from "../../lib/drafts";
import { exactSession } from "../../lib/runtime-session";
import { getSession, reset } from "../../lib/store";
import type { Session } from "../../lib/types";
import { AgentConversation } from "../agents/AgentsView";
import { DeletedConversation } from "../DeletedConversation";
import { BlockedBot } from "./BlockedBot";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const ID = "bot_a:endpoint", TWIN = "bot_twin:endpoint", CHAT = "m1/side";
const row = (blocked = false, id = ID, botId = "b1") => ({ id, source: id, sessionKey: "endpoint", provider: "bot", title: "Helper", canSend: true, unreadCount: 0, rankTimeMs: 1, bot: { botId, machineId: "m1", status: "idle", ...(blocked && { blocked }) } }) as AgentSession;
const chat = (blocked = false) => ({ machine_id: "m1", session_id: "side", title: "Login page", cwd: "/w", status: "idle", bot: { id: "b1", name: "Helper", ...(blocked && { blocked }) } }) as unknown as Session;

interface Read { path: string; answer: (body: unknown, status?: number) => Promise<void> }
/** `lists`: the lists of bots that are held back, when a test holds them. */
let host: HTMLDivElement, root: Root, asked: string[], reads: Read[], lists: (() => void)[] | undefined;
const ROW = `/agents/sessions/${ID}`, LOOKUP = "/sessions?";
const settle = () => act(async () => { for (let i = 0; i < 6; i++) await new Promise((r) => setTimeout(r)); });
const count = (path: string) => asked.filter((p) => p === path || (path !== ROW && p.startsWith(path))).length;
/** The reads of that path that were sent, the oldest first. */
const of = (path: string) => reads.filter((r) => r.path.startsWith(path));
const found = (...sessions: Session[]) => ({ sessions, total: sessions.length, remove: [], has_more: false, revision: "s1" });

beforeEach(() => {
  localStorage.clear();
  setToken("t1");
  resetBotBlockedForTests();
  asked = [];
  reads = [];
  lists = undefined;
  vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
    const { pathname, search } = new URL(url, "http://hub"), path = decodeURIComponent(pathname.replace("/api/v1", "") + search);
    asked.push(path);
    if (lists && /^\/agents\/sessions(\?|$)/.test(path)) return new Promise<Response>((yes) => { lists!.push(() => yes(Response.json({ sessions: [] }))); });
    if (!/^\/agents\/sessions\/[^/]+$/.test(path) && !/session_id=side(&|$)/.test(path)) return Promise.resolve(Response.json(path.includes("/messages") ? { messages: [], hasMore: false } : path.startsWith("/agents/outbox") ? { outbox: [] } : { sessions: [] }));
    return new Promise<Response>((yes, no) => {
      init?.signal?.addEventListener("abort", () => no(new DOMException("aborted", "AbortError")));
      reads.push({ path, answer: async (body, status = 200) => { yes(Response.json(body, { status })); await settle(); } });
    });
  }));
  mount();
});
function mount() {
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
}
function close() {
  act(() => root.unmount());
  host.remove();
}
afterEach(() => {
  close();
  reset();
  vi.unstubAllGlobals();
});
const draw = async (node: ReactNode) => {
  await act(async () => root.render(node));
  await act(async () => { await vi.dynamicImportSettled(); });
  await settle();
};
const tell = async (...news: Parameters<typeof botNews>[0][]) => { await act(async () => news.forEach(botNews)); await settle(); };
const notice = () => host.querySelectorAll("[data-bot-blocked]").length;
const button = (at = 0) => host.querySelectorAll<HTMLButtonElement>("[data-bot-blocked] [role=status] button")[at];
/** The lists that were held back come now. */
const release = async () => { await act(async () => lists!.splice(0).forEach((come) => come())); await settle(); };
const tryAgain = async (at = 0) => { await act(async () => button(at).click()); await settle(); };

describe("the page of a bot's row that no loaded list has", () => {
  const page = <AgentConversation id={ID} />;
  const untouched = () => {
    expect([notice(), count(`${ROW}/messages`), count("/agents/outbox")]).toEqual([1, 0, 0]);
    expect(host.querySelector<HTMLTextAreaElement>("textarea")?.disabled ?? true).toBe(true);
    expect(storedPageDraft(personalAgentDraftKey(ID))).toBe("Ask Mia first");
  };
  beforeEach(async () => {
    storePageDraft(personalAgentDraftKey(ID), "Ask Mia first");
    botNews({ rows: [row(true)] });
    await draw(page);
  });

  it.each([
    ["its own row", { rows: [row(true)] }],
    ["another row of its bot", { rows: [row(true, TWIN)] }],
    ["a refusal", { refused: `/agents/sessions/${encodeURIComponent(ID)}/messages` }],
  ])("keeps the notice of a block that %s tells while Try again is out, until an answer from after it", async (_, news) => {
    await tryAgain();
    expect(count(ROW)).toBe(1);
    await tell(news);
    await of(ROW)[0].answer({ session: row() });
    untouched();
    await tryAgain();
    expect(count(ROW)).toBe(2);
    untouched();
    await of(ROW)[1].answer({ session: row() });
    expect([notice(), count(`${ROW}/messages`), count("/agents/outbox")]).toEqual([0, 1, 1]);
    expect(storedPageDraft(personalAgentDraftKey(ID))).toBe("Ask Mia first");
  });

  it("does so when it was closed, signed in anew and opened again meanwhile, and the next try asks anew beside the old one", async () => {
    await tryAgain();
    close();
    resetBotBlockedForTests();
    await tell({ rows: [row(true)] });
    mount();
    await draw(page);
    await tryAgain();
    expect(count(ROW)).toBe(2);
    await of(ROW)[0].answer({ session: row() });
    untouched();
    await of(ROW)[1].answer({ session: row() });
    expect([notice(), count(`${ROW}/messages`), count("/agents/outbox")]).toEqual([0, 1, 1]);
  });

  it("is opened by its answer whatever is said of another bot, or of a chat alone, meanwhile", async () => {
    await tryAgain();
    await tell({ rows: [row(true, "bot_b:endpoint", "b2")] }, { refused: "/sessions/m1/other/items" });
    await of(ROW)[0].answer({ session: row() });
    expect([notice(), count(ROW), count(`${ROW}/messages`)]).toEqual([0, 1, 1]);
    expect([shut.has("bot_b:endpoint"), shut.has("m1/other")]).toEqual([true, true]);
  });

  it("asks once for two views of it, also with a block of another bot in between", async () => {
    await draw(<><AgentConversation key="a" id={ID} /><AgentConversation key="b" id={ID} /></>);
    await tryAgain();
    await tell({ rows: [row(true, "bot_b:endpoint", "b2")] });
    await tryAgain(1);
    expect(count(ROW)).toBe(1);
    await of(ROW)[0].answer({ session: row() });
    expect(notice()).toBe(0);
  });
});

describe("a chat whose bot is open again", () => {
  const page = <DeletedConversation mid="m1" sid="side" />;
  const reopen = () => tell({ rows: [row()] });
  const untouched = () => {
    expect([notice(), shut.has(CHAT), getSession("m1", "side")]).toEqual([1, true, undefined]);
    expect(host.textContent).toContain("Ask Mia first");
  };
  beforeEach(async () => {
    storePageDraft(CHAT, "Ask Mia first");
    botNews({ chats: [chat()] });
    botNews({ rows: [row(true)] });
    await draw(page);
    expect(asked).toEqual([]);
    await reopen();
    expect(count(LOOKUP)).toBe(1);
  });

  it.each([
    ["its bot's row", { rows: [row(true)] }],
    ["its own row", { chats: [chat(true)] }],
    ["a refusal", { refused: "/sessions/m1/side/items" }],
  ])("keeps the notice of a block that %s tells while it is checked, and is checked anew after that", async (told, news) => {
    await tell(news);
    await of(LOOKUP)[0].answer(found(chat()));
    untouched();
    expect(count(LOOKUP)).toBe(1); // nothing is read inside a block
    await (told === "its bot's row" ? reopen() : tryAgain());
    expect(count(LOOKUP)).toBe(2);
    untouched();
    await of(LOOKUP)[1].answer(found(chat()));
    expect([notice(), shut.has(CHAT), storedPageDraft(CHAT)]).toEqual([0, false, "Ask Mia first"]);
    expect(count(LOOKUP)).toBe(2);
  });

  it("does so when it was closed, signed in anew and opened again meanwhile, and the next check asks anew beside the old one", async () => {
    close();
    resetBotBlockedForTests();
    await tell({ chats: [chat()] }, { rows: [row(true)] });
    mount();
    await draw(page);
    await reopen();
    expect(count(LOOKUP)).toBe(2);
    await of(LOOKUP)[0].answer(found(chat()));
    untouched();
    await of(LOOKUP)[1].answer(found(chat()));
    expect([notice(), shut.has(CHAT)]).toEqual([0, false]);
  });

  it("is checked anew when a block came and went before this was drawn again", async () => {
    await tell({ rows: [row(true)] }, { rows: [row()] });
    expect([count(LOOKUP), again.has(CHAT)]).toEqual([2, true]);
    await of(LOOKUP)[0].answer(found(chat()));
    untouched();
    await of(LOOKUP)[1].answer(found(chat()));
    expect(notice()).toBe(0);
  });

  it("takes no answer that somebody else asked for before the block", async () => {
    await tell({ rows: [row(true)] });
    close();
    mount();
    const theirs = exactSession("m1", "side"); // another part of the page, which nothing makes void
    await settle();
    expect(count(LOOKUP)).toBe(2);
    await tell({ rows: [row(true)] });
    await draw(page);
    await reopen();
    expect(count(LOOKUP)).toBe(3);
    await of(LOOKUP)[1].answer(found(chat()));
    expect((await theirs)?.session_id).toBe("side");
    untouched();
    await of(LOOKUP)[2].answer(found(chat()));
    expect(notice()).toBe(0);
  });

  it("is asked for once by two views of it, and opened whatever is said of another bot", async () => {
    await draw(<>{page}<DeletedConversation mid="m1" sid="side" /></>);
    await tell({ rows: [row(true, "bot_b:endpoint", "b2")] });
    expect(count(LOOKUP)).toBe(1);
    await of(LOOKUP)[0].answer(found(chat()));
    expect(notice()).toBe(0);
  });
});

describe("a chat that only a refusal closed, so that nobody knows whose it is", () => {
  const page = <DeletedConversation mid="m1" sid="side" />;
  /** Whose it is, the answer says all the same, which counts while that bot is blocked. */
  const untouched = () => expect([notice(), shut.get(CHAT), getSession("m1", "side")]).toEqual([1, bots.has("m1/b1") ? "!m1/b1" : "!", undefined]);
  beforeEach(async () => {
    botNews({ refused: "/sessions/m1/side/items" });
    await draw(page);
  });

  it.each([["is blocked", [row(true)]], ["is blocked and open again", [row(true), row()]]])("takes no answer that names a bot which %s since it was asked for", async (_, rows) => {
    await tryAgain();
    for (const one of rows) await tell({ rows: [one] });
    await of(LOOKUP)[0].answer(found(chat()));
    untouched();
    expect(count(LOOKUP)).toBe(1);
    await tell({ rows: [row()] });
    await tryAgain();
    expect(count(LOOKUP)).toBe(2);
    await of(LOOKUP)[1].answer(found(chat()));
    expect([notice(), getSession("m1", "side")?.title]).toEqual([0, "Login page"]);
  });

  it("is opened by an answer that names another bot than the one that was blocked", async () => {
    await tryAgain();
    await tell({ rows: [row(true, "bot_b:endpoint", "b2")] });
    await of(LOOKUP)[0].answer(found(chat()));
    expect([notice(), count(LOOKUP)]).toEqual([0, 1]);
  });

  it.each([["open again", [row(true), row()], 2], ["still blocked", [row(true)], 1]])("is asked for anew by itself where it waits and that bot is %s, and not without an end", async (_, rows, times) => {
    close();
    await tell({ rows: [{ ...row(), bot: { ...row().bot!, sessionId: "side" } }] }); // it is that bot's Home Chat, and was told of alone
    resetBotBlockedForTests(); // a reload: that it waits is kept, whose it is is not
    expect(again.has(CHAT)).toBe(true);
    mount();
    await draw(page);
    expect(count(LOOKUP)).toBe(1);
    for (const one of rows) await tell({ rows: [one] });
    await of(LOOKUP)[0].answer(found(chat()));
    untouched();
    expect(count(LOOKUP)).toBe(times);
  });
});

// the block can have come after the read was sent, or before it: either way its end is newer than an answer that still says it
const ENDED = [["came and went", [row(true), row()]], ["was there and went", [row()]]] as const;
describe.each(ENDED)("an answer that says a block is on, of a bot that nobody knew it to be of, when that block %s meanwhile", (how, news) => {
  const before = async () => { if (how === "was there and went") await tell({ rows: [row(true, TWIN)] }); };
  const meanwhile = async () => { for (const { bot } of news) await tell({ rows: [row(bot!.blocked, TWIN)] }); };

  it("leaves a chat that waits waiting, and has it asked for anew by itself", async () => {
    await before();
    shut.set(CHAT, "!"); // as after a reload: that it waits is kept, whose it is is not
    again.add(CHAT);
    await draw(<DeletedConversation mid="m1" sid="side" />);
    expect(count(LOOKUP)).toBe(1);
    await meanwhile();
    await of(LOOKUP)[0].answer(found(chat(true)));
    expect([notice(), again.has(CHAT), shut.get(CHAT), getSession("m1", "side"), count(LOOKUP)]).toEqual([1, true, "!", undefined, 2]);
    await of(LOOKUP)[1].answer(found(chat()));
    expect([notice(), shut.has(CHAT), count(LOOKUP)]).toEqual([0, false, 2]);
  });

  it("does not block the bot again, nor close a chat of it that is open, and the row's next try opens it", async () => {
    await before();
    await tell({ refused: `/agents/sessions/${encodeURIComponent(ID)}/messages` });
    await draw(<AgentConversation id={ID} />);
    await tryAgain();
    await meanwhile();
    await tell({ chats: [chat()] });
    await of(ROW)[0].answer({ session: row(true) });
    expect([notice(), bots.has("m1/b1"), shut.has(CHAT), shut.get(ID), button().disabled]).toEqual([1, false, false, "!", false]);
    await tryAgain();
    expect(count(ROW)).toBe(2);
    await of(ROW)[1].answer({ session: row() });
    expect([notice(), count(`${ROW}/messages`)]).toEqual([0, 1]);
  });

  it("counts for nothing in a try that asks for the row first: the chat that waits is asked for all the same", async () => {
    await before();
    await tell({ refused: `/agents/sessions/${encodeURIComponent(ID)}/messages` });
    shut.set(CHAT, "!");
    again.add(CHAT);
    await draw(<BlockedBot mid="m1" sid="side" row={ID} />);
    await meanwhile();
    await of(ROW)[0].answer({ session: row(true) });
    expect([bots.has("m1/b1"), again.has(CHAT), count(LOOKUP)]).toEqual([false, true, 1]);
  });
});

describe("an answer that names a bot whose block is still on", () => {
  it.each([["says so", true], ["is from before it", false]])("closes the chat that waited with its bot, whose end has it asked for, when that %s", async (_, blocked) => {
    shut.set(CHAT, "!");
    again.add(CHAT);
    await draw(<DeletedConversation mid="m1" sid="side" />);
    await tell({ rows: [row(true)] });
    await of(LOOKUP)[0].answer(found(chat(blocked)));
    expect([notice(), again.has(CHAT), shut.get(CHAT), count(LOOKUP)]).toEqual([1, false, "!m1/b1", 1]);
    await tell({ rows: [row()] });
    expect(count(LOOKUP)).toBe(2);
    await of(LOOKUP)[1].answer(found(chat()));
    expect(notice()).toBe(0);
  });

  it("is the first word of that block: the bot is blocked with its chats", async () => {
    await tell({ refused: `/agents/sessions/${encodeURIComponent(ID)}/messages` }, { chats: [chat()] });
    await draw(<AgentConversation id={ID} />);
    await tryAgain();
    await tell({ rows: [row(true, "bot_b:endpoint", "b2")] }, { rows: [row(false, "bot_b:endpoint", "b2")] }); // another bot's block came and went
    await of(ROW)[0].answer({ session: row(true) });
    expect([notice(), bots.has("m1/b1"), shut.has(CHAT)]).toEqual([1, true, true]);
  });
});

describe("what is newer than a check and says that the chat is open", () => {
  beforeEach(async () => {
    botNews({ chats: [chat()] });
    botNews({ rows: [row(true)] });
    await draw(<DeletedConversation mid="m1" sid="side" />);
    await tell({ rows: [row()] });
    expect(count(LOOKUP)).toBe(1);
  });

  it.each([
    ["its own row", { chats: [chat()] }],
    ["its bot's row, which names it", { rows: [{ ...row(), bot: { ...row().bot!, sessionId: "side" } }] }],
  ])("is not undone by the late answer: %s", async (_, news) => {
    await tell(news);
    expect(shut.has(CHAT)).toBe(false);
    await of(LOOKUP)[0].answer(found(chat(true)));
    expect([shut.has(CHAT), getSession("m1", "side"), count(LOOKUP)]).toEqual([false, undefined, 1]);
  });
});

describe("the list of bots that Try again waits for first", () => {
  const PAGES = [["a row's page", <AgentConversation key="row" id={ID} />], ["a chat", <DeletedConversation key="chat" mid="m1" sid="side" />]] as const;
  const sent = () => asked.filter((path) => path === ROW || path.startsWith(LOOKUP)).length;

  it.each(PAGES)("comes when %s is closed: nothing more is asked", async (_, page) => {
    botNews({ chats: [chat()] });
    botNews({ rows: [row(true)] });
    await draw(page);
    lists = [];
    await tryAgain();
    expect(lists).toHaveLength(1);
    await act(async () => root.render(null));
    await release();
    expect([sent(), shut.has(ID), shut.has(CHAT)]).toEqual([0, true, true]);
  });

  it.each(PAGES)("comes when somebody else has signed in on %s: nothing is asked for them", async (_, page) => {
    botNews({ chats: [chat()] });
    botNews({ rows: [row(true)] });
    await draw(page);
    lists = [];
    await tryAgain();
    await act(async () => { setToken("t2"); });
    await settle();
    await release();
    expect([sent(), getSession("m1", "side")]).toEqual([0, undefined]);
  });

  it.each(PAGES)("comes when somebody else has signed in who has the same notice on %s: their next try is the first to ask", async (_, page) => {
    botNews({ chats: [chat()] });
    botNews({ rows: [row(true)] });
    await draw(page);
    lists = [];
    await tryAgain();
    await act(async () => { setToken("t2"); botNews({ chats: [chat()] }); botNews({ rows: [row(true)] }); });
    await release();
    expect([notice(), sent()]).toEqual([1, 0]);
    lists = undefined;
    await tryAgain();
    expect(sent()).toBe(1);
  });

  it("comes for another chat than the one that is shown by then: that one alone is asked for", async () => {
    botNews({ refused: "/sessions/m1/side/items" });
    botNews({ refused: "/sessions/m1/other/items" });
    await draw(<DeletedConversation mid="m1" sid="side" />);
    lists = [];
    await tryAgain();
    await act(async () => root.render(<DeletedConversation mid="m1" sid="other" />));
    await release();
    expect(sent()).toBe(0);
  });

  it("has a chat that waits asked for once all the same when the page began anew meanwhile", async () => {
    botNews({ chats: [chat()] });
    botNews({ rows: [row(true)] });
    botNews({ rows: [row()] });
    lists = [];
    await draw(<DeletedConversation mid="m1" sid="side" />);
    await act(async () => resetBotBlockedForTests());
    await release();
    await release();
    expect(count(LOOKUP)).toBe(1);
    await of(LOOKUP)[0].answer(found(chat()));
    expect(shut.has(CHAT)).toBe(false);
  });
});

describe("the row of its bot, which is read before a blocked chat", () => {
  beforeEach(async () => {
    botNews({ chats: [chat()] });
    botNews({ rows: [row(true)] });
    await draw(<DeletedConversation mid="m1" sid="side" />);
    await tryAgain();
    expect([count(ROW), count(LOOKUP)]).toEqual([1, 0]);
  });

  it.each([["that row", { rows: [row(true)] }], ["another row of the bot", { rows: [row(true, TWIN)] }], ["a refusal", { refused: `/agents/sessions/${encodeURIComponent(ID)}/messages` }]])("is void by a new block, told by %s: the chat is not asked for", async (_, news) => {
    await tell(news);
    await of(ROW)[0].answer({ session: row() });
    expect([notice(), count(ROW), count(LOOKUP)]).toEqual([1, 1, 0]);
    expect(button().disabled).toBe(false);
  });

  it.each([["open", row()], ["still blocked", row(true)]])("says %s when the chat is closed here by then: the chat is not asked for", async (_, session) => {
    await act(async () => root.render(null));
    await of(ROW)[0].answer({ session });
    expect(count(LOOKUP)).toBe(0);
  });

  it("is void by its own newer row without the mark: the chat waits then, and is asked for once", async () => {
    await tell({ rows: [row()] });
    expect([again.has(CHAT), count(LOOKUP)]).toEqual([true, 1]);
    await of(LOOKUP)[0].answer(found(chat()));
    expect(notice()).toBe(0);
  });

  it("is void by a word on itself alone: a chat that waits is asked for all the same", async () => {
    close();
    await tell({ refused: `/agents/sessions/${encodeURIComponent(ID)}/messages` }, { rows: [row(false, TWIN)] }); // the bot is open, that row is not
    expect([again.has(CHAT), shut.has(ID)]).toEqual([true, true]);
    mount();
    await draw(<DeletedConversation mid="m1" sid="side" />);
    expect([count(ROW), count(LOOKUP)]).toEqual([2, 0]);
    await tell({ refused: `/agents/sessions/${encodeURIComponent(ID)}/messages` });
    expect([count(ROW), count(LOOKUP)]).toEqual([2, 1]);
    await of(LOOKUP)[0].answer(found(chat()));
    expect(notice()).toBe(0);
  });

  // the hub signs the page out with the answer itself, before anything is drawn anew
  it.each([["with nothing left of it", false], ["and the same chat waits there", true]])("is answered that the sign-in is over, %s: nothing is asked under the old one", async (_, waits) => {
    let asks = 0;
    const before = handleUnauthorized(() => { // as lib/store.ts has it
      setToken(waits ? "t2" : "");
      if (waits) { shut.set(CHAT, "m1/b1"); again.add(CHAT); shutChanged(); }
      asks++;
      lists = []; // whoever asks from here on reads the list first
    });
    await of(ROW)[0].answer({ error: "unauthorized", code: "unauthorized" }, 401);
    handleUnauthorized(before);
    expect([asks, count(LOOKUP), lists!.length]).toEqual([1, 0, waits ? 1 : 0]);
    await release();
    expect(count(LOOKUP)).toBe(waits ? 1 : 0);
  });

  it.each([["another row of the bot", { rows: [row(true, TWIN)] }], ["a refusal of its messages", { refused: `/agents/sessions/${encodeURIComponent(ID)}/messages` }]])("is void by %s before its own refusal is read: the chat is not asked for", async (_, news) => {
    await act(async () => {
      void of(ROW)[0].answer({ error: "no", code: "bot_blocked" }, 403);
      botNews(news);
    });
    await settle();
    expect([notice(), count(LOOKUP)]).toEqual([1, 0]);
  });

  it("is void when another read of that row is refused: that is no answer to this one", async () => {
    await tell({ refused: `/agents/sessions/${encodeURIComponent(ID)}` });
    expect([notice(), count(LOOKUP)]).toEqual([1, 0]);
  });

  it("is refused itself: that is no newer word, and the chat is asked for as before", async () => {
    await of(ROW)[0].answer({ error: "no", code: "bot_blocked" }, 403);
    expect([notice(), count(ROW), count(LOOKUP)]).toEqual([1, 1, 1]);
  });
});

// A chat that was told of by itself (`!`) is not closed by what makes the read of its bot's row void, unless that is a new block of the bot
// or of the chat. Every order of up to three such words, at once while that row is out, against a plain model.
describe("a chat closed by its own refusal, whose bot's row is read first", () => {
  const REFUSED = { refused: `/agents/sessions/${encodeURIComponent(ID)}/messages` }, OWN = { refused: "/sessions/m1/side/items" };
  const WORDS = {
    "a refusal of that row": REFUSED,
    "that row without the mark": { rows: [row()] },
    "a block of the bot": { rows: [row(true, TWIN)] },
    "its end": { rows: [row(false, TWIN)] },
    "a refusal of the chat": OWN,
    "a block of another bot": { rows: [row(true, "bot_b:endpoint", "b2")] },
  } as const;
  type Word = keyof typeof WORDS;
  const news = (word: Word) => { const what = WORDS[word]; return "rows" in what ? { rows: what.rows.map((r) => ({ ...r })) } : what; }; // a row says something once
  const start = async (blocked: boolean) => {
    botNews({ chats: [chat()] });
    botNews({ rows: [row(true)] });
    if (!blocked) { botNews(REFUSED); botNews({ rows: [row(false, TWIN)] }); } // the bot is open, that row is not
    botNews(OWN);
    await draw(<DeletedConversation mid="m1" sid="side" />);
    await tryAgain();
    expect([shut.get(CHAT), again.has(CHAT), shut.has(ID), bots.has("m1/b1"), count(ROW), count(LOOKUP)]).toEqual(["!m1/b1", false, true, blocked, 1, 0]);
  };

  it.each((["a refusal of that row", "that row without the mark"] as const).flatMap((word) => [[word, "open", false], [word, "blocked", true]] as const))("is asked for after %s, with its bot %s, and opens with it", async (word, _, blocked) => {
    await start(blocked);
    await tell(news(word));
    expect([notice(), count(ROW), count(LOOKUP)]).toEqual([1, 1, 1]);
    await of(LOOKUP)[0].answer(found(chat()));
    // what was told of it alone is over; while its bot is blocked it is closed with that, and with nothing else
    expect([notice(), shut.get(CHAT)]).toEqual(blocked && word === "a refusal of that row" ? [1, "m1/b1"] : [0, undefined]);
    await tell(news("its end"));
    expect([notice(), shut.has(CHAT), count(LOOKUP)]).toEqual([0, false, 1]);
  });

  it("is asked for too when a card of it said meanwhile that it is open, which is no new block", async () => {
    await start(true);
    voided.delete(CHAT); // as askOpened has it (lib/bot-blocked.ts)
    await tell(REFUSED);
    expect([notice(), count(LOOKUP)]).toEqual([1, 1]);
  });

  it.each([["open", false], ["blocked", true]] as const)("is asked for unless one of them is a new block, in any order, with its bot %s", async (_, blockedFirst) => {
    const words = Object.keys(WORDS) as Word[], orders = [1, 2, 3].reduce<Word[][]>((all, n) => [...all, ...all.filter((o) => o.length === n - 1).flatMap((o) => words.map((w) => [...o, w]))], [[]]).slice(1);
    const hits = { stops: 0, waits: 0, "goes on": 0 };
    for (const order of orders) {
      close();
      reset();
      localStorage.clear();
      setToken("t1");
      resetBotBlockedForTests();
      [asked, reads] = [[], []];
      mount();
      await start(blockedFirst);
      // `own`: that row was told of by itself, so the end of the block does not open it
      let blocked = blockedFirst, own = !blockedFirst, out = true, waits = false, anew = false;
      for (const word of order) {
        if (word === "a refusal of that row") [out, own] = [false, true];
        else if (word === "a block of the bot") [out, waits, anew, blocked] = [false, waits && blocked, true, true];
        else if (word === "a refusal of the chat") [waits, anew] = [false, true];
        else if (word === "that row without the mark") [out, waits, blocked] = [false, waits || blocked, false];
        else if (word === "its end") [out, waits, blocked] = [out && !(blocked && !own), waits || blocked, false];
      }
      await act(async () => order.forEach((word) => botNews(news(word))));
      await settle();
      const stops = !out && anew && !waits;
      hits[stops ? "stops" : waits ? "waits" : "goes on"]++;
      // a chat that waits has the rows that are still shut read first: each such read ends here, and says nothing
      for (const read of of(ROW)) await read.answer({ error: "no", code: "not_found" }, 404);
      expect([notice(), again.has(CHAT), count(LOOKUP), button().disabled], order.join(", ")).toEqual([1, waits, stops ? 0 : 1, !stops]);
    }
    for (const [name, n] of Object.entries(hits)) expect(n, name).toBeGreaterThan(5);
  }, 60_000);
});

describe("a chat that was asked for inside a block", () => {
  const first = async () => {
    await draw(<DeletedConversation mid="m1" sid="side" />);
    await tryAgain();
    await of(ROW)[0].answer({ session: row(true) });
    expect([count(LOOKUP), again.has(CHAT)]).toEqual([1, false]);
  };

  it.each([["blocked", () => found(chat(true))], ["not there", () => found()]])("is asked for anew once its bot is open, whatever the first answer says: %s", async (_, old) => {
    botNews({ chats: [chat()] });
    botNews({ rows: [row(true)] });
    await first();
    await tell({ rows: [row()] });
    expect(count(LOOKUP)).toBe(2);
    await of(LOOKUP)[0].answer(old());
    expect([again.has(CHAT), count(LOOKUP)]).toEqual([true, 2]);
    await of(LOOKUP)[1].answer(found(chat()));
    expect([notice(), count(LOOKUP)]).toEqual([0, 2]);
  });

  it("is so too where it was told of alone and the row names it", async () => {
    botNews({ refused: "/sessions/m1/side/items" });
    await draw(<DeletedConversation mid="m1" sid="side" />);
    await tryAgain();
    expect(count(LOOKUP)).toBe(1);
    await tell({ rows: [{ ...row(), bot: { ...row().bot!, sessionId: "side" } }] });
    expect(count(LOOKUP)).toBe(2);
    await of(LOOKUP)[0].answer(found(chat(true)));
    expect(again.has(CHAT)).toBe(true);
    await of(LOOKUP)[1].answer(found(chat()));
    expect([notice(), count(LOOKUP)]).toEqual([0, 2]);
  });
});

describe("a notice that is drawn for another chat while a try is out", () => {
  beforeEach(async () => {
    botNews({ refused: "/sessions/m1/side/items" });
    botNews({ refused: "/sessions/m1/other/items" });
    await draw(<BlockedBot mid="m1" sid="side" />);
    await tryAgain();
    expect([count(LOOKUP), button().disabled]).toEqual([1, true]);
    await draw(<BlockedBot mid="m1" sid="other" />);
  });

  it("can be tried at once, and is busy until its own answer, not the other's", async () => {
    expect(button().disabled).toBe(false);
    lists = [];
    await tryAgain();
    expect(button().disabled).toBe(true);
    await of(LOOKUP)[0].answer(found());
    expect(button().disabled).toBe(true);
    await release();
    await settle();
    expect(button().disabled).toBe(false);
  });

  it("asks for nothing when the other's read is void", async () => {
    lists = [];
    await tell({ rows: [{ ...row(), bot: { ...row().bot!, sessionId: "other" } }] }); // this one waits now, and asks
    expect(lists).toHaveLength(1);
    await tell({ refused: "/sessions/m1/side/items" });
    await release();
    expect(lists).toHaveLength(0);
  });
});

it("says that a row's answer counted for nothing when it names a bot that was blocked meanwhile", async () => {
  botNews({ refused: `/agents/sessions/${encodeURIComponent(ID)}/messages` });
  const counted = checkRow(ID);
  await tell({ rows: [row(true, TWIN)] });
  await of(ROW)[0].answer({ session: row() });
  expect([await counted, shut.has(ID)]).toEqual([false, true]);
});
