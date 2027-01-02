// The bots their owner keeps to Orca (docs/web/web.md "Bots kept to Orca"): the folder of such a bot is blocked on its
// computer, and Persona neither reads nor sends for it. The hub says so, and nothing else does: `bot.blocked` on the bot's
// row, on a chat's row or on a card, and the refusal `bot_blocked`. An empty list, a computer that is away, a bot without a
// chat and a hub that never heard of the mark say nothing. A bot is its id on its computer, never its name.
//
// What was said stays, over a reload too, until the hub says otherwise. A bot's row without the mark opens the bot again: the
// row that had it, by its id, as one that its owner registered by hand has no `bot` at all while nothing is blocked.
// A chat waits for more: a row of its own that came after, or its bot's row naming it.
import { changedListeners, personalSessions, type AgentSession } from "./agents";
import { api, ApiError, enc, onCredentialChange, sessionPath } from "./api";
import { again, botNews, bots, chatOfCard, closedCards, hearBotNews, keptBot, restoreShut, saidOf, shut, shutChanged, shutKey, waits, type BotNews } from "./bot-shut";
import { removeStoredValue, storeValue } from "./compatibility";
import { SESSIONS_LOOKUP_FEATURE } from "./runtime-list";
import { exactSession } from "./runtime-session";
import { SESSIONS_LIST_FEATURE } from "./session-list";
import { applyCompleteSessions, changeInteraction, getSession, getState, interactionByID, ixChanges, listenedChats, readCardRow, refreshCards } from "./store";
import type { Interaction, Session } from "./types";

/** Shut chats a list had again, without the mark, while their bot's row still had it: they open with the bot. */
const back = new Set<string>();
/** The bot each listed chat is of: its row is gone by the time the bot's own row says it is blocked. */
const botOf = new Map<string, string>();
/** The bot a chat is of, "" for one of no bot; undefined while this page has no row of it, as right after a reload. */
function whose(chat: string): string | undefined {
  const at = chat.indexOf("/"), row = getSession(chat.slice(0, at), chat.slice(at + 1));
  return botOf.get(chat) ?? (row && (row.bot ? keyOf(row.machine_id, row.bot.id) : ""));
}
/** The bot each row is of, by the row's id. One registered by hand says so only while its bot is blocked. */
const rowOf = new Map<string, string>();
// a row says something once, when it comes: the lists keep one that did not change and hand it out again
export let seen = new WeakSet<object>(); // another one for each sign-in (start)
const KEPT = 200;
const keyOf = (a: string, b: string) => `${a}/${b}`;
/** Whether what is shut is a bot's row, not a chat: no id of such a row has a slash in it. */
export const isRow = (what: string) => !what.includes("/");

/** A read that can open what is shut. `said`: the bots of which a block (true), or no more than the end of one, was told since it was sent,
 *  as it can be its answer that says which bot a row is of. `refused`: what made it void is that the hub refuses this very read, and no newer word (noteRefused). */
class Ask extends AbortController {
  said = new Map<string, boolean>();
  refused?: boolean;
  done?: Promise<boolean>;
}
/** The rows that are read by their id (readRows), and the rows and chats that "Try again" reads (views/chat/BlockedBot.tsx). */
const asks = new Map<string, Ask>(), checks = new Map<string, Ask>();
function drop(what: string, from = [asks, checks]) {
  for (const reads of from) {
    reads.get(what)?.abort();
    reads.delete(what);
  }
}
/** The bot that what is read there is of, "" while nobody knows. */
const botAt = (what: string) => rowOf.get(what) ?? botIn(shut.get(what));
/** Whether an answer that names the bot is older than what was said of it: an open one than a block, a blocked one than the end of a block. */
const isLate = (said: Ask["said"], key: string, blocked?: boolean) => (blocked ? said.has(key) && !bots.has(key) : said.get(key));
/** Reads a row or a chat, once for all who ask while that is out, and has `tell` hear the answer. What comes meanwhile and is newer, as
 *  word of a block, makes it void (drop): it tells nothing, this says false, and who asks after that asks anew. So does who asks after a
 *  block, or its end, that nobody knows to be of another bot. A failure says nothing, nor does a refusal of the read itself: neither makes it void. */
