// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";
import type { AgentSession } from "./agents";
import { newBotHome, noteBotHome, resetBotHomesForTests } from "./bot-home";

const chat = (sid: string, home: boolean, id = "b-1") => ({ machine_id: "m1", session_id: sid, bot: { id, name: "Helper", home } });
const row = (sessionId?: string, botId: string | undefined = "b-1"): Pick<AgentSession, "id" | "title" | "bot"> => ({ id: "r", title: "Helper", bot: { botId, machineId: "m1", sessionId, status: "idle" } });

describe("a bot's former Home Chat (#50239)", () => {
  beforeEach(() => { sessionStorage.clear(); resetBotHomesForTests(); });

  it("names the new one only for a chat this tab showed as the Home Chat", () => {
    expect(newBotHome(chat("old", false), [row("new")], [])).toBeUndefined(); // a side chat, for all this page knows
    noteBotHome(chat("old", true));
    expect(newBotHome(chat("old", true), [row("new")], [])).toBeUndefined(); // still the Home Chat: the row is behind
    expect(newBotHome(chat("old", false), [row("new")], [])).toBe("new");
    expect(newBotHome(chat("old", false), [row(undefined)], [])).toBeUndefined(); // between two Home Chats
    expect(newBotHome(chat("old", false), [row("old")], [])).toBeUndefined();
    resetBotHomesForTests(); // a reload keeps what the tab saw
    expect(newBotHome(chat("old", false), [row("new")], [])).toBe("new");
  });

  it("goes by the computer's own chats first, and never by another bot's or computer's", () => {
    noteBotHome(chat("old", true));
    expect(newBotHome(chat("old", false), [row("stale")], [chat("other", true, "b-2"), { ...chat("far", true), machine_id: "m2" }, chat("new", true)])).toBe("new");
    expect(newBotHome(chat("old", false), [row("new", "b-2")], [chat("other", true, "b-2")])).toBeUndefined();
  });

  it("works from an older hub's row, which has no bot id", () => {
    noteBotHome(chat("old", true));
    expect(newBotHome(chat("old", false), [row("new", undefined)], [])).toBe("new");
  });
});
