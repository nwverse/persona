// Popup controller. Nothing runs in the background: the popup reads the active tab, requests the
// active site's eTLD+1 permission only on an explicit click, shows only site/origin, target and item
// counts, and never writes cookie values, localStorage values or tokens into the DOM, storage or a
// console. The pending payload lives in this popup's memory only and is discarded on push or close.

import {
  checkHubPermission,
  clearPairing,
  ensureHubPermission,
  ensureSitePermission,
  loadMachines,
  pushSite,
  readPairing,
  reviewSite,
  revokeSite,
  savePairing,
  siteSessionForUrl,
} from "./lib/flow.js";
import {
  confirmBrowserLogin,
  normalizeHubUrl,
  pollBrowserLogin,
  revokeDeviceCredential,
  startBrowserLogin,
} from "./lib/hub-client.js";
import { errorKey } from "./lib/redact.js";

const POLL_INTERVAL_MS = 1500;

const state = {
  pairing: null,
  tab: null,
  session: null,
  machines: [],
  pending: null,
  challenge: null,
  pollTimer: null,
  polling: false,
  busy: false,
};

const $ = (id) => document.getElementById(id);

function t(key, substitutions = []) {
  const api = globalThis.chrome?.i18n;
  if (api && typeof api.getMessage === "function") {
    const text = api.getMessage(key, substitutions.map(String));
    if (text) return text;
  }
  return key;
}

function setText(id, text) {
  const element = $(id);
  if (element) element.textContent = text;
}

function setHidden(id, hidden) {
  const element = $(id);
  if (element) element.hidden = hidden;
}

function clearActionMessages() {
  setText("action-status", "");
  setText("action-error", "");
  setHidden("action-error", true);
}

function showActionError(text) {
  setText("action-status", "");
  setText("action-error", text);
  setHidden("action-error", false);
}

function showActionStatus(text) {
  setText("action-error", "");
  setHidden("action-error", true);
  setText("action-status", text);
}

function showPairingError(text) {
  setText("pairing-error", text);
  setHidden("pairing-error", false);
}

function clearPairingError() {
  setText("pairing-error", "");
  setHidden("pairing-error", true);
}

function pairingErrorText(error) {
  if (error && error.status === 404) return t("errorHubTooOld");
  if (error && error.kind === "invalid_host") return t("errorHubUrl");
  if (error && error.kind === "network") return t("errorNetwork");
  if (error && error.kind === "forbidden") return t("errorForbidden");
  return t("errorUnexpected");
}

function stopPolling() {
  if (state.pollTimer !== null) {
    clearInterval(state.pollTimer);
    state.pollTimer = null;
  }
  state.polling = false;
}

function selectedMachine() {
  const id = $("machine-select")?.value || "";
  return state.machines.find((machine) => machine.id === id) || null;
}

function selectedProfileLabel() {
  const profile = $("profile-select")?.value || "";
  if (profile === "remote_strict") return t("profileRemoteStrict");
  if (profile === "remote_private_allowed") return t("profileRemotePrivateAllowed");
  return "";
}

function renderSummary() {
  if (!state.pending) {
    setHidden("confirm-sheet", true);
    return;
  }
  const { summary } = state.pending;
  setText("summary-site", t("summarySite", [summary.sites.join(", ")]));
  setText("summary-origin", t("summaryOrigin", [summary.origins.join(", ") || state.pending.origin]));
  const machine = selectedMachine();
  setText("summary-target", t("summaryTarget", [
    machine ? machine.name : t("machinePlaceholder"),
    selectedProfileLabel() || t("profilePlaceholder"),
  ]));
  setText("summary-cookies", t("summaryCookies", [String(summary.cookieCount)]));
  setText("summary-localstorage", t("summaryLocalStorage", [String(summary.localStorageKeyCount)]));
  if (summary.skippedCookies > 0) {
    setText("summary-skipped", t("summarySkipped", [String(summary.skippedCookies)]));
    setHidden("summary-skipped", false);
  } else {
    setText("summary-skipped", "");
    setHidden("summary-skipped", true);
  }
  setText("summary-no-values", t("summaryNoValues"));
  setHidden("confirm-sheet", false);
}