function check<T>(what: string, read: (signal: AbortSignal) => Promise<T>, tell: (answer: T, said: Ask["said"]) => boolean, reads = checks): Promise<boolean> {
  const out = reads.get(what), bot = botAt(what);
  if (out && !(bot ? out.said.has(bot) : out.said.size)) return out.done!;
  drop(what, [reads]);
  const ask = new Ask(), over = () => reads.get(what) === ask && reads.delete(what);
  reads.set(what, ask);
  return ask.done = read(ask.signal).then((answer) => over() && tell(answer, ask.said)).catch((error) => {
    over();
    return !ask.signal.aborted || Boolean(ask.refused && error instanceof ApiError && error.code === "bot_blocked");
  });
}
/** A bot's row, by its id. */
export const checkRow = (id: string, reads?: typeof asks) => check(id, (signal) => api<{ session: AgentSession }>(`/agents/sessions/${enc(id)}`, { signal, dedupe: false }), ({ session }, said) => {
  const { bot } = session;
  if (bot?.botId && isLate(said, keyOf(bot.machineId, bot.botId), bot.blocked)) return false;
  if (session.id === id) botNews({ rows: [session] });
  return true;
}, reads);
/** A chat's own row. One that waits (`again`) is to be asked for anew where this says false: its bot is open, the answer is from before. */
export const checkChat = (mid: string, sid: string) => check(keyOf(mid, sid), (signal) => exactSession(mid, sid, signal, undefined, "fresh"), (row, said) => {
  const bot = row?.bot, key = bot ? keyOf(mid, bot.id) : "";
  if (isLate(said, key, bot?.blocked)) {
    // all that it says is whose the chat is. Where that bot is blocked, so is the chat, and the end of it has the chat asked for
    if (bots.has(key)) botNews({ chats: [{ ...row!, bot: { ...bot!, blocked: true } }] });
    return bots.has(key);
  }
  if (row) { botNews({ chats: [row] }); applyCompleteSessions([row]); }
  return true;
});

/** Before the bot in `shut`: what is shut was told of itself alone, a chat by its card or a refusal, a row by a refusal or by the mark
 *  without the bot's id. Its bot can be open, and the end of its bot's block does not open it. */
const OWN = "!";
export const isOwn = (of?: string) => Boolean(of?.startsWith(OWN));
/** The bot that is told of there, "" for none. */
export const botIn = (of = "") => (isOwn(of) ? of.slice(1) : of);

/** Each says whether that changed anything. A chat that waits is asked for from then on: what was read inside the block says nothing. */
function wait(chat: string): boolean {
  drop(chat);
  again.add(chat);
  return true;
}
function open(what: string): boolean {
  drop(what); // newer than what was asked before it came
  back.delete(what);
  again.delete(what);
  voided.delete(what);
  return shut.delete(what);
}
function close(what: string, bot: string, own = false): boolean {
  if (isRow(what)) drop(what); else voidRead(what);
  const was = shut.get(what), waited = again.delete(what);
  back.delete(what);
  // which bot it is can come later. What was told of a chat itself outlasts what is told of its bot; a row says the one or the other
  const of = (own || (isOwn(was) && !isRow(what)) ? OWN : "") + (bot || botIn(was));
  if (of === was) return waited;
  shut.set(what, of);
  return true;
}

/** The bot a card is of. An older hub's card does not say it: the row of its chat did, before a reload too. */
const botOfCard = (ix: Interaction) => (ix.bot?.id ? keyOf(ix.machine_id, ix.bot.id) : botOf.get(chatOfCard(ix)) ?? botIn(shut.get(chatOfCard(ix))));
/** The cards that something else than the hub's own copy of them closes say no more what they ask (lib/bot-shut.ts toldCard), as the
 *  hub's next copy of each does. One that was closed before anybody said what its bot is called gets that. */
