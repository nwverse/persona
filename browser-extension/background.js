import { formatSelectionMessage } from "./lib/context-xml.js";
import { createClientMsgId, HubRequestError, sendToMainConversation } from "./lib/hub-client.js";
import { appendRule, hostRuleForUrl } from "./lib/url-rules.js";
import { saveUrlRules, readState, toggleShowSelectionButton, clearPairing } from "./lib/storage.js";

const CONTEXT_MENU_ID = "persona-comment-selection";
const DISABLE_SITE_MENU_ID = "persona-disable-site";

function msg(key, substitutions) {
  try {
    return chrome.i18n.getMessage(key, substitutions) || key;
  } catch {
    return key;
  }
}

function registerContextMenu() {
  chrome.contextMenus.removeAll(() => {
    chrome.contextMenus.create({
      id: CONTEXT_MENU_ID,
      title: msg("contextMenuSend"),
      contexts: ["selection"],
    });
    // One-click "disable on this site"; available both on page and selection contexts.
    chrome.contextMenus.create({
      id: DISABLE_SITE_MENU_ID,
      title: msg("contextMenuDisableSite"),
      contexts: ["page", "selection", "action"],
    });
  });
}

chrome.runtime.onInstalled.addListener(() => {
  registerContextMenu();
});

chrome.runtime.onStartup.addListener(() => {
  registerContextMenu();
});

async function disableOnSite(pageUrl) {
  const hostRule = hostRuleForUrl(pageUrl);
  if (!hostRule) return { ok: false, reason: "unsupported_url" };
  const state = await readState();
  // "Disable on this site" always lands in blacklist semantics: if the user was in
  // whitelist mode, switch to blacklist and preserve their existing text as rules.
  const nextText = appendRule(state.urlRules, hostRule);
  await saveUrlRules({ mode: "blacklist", rulesText: nextText });
  return { ok: true, rule: hostRule, mode: "blacklist", rulesText: nextText };
}

chrome.contextMenus.onClicked.addListener((info, tab) => {
  if (info.menuItemId === DISABLE_SITE_MENU_ID) {
    const pageUrl = info.pageUrl || tab?.url || "";
    void disableOnSite(pageUrl);
    return;
  }
  if (info.menuItemId !== CONTEXT_MENU_ID || !tab?.id) return;
  const selectionText = typeof info.selectionText === "string" ? info.selectionText : "";
  chrome.tabs.sendMessage(
    tab.id,
    {
      type: "persona.openPopover",
      selectionText,
      pageUrl: info.pageUrl || tab.url || "",
      pageTitle: tab.title || "",
    },
    () => {
      // Restricted pages (chrome://, Chrome Web Store) do not run content scripts; ignore lastError.
      void chrome.runtime.lastError;
    },
  );
});

// Global keyboard shortcuts (chrome.commands). The toggle flips the same stored
// flag the popup switch uses; storage.onChanged updates every open tab.
if (chrome.commands?.onCommand) {
  chrome.commands.onCommand.addListener(async (command) => {
    try {
      if (command === "toggle-persona") {
        const enabled = await toggleShowSelectionButton();
        const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
        if (tab?.id) {
          chrome.tabs.sendMessage(tab.id, { type: "persona.enabledChanged", enabled }, () => void chrome.runtime.lastError);
        }
        return;
      }
      if (command === "annotate-page") {
        const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
        if (tab?.id) {
          chrome.tabs.sendMessage(tab.id, { type: "persona.startAnnotation" }, () => void chrome.runtime.lastError);
        }
      }
    } catch {
      // commands unavailable in restricted contexts; the popup toggle still works.
    }
  });
}

async function handleSendComment(payload) {
  const state = await readState();
  if (!state.hubUrl || !state.token) {
    return {
      ok: false,
      needsAuth: true,
      preserveOpId: false,
      error: msg("errorNotSignedIn"),
    };
  }

  let formatted;
  try {
    formatted = formatSelectionMessage({
      title: payload.title || "",
      url: payload.url || "",
      selection: payload.selection || "",
      comment: payload.comment || "",
      defaultComment: msg("popoverDefaultComment"),
    });
  } catch {
    return {
      ok: false,
      needsAuth: false,
      preserveOpId: false,
      error: msg("errorNoSelection"),
    };
  }

  const clientMsgId = typeof payload.clientMsgId === "string" && payload.clientMsgId.trim()
    ? payload.clientMsgId.trim()
    : createClientMsgId();

  try {
    const result = await sendToMainConversation({
      hubUrl: state.hubUrl,
      token: state.token,
      text: formatted,
      clientMsgId,
    });
    return {
      ok: true,
      clientMsgId: result.clientMsgId,
      sessionId: result.sessionId,
      machineId: result.machineId,
    };
  } catch (err) {
    if (err instanceof HubRequestError && err.needsAuth) {
      await clearPairing();
      return {
        ok: false,
        needsAuth: true,
        preserveOpId: false,
        error: msg("errorSessionExpired"),
      };
    }
    const reason = err?.message || "Unknown error";
    return {
      ok: false,
      needsAuth: false,
      preserveOpId: Boolean(err instanceof HubRequestError && err.preserveOpId),
      error: msg("errorSendFailed", [reason]),
    };
  }
}

chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
  if (!message || typeof message.type !== "string") return false;

  if (message.type === "persona.getSettings") {
    readState()
      .then((state) => {
        sendResponse({
          connected: Boolean(state.hubUrl && state.token),
          hubName: state.hubName,
          hubUrl: state.hubUrl,
          showSelectionButton: state.showSelectionButton,
          urlRulesMode: state.urlRulesMode,
          urlRules: state.urlRules,
        });
      })
      .catch(() => {
        sendResponse({
          connected: false,
          hubName: "",
          hubUrl: "",
          showSelectionButton: true,
          urlRulesMode: "blacklist",
          urlRules: "",
        });
      });
    return true;
  }

  if (message.type === "persona.disableOnSite") {
    disableOnSite(message.url || "")
      .then((res) => sendResponse(res))
      .catch((err) => sendResponse({ ok: false, reason: "error", error: err?.message || "Unexpected error" }));
    return true;
  }

  if (message.type === "persona.sendComment") {
    handleSendComment(message)
      .then((res) => sendResponse(res))
      .catch((err) => {
        sendResponse({
          ok: false,
          needsAuth: false,
          preserveOpId: true,
          error: msg("errorSendFailed", [err?.message || "Unexpected error"]),
        });
      });
    return true;
  }

  return false;
});