function updateControls() {
  const busy = state.busy;
  const paired = Boolean(state.pairing);
  const sessionOk = paired && state.session?.ok === true;
  const machineId = $("machine-select")?.value || "";
  const profile = $("profile-select")?.value || "";
  const targetReady = Boolean(machineId && profile);
  const machineSelect = $("machine-select");
  const profileSelect = $("profile-select");
  if (machineSelect) machineSelect.disabled = busy || !paired;
  if (profileSelect) profileSelect.disabled = busy || !paired;
  const reviewBtn = $("review-btn");
  if (reviewBtn) reviewBtn.disabled = busy || !sessionOk;
  const revokeBtn = $("revoke-btn");
  if (revokeBtn) revokeBtn.disabled = busy || !sessionOk || !targetReady;
  const pushBtn = $("push-btn");
  if (pushBtn) pushBtn.disabled = busy || !state.pending || !targetReady;
  const discardBtn = $("discard-btn");
  if (discardBtn) discardBtn.disabled = busy || !state.pending;
  const signOutBtn = $("sign-out-btn");
  if (signOutBtn) signOutBtn.disabled = busy;
  const startBtn = $("start-signin-btn");
  if (startBtn) startBtn.disabled = busy;
  const confirmBtn = $("confirm-btn");
  if (confirmBtn) confirmBtn.disabled = busy;
  const webAuthBtn = $("open-web-auth-btn");
  if (webAuthBtn) webAuthBtn.disabled = busy;
  const hubInput = $("hub-url-input");
  if (hubInput) hubInput.disabled = busy;
  const confirmInput = $("confirm-number");
  if (confirmInput) confirmInput.disabled = busy;
  setHidden("confirm-sheet", !state.pending);
  if (state.pending) renderSummary();
}

function renderSite() {
  if (state.session?.ok) {
    setText("site-value", state.session.site);
    setText("origin-value", state.session.origin);
    setText("site-error", "");
    setHidden("site-error", true);
    return;
  }
  setText("site-value", "-");
  setText("origin-value", "-");
  setText("site-error", t(state.session?.error?.key || "errorUnexpected"));
  setHidden("site-error", false);
}

function populateMachines() {
  const select = $("machine-select");
  if (!select) return;
  const placeholder = document.createElement("option");
  placeholder.value = "";
  placeholder.textContent = t("machinePlaceholder");
  placeholder.disabled = true;
  placeholder.selected = true;
  const options = [placeholder];
  for (const machine of state.machines) {
    const option = document.createElement("option");
    option.value = machine.id;
    option.textContent = t("machineOption", [machine.name, machine.online ? t("onlineMachine") : t("offlineMachine")]);
    options.push(option);
  }
  select.replaceChildren(...options);
  select.value = "";
}

function populateProfiles() {
  const select = $("profile-select");
  if (!select) return;
  const placeholder = document.createElement("option");
  placeholder.value = "";
  placeholder.textContent = t("profilePlaceholder");
  placeholder.disabled = true;
  placeholder.selected = true;
  const strict = document.createElement("option");
  strict.value = "remote_strict";
  strict.textContent = t("profileRemoteStrict");
  const privateAllowed = document.createElement("option");
  privateAllowed.value = "remote_private_allowed";
  privateAllowed.textContent = t("profileRemotePrivateAllowed");
  select.replaceChildren(placeholder, strict, privateAllowed);
  select.value = "";
}

async function refreshTab() {
  let tab = null;
  try {
    const tabs = await chrome.tabs.query({ active: true, currentWindow: true });
    tab = Array.isArray(tabs) ? tabs[0] : null;
  } catch {
    tab = null;
  }
  state.tab = tab || null;
  state.session = siteSessionForUrl(tab?.url || "");
  state.pending = null;
  renderSite();
  updateControls();
}

async function refreshMachines() {
  if (!state.pairing) return;
  state.machines = [];
  populateMachines();
  const permission = await checkHubPermission(state.pairing.hubUrl, { permissions: chrome.permissions });
  if (!permission.ok) {
    showActionError(t(permission.error.key));
    updateControls();
    return;
  }
  const response = await loadMachines({ hubUrl: state.pairing.hubUrl, token: state.pairing.token, fetchFn: fetch });
  if (!response.ok) {
    showActionError(t(response.error.key));
    updateControls();
    return;
  }
  state.machines = response.machines;
  populateMachines();
  if (state.machines.length === 0) showActionStatus(t("machinesEmpty"));
  updateControls();
}

function showPairing() {
  setHidden("main-view", true);
  setHidden("pairing-view", false);
  setHidden("sign-out-btn", true);
  setText("connection-label", "");
  clearActionMessages();
  updateControls();
}