function closeCards(of: (ix: Interaction) => boolean) {
  for (const ix of getState().interactions) {
    if (!of(ix)) continue;
    voidRead(chatOfCard(ix)); // no list may have the chat, and then nothing but its card says whose it is
    const closed = ix.bot?.blocked, over = waits.get(ix.id) === 0;
    if (!closed || over) {
      // the card is open, or its open copy is on its way: only the hub's cards can say that this is no late word on the block before
      ask ||= Boolean(ix.bot) && mayOpen(chatOfCard(ix));
      waits.delete(ix.id);
      closedCards.add(ix.id);
    }
    if (closed && (ix.bot!.name || !closedCards.has(ix.id) || !saidOf.has(chatOfCard(ix)))) {
      if (over || doubted.has(chatOfCard(ix))) changeInteraction(ix.id, ix); // nothing new to show, but newer than a list of cards that is on its way
      continue;
    }
    changeInteraction(ix.id, { ...ix, bot: keptBot(ix) });
  }
}
/** Whether the hub answers for the row of one chat, beside a list with pages. */
const answersForOne = () => [SESSIONS_LIST_FEATURE, SESSIONS_LOOKUP_FEATURE].every((feature) => getState().features.includes(feature));
/** The chats whose own row is to be read for a card here, by one of its cards; those that are out, each with its turn; and the rows that
 *  came. One read at a time for a chat, however many cards it has, and as many at once as lib/store.ts has. What came is told with the
 *  last of them. */
const toRead = new Map<string, Interaction>();
const out = new Map<string, object>();
/** Those whose row the hub has answered for since it was asked for last, that it has none too. A read that failed, was given up or came
 *  with something else is no answer. Nor is "none" alone, where a card would go by it now (isGone). */
const answered = new Set<string>();
/** Whether a chat is gone. The hub's answer without its row does not say so: it is the same when the computer's manager failed, was too
 *  slow or is away, and for a moment after a block. Its computer's own word does (as in server taskapp.SessionConfirmedMissing), and
 *  nothing else: not an error, and not that the chat is there. */
async function isGone({ machine_id: mid, session_id: sid }: Interaction): Promise<boolean> {
  try {
    await api(`${sessionPath(mid, sid)}/info`, { dedupe: false, timeout: 8_000 });
    return false;
  } catch (error) {
    if (!(error instanceof ApiError) || error.status !== 404 || error.code !== "not_found") return false;
    const { confirmed_missing: sure, reason, retryable } = error.body;
    return retryable !== true && reason !== "no_transcript" && (sure ?? reason === "unknown_session") === true;
  }
}
/** Whether a card of the chat goes by the next change of the list, unless its row comes. */
const isLast = (chat: string) => getState().interactions.some((ix) => waits.get(ix.id) === 1 && chatOfCard(ix) === chat);
let came: Session[] = [];
const AT_ONCE = 4;
function askRow(chat: string, ix: Interaction) {
  toRead.set(chat, ix);
  answered.delete(chat);
}
function readChat(ix?: Interaction): void {
  if (ix) askRow(chatOfCard(ix), ix);
  for (const [chat, card] of toRead) {
    if (out.size >= AT_ONCE) return;
    if (out.has(chat)) continue; // what is out can be too early to have the row: once more after it, unless it has
    const turn = {};
    toRead.delete(chat);
    out.set(chat, turn);
    void readCardRow(card.machine_id, card.session_id).then(async (row) => {
      if (row === null && out.get(chat) === turn && isLast(chat) && !(await isGone(card))) row = undefined;
      if (out.get(chat) !== turn) return; // void since (dropRead), or somebody else signed in
      out.delete(chat);
      if (row !== undefined && !toRead.has(chat)) answered.add(chat);
      if (row) {
        toRead.delete(chat);
        came.push(row);
      }
      readChat();
      if (!out.size && came.length) botNews({ chats: [] });
    });
  }
}
/** The chats that were said to be blocked, until something says that they are open. Their rows are not read meanwhile: what is read
 *  inside a block says nothing about its end. Each time it is said is another one. */
export const voided = new Map<string, object>();
/** Those of them that the piece of news at hand is the first to say it of. More of the same changes nothing: the cards are asked for. */
const doubted = new Set<string>();
let ask = false;
/** What is read of a chat, or came and is not told yet, says nothing any more. */
function dropRead(chat: string) {
  toRead.delete(chat);
  out.delete(chat);
  came = came.filter((row) => keyOf(row.machine_id, row.session_id) !== chat);
}
/** A chat is blocked, whatever says so (close, closeCards, noteRows): what was read of it is from before. */
function voidRead(chat: string) {
  drop(chat);
  dropRead(chat);
  if (!voided.has(chat)) doubted.add(chat);
  voided.set(chat, {});
}
/** Something else than a card said it, and a card of such a chat still waits, or was open (closeCards). That can be a new block or a late
 *  word on the one before, as the refusal of what was asked in it, and nothing else may come for that card: the hub's cards say which. */
