import { currentLanguage, preferredLanguage } from "../i18n";
import { api, ApiError, credentialOwner, getToken, sessionPath } from "./api";
import { feedCacheScope, mainConversationMachine, readFeedCache } from "./feed-cache";
import { isMainConversationAddress } from "./first-screen-gate";
import { chosenManager, defaultKnown, defaultManager, MANAGER_HEADER, managerHeaderFor } from "./manager-choice";
import type { AssistantInfo, ItemsPage } from "./types";

export const PAGE = "turns=2&fold_work=1&lazy_images=1";
const MAX_AGE_MS = 15_000;
type AssistantContext = { owner: string; token: string; page: string; route: string };
type AssistantAnswer = { body: AssistantInfo; etag: string | null | undefined };
type EarlyContext = AssistantContext & {
  lang: ReturnType<typeof preferredLanguage>;
  at: number;
};
let assistant: (EarlyContext & { answer: Promise<AssistantAnswer> }) | undefined;
let items: (EarlyContext & { path: string; itemRoute: string; answer: Promise<ItemsPage> }) | undefined;

function readEarly<T>(path: string, { owner, token, lang }: EarlyContext, route: string, onOK?: (headers: Headers) => void): Promise<T> {
  return api<T>(path, {
    cache: "no-store",
    token,
    tokenOwner: owner,
    skipManagerSelection: true,
    headers: { "Accept-Language": lang, ...(route && { [MANAGER_HEADER]: route }) },
    // Leave sign-in handling and GET deduplication to the ordinary read.
    isAuthContextCurrent: () => false,
    onResponse: (headers, code) => {
      if (code !== 200) throw new ApiError(code, `HTTP ${code}`, {}, false);
      onOK?.(headers);
    },
  });
}

function currentContext(owner: string, token = getToken()): AssistantContext {
  return { owner, token, page: chosenManager() ?? "", route: managerHeaderFor("/assistant") ?? "" };
}

function matches(early: EarlyContext, { owner, token, page, route }: AssistantContext, lang = currentLanguage()): boolean {
  return early.owner === owner && early.token === token && early.page === page && early.route === route
    && early.lang === lang && Date.now() - early.at <= MAX_AGE_MS;
}

function startItems(context: EarlyContext, mid: string, sid: string): void {
  const path = sessionPath(mid, sid);
  const itemRoute = managerHeaderFor(path) ?? "";
  const at = Date.now();
  const answer = readEarly<ItemsPage>(`${path}/items?${PAGE}`, context, itemRoute);
  void answer.catch(() => {});
  items = { ...context, at, path, itemRoute, answer };
}

export function startEarlyReads(): void {
  if (!isMainConversationAddress()) return;
  const token = getToken();
  const { search, hash } = window.location;
  if (!token || new URLSearchParams(search).has("token") || new URLSearchParams(hash.slice(1)).has("token")) return;
  try {
    if (localStorage.getItem("persona.devMode") !== null) return;
  } catch {
    // Storage may be blocked.
  }
  const context = { ...currentContext(credentialOwner(), token), lang: preferredLanguage(), at: Date.now() };
  let etag: string | null | undefined;
  const answer = readEarly<AssistantInfo>("/assistant", context, context.route, (headers) => {
    etag = headers.get("ETag");
  }).then((body) => ({ body, etag }));
  void answer.catch(() => {});
  assistant = { ...context, answer };

  const cached = readFeedCache(feedCacheScope());
  if (cached && (cached.manager ?? "") === context.page) {
    startItems(context, cached.machineID, cached.sessionID);
  } else {
    void answer.then(({ body }) => {
      if (!body.main || !isMainConversationAddress() || !matches(context, currentContext(credentialOwner()), preferredLanguage())) return;
      const manager = context.route || (defaultKnown() ? defaultManager() : "");
      if (manager && body.manager && body.manager !== manager) return;
      const mid = mainConversationMachine(body);
      if (mid) startItems(context, mid, body.main);
    }).catch(() => {});
  }
}

export function takeEarlyAssistant(context: AssistantContext): Promise<AssistantAnswer> | undefined {
  const early = assistant;
  assistant = undefined;
  if (!early || !matches(early, context)) return undefined;
  return early.answer;
}

export function takeEarlyItems(path: string, owner: string): Promise<ItemsPage> | undefined {
  const early = items;
  if (!early || early.path !== path) return undefined;
  items = undefined;
  if (!matches(early, currentContext(owner)) || early.itemRoute !== (managerHeaderFor(path) ?? "")) return undefined;
  return early.answer;
}