function showMain() {
  stopPolling();
  state.challenge = null;
  setHidden("pairing-view", true);
  setHidden("pairing-progress", true);
  setHidden("confirm-form", true);
  setHidden("main-view", false);
  setHidden("sign-out-btn", false);
  clearPairingError();
  clearActionMessages();
  let host = state.pairing.hubUrl;
  try {
    host = new URL(state.pairing.hubUrl).host;
  } catch {
    // Keep the stored address as-is when it cannot be parsed.
  }
  setText("connection-label", t("connectionLabel", [host]));
  updateControls();
  void refreshTab();
  void refreshMachines();
}

async function completeSignIn(hubUrl, issued) {
  stopPolling();
  await savePairing({ hubUrl, token: issued.token, deviceId: issued.id }, chrome.storage.local);
  state.pairing = { hubUrl, token: issued.token, deviceId: issued.id };
  state.challenge = null;
  setHidden("pairing-progress", true);
  setHidden("confirm-form", true);
  const hubInput = $("hub-url-input");
  if (hubInput) hubInput.value = "";
  showMain();
}

async function pollOnce() {
  if (state.polling || !state.challenge) return;
  state.polling = true;
  const challenge = state.challenge;
  try {
    const permission = await checkHubPermission(challenge.hubUrl, { permissions: chrome.permissions });
    if (!permission.ok) {
      stopPolling();
      state.challenge = null;
      setHidden("pairing-progress", true);
      showPairingError(t(permission.error.key));
      return;
    }
    const response = await pollBrowserLogin(challenge.hubUrl, { id: challenge.id, secret: challenge.secret }, { fetchFn: fetch });
    if (state.challenge !== challenge) return;
    if (response.state === "approved" && response.token && response.id) {
      await completeSignIn(challenge.hubUrl, response);
      return;
    }
    if (response.state === "confirm") {
      setHidden("confirm-form", false);
      setText("pairing-status", t("pairingConfirmHint"));
      return;
    }
    if (response.state === "denied" || response.state === "voided") {
      stopPolling();
      state.challenge = null;
      setHidden("pairing-progress", true);
      showPairingError(t(response.state === "denied" ? "pairingDenied" : "pairingVoided"));
    }
  } catch (error) {
    if (state.challenge !== challenge) return;
    if (error && error.status === 410) {
      stopPolling();
      state.challenge = null;
      setHidden("pairing-progress", true);
      showPairingError(t("pairingExpired"));
      return;
    }
    if (error && (error.state === "denied" || error.state === "voided")) {
      stopPolling();
      state.challenge = null;
      setHidden("pairing-progress", true);
      showPairingError(t(error.state === "denied" ? "pairingDenied" : "pairingVoided"));
      return;
    }
    stopPolling();
    state.challenge = null;
    setHidden("pairing-progress", true);
    showPairingError(pairingErrorText(error));
  } finally {
    state.polling = false;
  }
}

async function beginSignIn() {
  if (state.busy) return;
  clearPairingError();
  const hubUrl = normalizeHubUrl($("hub-url-input")?.value || "");
  if (!hubUrl) {
    showPairingError(t("errorHubUrl"));
    return;
  }
  state.busy = true;
  updateControls();
  try {
    const permission = await ensureHubPermission(hubUrl, { permissions: chrome.permissions });
    if (!permission.ok) {
      showPairingError(t(permission.error.key));
      return;
    }
    const challenge = await startBrowserLogin(hubUrl, { name: t("extName") }, { fetchFn: fetch });
    state.challenge = {
      hubUrl,
      id: challenge.id,
      secret: challenge.secret,
      authUrl: `${hubUrl}/#/authorize-browser?request=${encodeURIComponent(challenge.id)}`,
    };
    setHidden("pairing-progress", false);
    setHidden("confirm-form", true);
    setHidden("open-web-auth-btn", false);
    setText("pairing-status", t("pairingWaiting"));
    stopPolling();
    state.pollTimer = setInterval(() => { void pollOnce(); }, POLL_INTERVAL_MS);
  } catch (error) {
    showPairingError(pairingErrorText(error));
  } finally {
    state.busy = false;
    updateControls();
  }
}