function askCards(): boolean {
  const now = ask || getState().interactions.some((ix) => waits.get(ix.id) && doubted.has(chatOfCard(ix)));
  doubted.clear();
  ask = false;
  return now;
}
/** The hub says that the chat is open: from here on its row counts. */
function askOpened(ix: Interaction) {
  const chat = chatOfCard(ix);
  if (voided.delete(chat)) {
    dropRead(chat);
    // what the list did meanwhile was no answer for the cards that wait: they wait anew
    for (const card of getState().interactions) if (waits.get(card.id) && chatOfCard(card) === chat) waits.set(card.id, CHANGES);
  }
  readChat(ix);
}
/** Whether the list that the page has says that a chat is there. It is read once in two seconds at most, and can be from before a block. */
const inList = (mid: string, sid: string) => getState().sessionSummaries.some((s) => s.session_id === sid && s.machine_id === mid);
/** The rows that came, once no read is out. Each was asked for after the hub said that its chat, or its bot, is open, so it opens the
 *  chat as a list does that has it: no list tells of a chat that was away for a moment only. A row that is hidden says nothing yet while
 *  an older list still has the chat, as a card goes by the list first (lib/store.ts cardSessionRow): the change of it is due. */
function takeRows(): boolean {
  if (out.size || !came.length) return false;
  const rows = came.filter((row) => !((row.hidden_by_directory || row.session_hidden) && inList(row.machine_id, row.session_id))), chats = new Set(rows.map((row) => keyOf(row.machine_id, row.session_id)));
  came = [];
  // the cards of a chat that stays shut are closed with it, and wait for no row any more: once a list has it they are read (reopenCards)
  const waited = [...chats].filter((chat) => shut.has(chat) && !again.has(chat)), stays = new Set(waited.filter((chat) => !mayOpen(chat)));
  for (const ix of getState().interactions) {
    const chat = chatOfCard(ix);
    if (!waits.get(ix.id) || !chats.has(chat)) continue;
    if (stays.has(chat)) waits.delete(ix.id); else waits.set(ix.id, 0);
  }
  for (const chat of waited) opened.set(chat, (opened.get(chat) ?? 0) + 1);
  return noteChats(rows.filter((row) => !stays.has(keyOf(row.machine_id, row.session_id))));
}
/** How often a chat was opened by the row that a card of it waited for, since a card of it said that it is blocked. A hub can refuse a chat
 *  all the same, and a chat that opens asks for its page again: after so many times only a list opens it, and its cards with it. */
const opened = new Map<string, number>();
const mayOpen = (chat: string) => (opened.get(chat) ?? 0) < CHANGES;
/** The chats whose row was asked for, as a card of theirs is closed here and their bot is open again: such a chat waits for a row of its
 *  own. No page of the list may have it, and where it is not open nobody else asks (BlockedBot). */
const asked = new Set<string>();
/** An older hub's card whose chat is shut here, whatever shut it and whichever came first. */
const closeKept = () => shut.size > 0 && closeCards((ix) => !ix.bot && shut.has(chatOfCard(ix)));
const stillShut = (ix: Interaction) => shut.has(chatOfCard(ix)) || bots.has(botOfCard(ix));
/** What such a card asks is gone from this page. Once its bot and its chat are open again and the hub has not told the card anew,
 *  the waiting cards are read. So they are when a card has waited for its chat's row (waitForRow). */
