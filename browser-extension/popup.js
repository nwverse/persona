import {
  checkHubHealth,
  confirmBrowserLogin,
  HubRequestError,
  normalizeHubUrl,
  pollBrowserLogin,
  revokeDeviceCredential,
  startBrowserLogin,
} from "./lib/hub-client.js";
import { renderQrSvg } from "./lib/qr-render.js";
import {
  clearPairing,
  readState,
  saveHubUrl,
  savePairing,
  saveShowSelectionButton,
} from "./lib/storage.js";

function msg(key, substitutions) {
  try {
    return chrome.i18n.getMessage(key, substitutions) || key;
  } catch {
    return key;
  }
}

function applyI18n() {
  for (const el of document.querySelectorAll("[data-i18n]")) {
    const key = el.getAttribute("data-i18n");
    if (key) el.textContent = msg(key);
  }
  const urlInput = document.getElementById("hub-url-input");
  if (urlInput) urlInput.placeholder = msg("popupServerPlaceholder");
}

const viewSetup = document.getElementById("view-setup");
const viewQr = document.getElementById("view-qr");
const viewConnected = document.getElementById("view-connected");
const connectedBadge = document.getElementById("connected-badge");

const connectForm = document.getElementById("connect-form");
const hubUrlInput = document.getElementById("hub-url-input");
const setupError = document.getElementById("setup-error");
const connectBtn = document.getElementById("connect-btn");

const qrBox = document.getElementById("qr-box");
const confirmForm = document.getElementById("confirm-form");
const confirmNumber = document.getElementById("confirm-number");
const confirmBtn = document.getElementById("confirm-btn");
const qrStatus = document.getElementById("qr-status");
const qrError = document.getElementById("qr-error");
const qrBackBtn = document.getElementById("qr-back-btn");
const qrRefreshBtn = document.getElementById("qr-refresh-btn");

const hubNameEl = document.getElementById("hub-name");
const hubUrlDisplay = document.getElementById("hub-url-display");
const toggleSelectionBtn = document.getElementById("toggle-selection-btn");
const openPersonaBtn = document.getElementById("open-persona-btn");
const signOutBtn = document.getElementById("signout-btn");
const connectedActions = document.getElementById("connected-actions");
const signOutConfirm = document.getElementById("signout-confirm");
const signOutMessage = document.getElementById("signout-message");
const signOutCancelBtn = document.getElementById("signout-cancel-btn");
const signOutYesBtn = document.getElementById("signout-yes-btn");

let state = null;
let activeChallenge = null;
let activeHubMeta = null;
let pollTimer = null;
let flowSeq = 0;
let forceLocalSignOut = false;

function stopPolling() {
  clearTimeout(pollTimer);
  pollTimer = null;
}

function showView(name) {
  viewSetup.hidden = name !== "setup";
  viewQr.hidden = name !== "qr";
  viewConnected.hidden = name !== "connected";
  connectedBadge.hidden = name !== "connected";
}

function showSetupError(text) {
  setupError.textContent = text;
  setupError.hidden = !text;
}

function showQrError(text) {
  qrError.textContent = text;
  qrError.hidden = !text;
}

function renderConnected(current) {
  stopPolling();
  state = current;
  hubNameEl.textContent = current.hubName || current.hubUrl;
  hubUrlDisplay.textContent = current.hubUrl;
  toggleSelectionBtn.checked = current.showSelectionButton;
  forceLocalSignOut = false;
  signOutConfirm.hidden = true;
  connectedActions.hidden = false;
  showView("connected");
}

function renderSetup(current) {
  stopPolling();
  state = current;
  hubUrlInput.value = current.hubUrl || "";
  showSetupError("");
  connectBtn.disabled = false;
  connectBtn.textContent = msg("popupConnectButton");
  showView("setup");
}

async function completeSignIn(credential) {
  stopPolling();
  const hubUrl = activeHubMeta?.hubUrl || state?.hubUrl || "";
  const hubName = activeHubMeta?.hubName || "";
  await savePairing({
    hubUrl,
    hubName,
    token: credential.token,
    deviceId: credential.id,
  });
  activeChallenge = null;
  const updated = await readState();
  renderConnected(updated);
}

async function beginQrFlow(rawUrl) {
  const normalized = normalizeHubUrl(rawUrl);
  if (!normalized) {
    showSetupError(msg("popupErrorBadUrl"));
    return;
  }

  const seq = ++flowSeq;
  stopPolling();
  showSetupError("");
  connectBtn.disabled = true;
  connectBtn.textContent = msg("popupConnecting");

  try {
    const health = await checkHubHealth(normalized);
    if (seq !== flowSeq) return;
    if (!health.supportsBrowserQrLogin) {
      connectBtn.disabled = false;
      connectBtn.textContent = msg("popupConnectButton");
      showSetupError(msg("popupErrorNoQrSupport"));
      return;
    }

    await saveHubUrl(health.hubUrl);
    activeHubMeta = health;
    const latest = await readState();
    const challenge = await startBrowserLogin(health.hubUrl, {
      name: msg("popupDeviceName"),
      replaces: latest.unrevokedDeviceId || "",
    });
    if (seq !== flowSeq) return;

    activeChallenge = challenge;
    qrBox.innerHTML = renderQrSvg(challenge.qr?.rows || [], {
      size: 184,
      label: msg("popupQrTitle"),
    });
    qrBox.hidden = false;
    confirmForm.hidden = true;
    confirmNumber.value = "";
    confirmBtn.disabled = true;
    confirmBtn.textContent = msg("popupQrConfirm");
    qrStatus.textContent = msg("popupQrHint");
    showQrError("");
    showView("qr");

    schedulePoll(seq);
  } catch (err) {
    if (seq !== flowSeq) return;
    connectBtn.disabled = false;
    connectBtn.textContent = msg("popupConnectButton");
    showSetupError(err?.message || "Connection failed");
  }
}