async function confirmSignIn() {
  if (state.busy || !state.challenge) return;
  const number = $("confirm-number")?.value || "";
  if (!/^[0-9]{2}$/.test(number)) {
    showPairingError(t("pairingNumberInvalid"));
    return;
  }
  clearPairingError();
  state.busy = true;
  updateControls();
  const challenge = state.challenge;
  try {
    const permission = await checkHubPermission(challenge.hubUrl, { permissions: chrome.permissions });
    if (!permission.ok) {
      showPairingError(t(permission.error.key));
      return;
    }
    const issued = await confirmBrowserLogin(challenge.hubUrl, { id: challenge.id, secret: challenge.secret, number }, { fetchFn: fetch });
    if (state.challenge !== challenge) return;
    if (issued.state === "approved" && issued.token && issued.id) {
      await completeSignIn(challenge.hubUrl, issued);
      return;
    }
    showPairingError(t("pairingNumberInvalid"));
  } catch (error) {
    if (state.challenge !== challenge) return;
    if (error && error.status === 410) {
      stopPolling();
      state.challenge = null;
      setHidden("pairing-progress", true);
      showPairingError(t("pairingExpired"));
      return;
    }
    if (error && error.state === "denied") {
      stopPolling();
      state.challenge = null;
      setHidden("pairing-progress", true);
      showPairingError(t("pairingDenied"));
      return;
    }
    if (error && error.state === "voided") {
      stopPolling();
      state.challenge = null;
      setHidden("pairing-progress", true);
      showPairingError(t("pairingVoided"));
      return;
    }
    showPairingError(pairingErrorText(error));
  } finally {
    state.busy = false;
    updateControls();
  }
}

async function signOut() {
  if (state.busy) return;
  state.busy = true;
  updateControls();
  try {
    if (state.pairing) {
      const permission = await checkHubPermission(state.pairing.hubUrl, { permissions: chrome.permissions });
      if (permission.ok) {
        await revokeDeviceCredential(state.pairing.hubUrl, state.pairing.token, state.pairing.deviceId, { fetchFn: fetch });
      }
    }
    await clearPairing(chrome.storage.local);
    state.pairing = null;
    state.machines = [];
    state.pending = null;
    state.session = null;
    state.tab = null;
    state.challenge = null;
    stopPolling();
    showPairing();
  } finally {
    state.busy = false;
    updateControls();
  }
}

async function onReviewClick() {
  if (state.busy || !state.pairing || !state.session?.ok) return;
  const session = state.session;
  const tab = state.tab;
  clearActionMessages();
  state.busy = true;
  setText("review-btn", t("reviewingButton"));
  updateControls();
  try {
    const permission = await ensureSitePermission(session.site, { permissions: chrome.permissions });
    if (!permission.ok) {
      showActionError(t(permission.error.key));
      return;
    }
    const reviewed = await reviewSite({
      tabId: tab.id,
      site: session.site,
      origin: session.origin,
      permissions: chrome.permissions,
      cookies: chrome.cookies,
      scripting: chrome.scripting,
    });
    if (!reviewed.ok) {
      showActionError(t(reviewed.error.key));
      return;
    }
    state.pending = {
      payload: reviewed.payload,
      summary: reviewed.summary,
      site: session.site,
      origin: session.origin,
    };
    renderSummary();
  } catch {
    showActionError(t("errorUnexpected"));
  } finally {
    state.busy = false;
    setText("review-btn", t("reviewButton"));
    updateControls();
  }
}

async function onPushClick() {
  if (state.busy || !state.pairing || !state.pending) return;
  const machineId = $("machine-select")?.value || "";
  const profile = $("profile-select")?.value || "";
  if (!machineId || !profile) {
    showActionError(t("errorSelectionRequired"));
    return;
  }
  clearActionMessages();
  state.busy = true;
  setText("push-btn", t("pushingButton"));
  updateControls();
  try {
    const permission = await checkHubPermission(state.pairing.hubUrl, { permissions: chrome.permissions });
    if (!permission.ok) {
      showActionError(t(permission.error.key));
      return;
    }
    const response = await pushSite({
      hubUrl: state.pairing.hubUrl,
      token: state.pairing.token,
      machineId,
      profile,
      payload: state.pending.payload,
      fetchFn: fetch,
    });
    if (!response.ok) {
      showActionError(t(response.error.key));
      return;
    }
    const machine = selectedMachine();
    const machineName = machine ? machine.name : machineId;
    const profileLabel = selectedProfileLabel();
    state.pending = null;
    setHidden("confirm-sheet", true);
    showActionStatus(t("pushSuccess", [
      String(response.result.importedCookies),
      String(response.result.importedStorageKeys),
      machineName,
      profileLabel,
    ]));
  } catch {
    showActionError(t("errorUnexpected"));
  } finally {
    state.busy = false;
    setText("push-btn", t("pushButton"));
    updateControls();
  }
}