function reopenCards(read: boolean) {
  for (const chat of asked) if (!again.has(chat)) asked.delete(chat);
  for (const id of closedCards) {
    const ix = interactionByID(id), still = ix?.bot?.blocked;
    if (still && waits.get(id) !== 0 && stillShut(ix)) {
      const chat = chatOfCard(ix);
      if (!again.has(chat) || asked.has(chat) || !answersForOne()) continue;
      asked.add(chat);
      askOpened(ix);
      continue;
    }
    closedCards.delete(id);
    if (still || (ix && waits.has(id))) waits.set(id, 0); // its open copy is asked for: what closes it before that comes closes it anew (closeCards)
    read ||= Boolean(still);
  }
  // over, and its card is open or gone. One that a list lacks while it waits can be back: it goes with the changes of the list
  for (const [id, left] of waits) if (!left && !interactionByID(id)?.bot?.blocked) waits.delete(id);
  if (read) readCards();
}
/** The last read of the waiting cards, while it is out. `again`: a change of the list has asked for them since (listChanged). */
let reading: { again: boolean } | undefined;
/** Whether a card is closed until the hub's cards say more: its wait is over, or with `doubted` too, its chat was said to be blocked since. */
function isAwaited(id: string, doubted = false): boolean {
  const ix = interactionByID(id), left = waits.get(id);
  return Boolean(ix?.bot?.blocked) && (left === 0 || (doubted && left !== undefined && voided.has(chatOfCard(ix!))));
}
/** The change may be the last thing that happens, and the read can fail or be void, as a later one was taken: then they are read once more
 *  when it is back, and never beside it. Without a change that is left to the next one, so this goes round no hub that fails on. */
function readCards() {
  const mine = reading = { again: false };
  const done = () => {
    if (reading !== mine) return; // a later one is out, or somebody else signed in
    reading = undefined;
    if (mine.again && [...waits.keys()].some((id) => isAwaited(id, true))) readCards();
  };
  void refreshCards().then(done, done);
}
/** For so many changes of the list at most: then it goes by the row there is, as any card. */
const CHANGES = 3;
/** The hub's open copy of a closed card comes before any list has its chat again. What this page has of that chat is from the block,
 *  whose rule can have it say hidden (lib/store.ts cardSessionRow), or have no row at all: only the next one says whether a rule hides
 *  the folder as well. Until then the card stays as it is, counted and without a word: opened at once it would leave the lists and come
 *  back, or show what is hidden. The hub has no row for the first moment, so none is no answer: it is read again when the card comes
 *  once more, and with each change of the list. Then the cards are read, not taken from what came before: that can be a copy from
 *  before the block, in an answer that was late. */
function waitForRow(ix: Interaction) {
  const { id, machine_id: mid, session_id: sid } = ix;
  if (!waits.has(id) && interactionByID(id)?.bot?.blocked && answersForOne() && (stillShut(ix) || !inList(mid, sid))) waits.set(id, CHANGES);
  if (waits.get(id)) askOpened(ix);
}
/** The list of chats changed, and says nothing of those that still wait. It counts for a card once the hub has answered that it has no row
 *  of its chat (`answered`), the last time once the chat is gone, and otherwise has that asked again. A chat that was said to be blocked since its card came has no row read:
 *  then the cards are read once more, in case their answer was lost. Returns whether they are to be. */
function listChanged(): boolean {
  const known = new Set(answered);
  let due = false;
  for (const [id, left] of waits) {
    const ix = interactionByID(id);
    due ||= isAwaited(id);
    if (!left || (ix && !stillShut(ix))) continue;
    const chat = ix ? chatOfCard(ix) : "", lost = voided.has(chat), counts = !ix || lost || known.has(chat);
    if (ix && !lost && (left > 1 || !counts)) askRow(chat, ix);
    if (!counts) continue;
    waits.set(id, lost && left === 1 ? CHANGES : left - 1);
    due ||= lost && left === 1;
  }
  // after lib/store.ts has taken the change in: it voids what was asked for before that
  queueMicrotask(readChat);
  if (due && reading) reading.again = true;
  return due && !reading;
}

/** The bot is open again: its rows, and the chats that a list had before that. Its other chats wait for a list that has them. */
function reopen(bot: string): boolean {
  if (!bots.delete(bot)) return false;
  for (const reads of [asks, checks]) for (const { said } of reads.values()) if (!said.has(bot)) said.set(bot, false);
  for (const [what, of] of [...shut]) {
    if (botIn(of) !== bot) continue;
    if (!isRow(what) && !back.has(what)) wait(what);
    else if (!isOwn(of)) open(what);
  }
  return true;
}

