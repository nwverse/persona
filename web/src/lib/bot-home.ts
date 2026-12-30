// Which chats this tab showed as a bot's Home Chat, so that one the bot has since left says so (#50239). A bot has one
// Home Chat at a time and can start a new one from its computer; the page of the old one keeps working, on the old one.
import type { AgentSession } from "./agents";
import { botRowOf } from "./bot-rows";
import type { Session } from "./types";

const KEPT = 50;
const KEY = "persona.bot-homes";
const read = (): string[] => {
  try {
    const list: unknown = JSON.parse(sessionStorage.getItem(KEY) ?? "[]");
    return Array.isArray(list) ? list.filter((x): x is string => typeof x === "string") : [];
  } catch {
    return [];
  }
};
let homes = new Set(read());
export const resetBotHomesForTests = () => { homes = new Set(read()); };

type BotSession = Pick<Session, "machine_id" | "session_id" | "bot">;
const keyOf = (s: BotSession) => `${s.machine_id}/${s.session_id}`;

export function noteBotHome(s: BotSession) {
  if (!s.bot?.home || homes.has(keyOf(s))) return;
  homes = new Set([...homes, keyOf(s)].slice(-KEPT));
  try {
    sessionStorage.setItem(KEY, JSON.stringify([...homes]));
  } catch {
    // a private window: this page's memory has it
  }
}

/** The bot's Home Chat now, when `s` was it on this page and no longer is; undefined while that is not known. */
export function newBotHome(s: BotSession, rows: readonly Pick<AgentSession, "id" | "title" | "bot">[], here: readonly BotSession[]): string | undefined {
  if (!s.bot || s.bot.home || !homes.has(keyOf(s))) return undefined;
  const id = s.bot.id;
  const now = here.find((x) => x.machine_id === s.machine_id && x.bot?.id === id && x.bot.home)?.session_id ?? botRowOf(rows, s)?.bot?.sessionId;
  return now && now !== s.session_id ? now : undefined;
}