async function onRevokeClick() {
  if (state.busy || !state.pairing || !state.session?.ok) return;
  const machineId = $("machine-select")?.value || "";
  const profile = $("profile-select")?.value || "";
  if (!machineId || !profile) {
    showActionError(t("errorSelectionRequired"));
    return;
  }
  clearActionMessages();
  state.busy = true;
  setText("revoke-btn", t("revokingButton"));
  updateControls();
  try {
    const permission = await checkHubPermission(state.pairing.hubUrl, { permissions: chrome.permissions });
    if (!permission.ok) {
      showActionError(t(permission.error.key));
      return;
    }
    const response = await revokeSite({
      hubUrl: state.pairing.hubUrl,
      token: state.pairing.token,
      machineId,
      profile,
      site: state.session.site,
      fetchFn: fetch,
    });
    if (!response.ok) {
      showActionError(t(response.error.key));
      return;
    }
    const machine = selectedMachine();
    const machineName = machine ? machine.name : machineId;
    showActionStatus(t("revokeSuccess", [
      state.session.site,
      String(response.result.clearedOrigins),
      machineName,
      selectedProfileLabel(),
    ]));
  } catch {
    showActionError(t("errorUnexpected"));
  } finally {
    state.busy = false;
    setText("revoke-btn", t("revokeButton"));
    updateControls();
  }
}

function onDiscardClick() {
  if (state.busy) return;
  state.pending = null;
  clearActionMessages();
  renderSummary();
  updateControls();
}

function onSelectionChange() {
  if (state.busy) return;
  clearActionMessages();
  if (state.pending) renderSummary();
  updateControls();
}

function bindStaticText() {
  const bindings = [
    ["popup-title", "popupTitle"],
    ["sign-out-btn", "signOut"],
    ["pairing-heading", "pairingHeading"],
    ["pairing-hint", "pairingHint"],
    ["hub-url-label", "hubUrlLabel"],
    ["start-signin-btn", "startSignIn"],
    ["open-web-auth-btn", "openWebAuth"],
    ["confirm-label", "confirmLabel"],
    ["pairing-confirm-hint", "pairingConfirmHint"],
    ["confirm-btn", "confirmButton"],
    ["current-site-heading", "currentSiteHeading"],
    ["site-label", "siteLabel"],
    ["origin-label", "originLabel"],
    ["target-heading", "targetHeading"],
    ["machine-label", "machineLabel"],
    ["profile-label", "profileLabel"],
    ["review-btn", "reviewButton"],
    ["revoke-btn", "revokeButton"],
    ["confirm-heading", "confirmHeading"],
    ["push-btn", "pushButton"],
    ["discard-btn", "discardButton"],
  ];
  for (const [id, key] of bindings) setText(id, t(key));
  const hubInput = $("hub-url-input");
  if (hubInput) hubInput.placeholder = t("hubUrlPlaceholder");
}

function bindEvents() {
  $("connect-form")?.addEventListener("submit", (event) => {
    event.preventDefault();
    void beginSignIn();
  });
  $("confirm-form")?.addEventListener("submit", (event) => {
    event.preventDefault();
    void confirmSignIn();
  });
  $("open-web-auth-btn")?.addEventListener("click", () => {
    if (!state.challenge?.authUrl) return;
    chrome.tabs.create({ url: state.challenge.authUrl });
  });
  $("sign-out-btn")?.addEventListener("click", () => { void signOut(); });
  $("machine-select")?.addEventListener("change", onSelectionChange);
  $("profile-select")?.addEventListener("change", onSelectionChange);
  $("review-btn")?.addEventListener("click", () => { void onReviewClick(); });
  $("push-btn")?.addEventListener("click", () => { void onPushClick(); });
  $("discard-btn")?.addEventListener("click", onDiscardClick);
  $("revoke-btn")?.addEventListener("click", () => { void onRevokeClick(); });
}

async function init() {
  bindStaticText();
  populateProfiles();
  bindEvents();
  let pairing = null;
  try {
    pairing = await readPairing(chrome.storage.local);
  } catch {
    pairing = null;
  }
  if (pairing) {
    state.pairing = pairing;
    showMain();
  } else {
    showPairing();
  }
}

if (typeof document !== "undefined" && typeof chrome !== "undefined" && chrome.storage?.local) {
  void init();
}