function schedulePoll(seq) {
  stopPolling();
  pollTimer = setTimeout(async () => {
    if (seq !== flowSeq || !activeChallenge || !activeHubMeta) return;
    try {
      const res = await pollBrowserLogin(activeHubMeta.hubUrl, {
        id: activeChallenge.id,
        secret: activeChallenge.secret,
      });
      if (seq !== flowSeq) return;

      if (res.state === "approved" && res.token && res.id) {
        await completeSignIn(res);
        return;
      }
      if (res.state === "scanned") {
        qrStatus.textContent = msg("popupQrScanned");
        schedulePoll(seq);
        return;
      }
      if (res.state === "confirm") {
        qrBox.hidden = true;
        confirmForm.hidden = false;
        qrStatus.textContent = "";
        confirmNumber.focus();
        schedulePoll(seq);
        return;
      }
      if (res.state === "denied") {
        qrBox.hidden = true;
        confirmForm.hidden = true;
        qrStatus.textContent = "";
        showQrError(msg("popupQrDenied"));
        return;
      }
      if (res.state === "voided") {
        qrBox.hidden = true;
        confirmForm.hidden = true;
        qrStatus.textContent = "";
        showQrError(msg("popupQrVoided"));
        return;
      }
      schedulePoll(seq);
    } catch (err) {
      if (seq !== flowSeq) return;
      if (err instanceof HubRequestError && err.status === 410) {
        qrBox.hidden = true;
        confirmForm.hidden = true;
        qrStatus.textContent = "";
        showQrError(msg("popupQrExpired"));
        return;
      }
      // Transient network hiccup: keep polling until expiry or user cancels.
      schedulePoll(seq);
    }
  }, 1500);
}

connectForm.addEventListener("submit", (e) => {
  e.preventDefault();
  void beginQrFlow(hubUrlInput.value);
});

qrBackBtn.addEventListener("click", async () => {
  flowSeq++;
  stopPolling();
  activeChallenge = null;
  renderSetup(await readState());
});

qrRefreshBtn.addEventListener("click", () => {
  void beginQrFlow(activeHubMeta?.hubUrl || hubUrlInput.value);
});

confirmNumber.addEventListener("input", () => {
  confirmNumber.value = confirmNumber.value.replace(/\D/g, "").slice(0, 2);
  confirmBtn.disabled = confirmNumber.value.length !== 2;
});

confirmForm.addEventListener("submit", async (e) => {
  e.preventDefault();
  if (!activeChallenge || !activeHubMeta || confirmNumber.value.length !== 2) return;
  const seq = flowSeq;
  confirmBtn.disabled = true;
  confirmBtn.textContent = msg("popupQrConfirming");
  showQrError("");
  try {
    const res = await confirmBrowserLogin(activeHubMeta.hubUrl, {
      id: activeChallenge.id,
      secret: activeChallenge.secret,
      number: confirmNumber.value,
    });
    if (seq !== flowSeq) return;
    if (res.state === "approved" && res.token && res.id) {
      await completeSignIn(res);
      return;
    }
    confirmBtn.disabled = false;
    confirmBtn.textContent = msg("popupQrConfirm");
  } catch (err) {
    if (seq !== flowSeq) return;
    confirmBtn.disabled = false;
    confirmBtn.textContent = msg("popupQrConfirm");
    if (err instanceof HubRequestError && err.state === "voided") {
      stopPolling();
      confirmForm.hidden = true;
      showQrError(msg("popupQrVoided"));
      return;
    }
    if (err instanceof HubRequestError && err.status === 410) {
      stopPolling();
      confirmForm.hidden = true;
      showQrError(msg("popupQrExpired"));
      return;
    }
    showQrError(err?.message || "Confirmation failed");
  }
});

toggleSelectionBtn.addEventListener("change", async () => {
  await saveShowSelectionButton(toggleSelectionBtn.checked);
});

openPersonaBtn.addEventListener("click", () => {
  if (state?.hubUrl) {
    chrome.tabs.create({ url: state.hubUrl });
  }
});

signOutBtn.addEventListener("click", () => {
  forceLocalSignOut = false;
  signOutMessage.textContent = msg("popupSignOutConfirm");
  signOutYesBtn.textContent = msg("popupSignOutYes");
  connectedActions.hidden = true;
  signOutConfirm.hidden = false;
});

signOutCancelBtn.addEventListener("click", () => {
  forceLocalSignOut = false;
  signOutConfirm.hidden = true;
  connectedActions.hidden = false;
});

signOutYesBtn.addEventListener("click", async () => {
  const current = await readState();
  if (forceLocalSignOut) {
    await clearPairing({ unrevokedDeviceId: current.deviceId });
    renderSetup(await readState());
    return;
  }
  signOutYesBtn.disabled = true;
  const revoke = await revokeDeviceCredential(current.hubUrl, current.token, current.deviceId);
  signOutYesBtn.disabled = false;
  if (revoke.ok) {
    await clearPairing();
    renderSetup(await readState());
    return;
  }
  forceLocalSignOut = true;
  signOutMessage.textContent = msg("popupSignOutRevokeFailed", [revoke.error || "Network error"]);
  signOutYesBtn.textContent = msg("popupSignOutAnyway");
});

window.addEventListener("unload", () => {
  flowSeq++;
  stopPolling();
});

applyI18n();
readState().then((current) => {
  if (current.hubUrl && current.token) {
    renderConnected(current);
  } else {
    renderSetup(current);
  }
});