function noteRows(rows: Extract<BotNews, { rows: unknown }>["rows"]) {
  let changed = false;
  for (const row of rows) {
    const { id, bot, title } = row;
    if (seen.has(row)) continue;
    seen.add(row);
    drop(id); // newer than what was asked before it came
    if (!bot) {
      const of = shut.get(id); // the row that said a bot is blocked: it is not any more
      if (of === undefined) continue;
      changed = reopen(botIn(of)) || changed;
      changed = open(id) || changed;
      continue;
    }
    // a bot with no id is its own row and nothing else, whatever it is called
    const key = bot.botId ? keyOf(bot.machineId, bot.botId) : "", was = bots.has(key);
    if (key) rowOf.set(id, key);
    if (bot.blocked) {
      changed = close(id, key, !key) || changed;
      if (!key) continue;
      for (const reads of [asks, checks]) for (const [what, ask] of reads) {
        ask.said.set(key, true);
        if (botAt(what) === key) drop(what);
      }
      for (const [what, of] of shut) {
        if (isRow(what) || botIn(of) !== key) continue;
        voidRead(what);
        if (title && !saidOf.has(what)) saidOf.set(what, { id: bot.botId!, name: title });
      }
      closeCards((ix) => botOfCard(ix) === key);
      if (was) continue;
      bots.add(key);
      changed = true;
      for (const chat of [...again]) if (botIn(shut.get(chat)) === key) again.delete(chat);
      for (const [chat, of] of botOf) if (of === key) close(chat, key);
      continue;
    }
    changed = open(id) || changed;
    changed = reopen(key) || changed;
    if (!bot.sessionId) continue;
    const chat = keyOf(bot.machineId, bot.sessionId);
    if (key) botOf.set(chat, key);
    // a chat that was told of itself opens with a list that has it: this only has the list asked for it
    if (!isOwn(shut.get(chat))) changed = open(chat) || changed;
    else if (!again.has(chat)) changed = wait(chat);
  }
  return changed;
}

function noteChats(rows: Extract<BotNews, { chats: unknown }>["chats"]) {
  let changed = false;
  for (const row of rows) {
    const { machine_id: mid, session_id: sid, bot } = row;
    if ((!bot && !shut.size) || seen.has(row)) continue;
    seen.add(row);
    const chat = keyOf(mid, sid), of = bot ? keyOf(mid, bot.id) : "";
    if (bot) {
      botOf.set(chat, of);
      saidOf.set(chat, { id: bot.id, name: bot.name, home: bot.home });
    }
    if (bot?.blocked) changed = close(chat, of, true) || changed;
    else {
      // a list that has the chat ends what was told of it alone; its bot can be blocked all the same
      const was = shut.get(chat), waited = again.has(chat);
      open(chat);
      if (bots.has(of)) {
        shut.set(chat, of);
        back.add(chat);
      }
      changed ||= waited || was !== shut.get(chat);
    }
  }
  return changed;
}

const closeChat = (mid: string, sid: string, bot = "") => close(keyOf(mid, sid), botOf.get(keyOf(mid, sid)) ?? (bot && keyOf(mid, bot)), true);
function noteCards(cards: readonly Interaction[], since = Infinity) {
  let changed = false;
  for (const ix of cards) {
    if ((ixChanges.get(ix.id)?.rev ?? 0) > since) continue; // the page heard of this card after it asked for the list
    if (ix.bot?.blocked) {
      waits.delete(ix.id);
      opened.delete(chatOfCard(ix));
      changed = closeChat(ix.machine_id, ix.session_id, ix.bot.id) || changed;
    } else if (ix.bot) waitForRow(ix);
  }
  return changed || (shut.size > KEPT && cards.some((ix) => shut.has(chatOfCard(ix)))); // which of them are kept can be another matter now
}

function noteRefused(path: string) {
  const [, kind, first, second] = /^\/(sessions|agents\/sessions|interactions)\/([^/?]+)\/?([^/?]*)/.exec(path) ?? [];
  if (!kind) return false;
  const id = decodeURIComponent(first);
  if (kind === "agents/sessions") {
    const ask = !second && checks.get(id); // the path of the row itself
    if (ask) ask.refused = true;
    return close(id, "", true);
  }
  if (kind === "sessions") {
    const chat = keyOf(id, decodeURIComponent(second));
    closeCards((ix) => chatOfCard(ix) === chat);
    return closeChat(id, decodeURIComponent(second));
  }
  // a refused answer turns its card into one to read, as the hub's own next copy of it does: that copy opens it again
  const ix = interactionByID(id);
  if (!ix) return false;
  const card: Interaction = { ...ix, terminal_only: true, answer_in: "orca", bot: keptBot(ix) };
  closedCards.add(id);
  changeInteraction(id, card);
  return noteCards([card]);
}

