// Storage wrapper over chrome.storage.local for revocable device credentials and user preferences.
// Never stores plaintext master tokens or reads hub.json.

export const STORAGE_KEYS = Object.freeze({
  hubUrl: "persona.hubUrl",
  hubName: "persona.hubName",
  token: "persona.deviceToken",
  deviceId: "persona.deviceId",
  unrevokedDeviceId: "persona.unrevokedDeviceId",
  showSelectionButton: "persona.showSelectionButton",
});

function defaultArea() {
  if (typeof chrome !== "undefined" && chrome.storage?.local) {
    return chrome.storage.local;
  }
  throw new Error("chrome.storage.local is unavailable");
}

export async function readState(area = defaultArea()) {
  const keys = Object.values(STORAGE_KEYS);
  const raw = await area.get(keys);
  return {
    hubUrl: typeof raw[STORAGE_KEYS.hubUrl] === "string" ? raw[STORAGE_KEYS.hubUrl] : "",
    hubName: typeof raw[STORAGE_KEYS.hubName] === "string" ? raw[STORAGE_KEYS.hubName] : "",
    token: typeof raw[STORAGE_KEYS.token] === "string" ? raw[STORAGE_KEYS.token] : "",
    deviceId: typeof raw[STORAGE_KEYS.deviceId] === "string" ? raw[STORAGE_KEYS.deviceId] : "",
    unrevokedDeviceId: typeof raw[STORAGE_KEYS.unrevokedDeviceId] === "string" ? raw[STORAGE_KEYS.unrevokedDeviceId] : "",
    showSelectionButton: raw[STORAGE_KEYS.showSelectionButton] !== false,
  };
}

export async function saveHubUrl(hubUrl, area = defaultArea()) {
  await area.set({ [STORAGE_KEYS.hubUrl]: hubUrl });
}

export async function savePairing({ hubUrl, hubName = "", token, deviceId }, area = defaultArea()) {
  await area.set({
    [STORAGE_KEYS.hubUrl]: hubUrl,
    [STORAGE_KEYS.hubName]: hubName,
    [STORAGE_KEYS.token]: token,
    [STORAGE_KEYS.deviceId]: deviceId,
  });
  await area.remove([STORAGE_KEYS.unrevokedDeviceId]);
}

export async function clearPairing({ unrevokedDeviceId = "" } = {}, area = defaultArea()) {
  await area.remove([STORAGE_KEYS.token, STORAGE_KEYS.deviceId]);
  if (unrevokedDeviceId) {
    await area.set({ [STORAGE_KEYS.unrevokedDeviceId]: unrevokedDeviceId });
  } else {
    await area.remove([STORAGE_KEYS.unrevokedDeviceId]);
  }
}

export async function saveShowSelectionButton(enabled, area = defaultArea()) {
  await area.set({ [STORAGE_KEYS.showSelectionButton]: Boolean(enabled) });
}