// The hub names each row that changed (`agents`), and the changes of the list bring it, on a loaded page or not. When they have
// run out (409 `revision_expired`), or the list was out of reach, a first page is read anew instead. A row that was named, and
// one that is known here as blocked, is then read by its id if that page does not have it: it says itself which bot it is of.
/** The rows named since the list was read last, each with how many of the list's answers it waits for: the one that was on its way
 *  when the row was named can be from before that. */
const named = new Map<string, number>();
changedListeners.add((ids) => {
  for (const id of ids) named.set(id, personalSessions.getSnapshot().loading ? 2 : 1);
});
/** The list has answered, with all that changed or with a page of its own. */
function told() {
  for (const [id, answers] of named) if (answers > 1) named.set(id, answers - 1); else named.delete(id);
}
async function readRows(page: readonly { id: string }[]) {
  const listed = new Set(page.map((row) => row.id)), open = new Set(listenedChats().map(whose)), mine = seen;
  // a named row matters when its bot has a chat open here, or can have one: nobody knows yet which bot the row, or the chat, is of
  const ids = new Set([...named.keys()].filter((id) => open.has(undefined) || (rowOf.has(id) ? open.has(rowOf.get(id)) : [...open].some(Boolean))));
  for (const what of shut.keys()) if (isRow(what)) ids.add(what);
  told();
  for (const id of ids) {
    if (listed.has(id)) continue;
    if (mine !== seen) return; // somebody else signed in
    drop(id, [asks]);
    await checkRow(id, asks);
  }
}
personalSessions.setBaselineListener((rows) => void readRows(rows));

/** `cards`: those that are only on their way into the page. */
function save(cards: readonly Interaction[] = []) {
  try {
    // where there are more than are kept, a chat with a waiting card is: an older hub's card has nothing else to go by
    const waiting = new Set([...getState().interactions, ...cards].map(chatOfCard)), kept = [...shut].sort(([a], [b]) => Number(waiting.has(a)) - Number(waiting.has(b)));
    if (bots.size + shut.size) storeValue(shutKey(), JSON.stringify([[...bots].slice(-KEPT), kept.slice(-KEPT), [...again].slice(-KEPT)]));
    else removeStoredValue(shutKey());
  } catch {
    // a full or private storage: this page's memory has it
  }
  shutChanged();
}

function start() {
  for (const what of [...asks.keys(), ...checks.keys()]) drop(what);
  named.clear();
  rowOf.clear();
  back.clear();
  closedCards.clear();
  waits.clear();
  asked.clear();
  toRead.clear();
  answered.clear();
  opened.clear();
  out.clear();
  voided.clear();
  doubted.clear();
  ask = false;
  reading = undefined;
  came = [];
  botOf.clear();
  saidOf.clear();
  seen = new WeakSet();
}
/** Forgets everything but what is stored, as a new page has it. */
export const resetBotBlockedForTests = () => { start(); restoreShut(); };

// the sign-in can have changed since the page read what was kept
restoreShut();
hearBotNews((news) => {
  if ("rows" in news ? noteRows(news.rows) : "chats" in news ? noteChats(news.chats) : "cards" in news ? noteCards(news.cards, news.since) : noteRefused(news.refused)) save("cards" in news ? news.cards : []);
  if ("rows" in news && news.change) told();
  if ("cards" in news) asked.clear(); // an answer that did not come is asked for again
  let read = askCards() && !("cards" in news);
  readChat(); // a read that is void left its place to the next chat, or was the last that others waited for
  if (takeRows()) save();
  if ("chats" in news && news.change) read = listChanged() || read;
  closeKept();
  reopenCards(read);
});
closeKept();
// the list can have been read before this file was here
if (personalSessions.getSnapshot().loaded) void readRows(personalSessions.getSnapshot().rows);
onCredentialChange(() => { start(); restoreShut(); shutChanged(); });
