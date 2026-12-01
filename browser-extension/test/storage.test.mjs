import test from "node:test";
import assert from "node:assert/strict";
import {
  clearPairing,
  readState,
  saveHubUrl,
  savePairing,
  saveShowSelectionButton,
} from "../lib/storage.js";

function memoryArea() {
  const data = new Map();
  return {
    async get(keys) {
      const out = {};
      for (const k of keys) {
        if (data.has(k)) out[k] = data.get(k);
      }
      return out;
    },
    async set(patch) {
      for (const [k, v] of Object.entries(patch)) data.set(k, v);
    },
    async remove(keys) {
      for (const k of keys) data.delete(k);
    },
  };
}

test("storage defaults, pairing persistence, unrevoked tracking, and toggle preference", async () => {
  const area = memoryArea();
  assert.deepEqual(await readState(area), {
    hubUrl: "",
    hubName: "",
    token: "",
    deviceId: "",
    unrevokedDeviceId: "",
    showSelectionButton: true,
  });

  await saveHubUrl("https://hub.example.com", area);
  await savePairing(
    { hubUrl: "https://hub.example.com", hubName: "Home", token: "tok1", deviceId: "dev1" },
    area,
  );
  await saveShowSelectionButton(false, area);

  let state = await readState(area);
  assert.equal(state.token, "tok1");
  assert.equal(state.deviceId, "dev1");
  assert.equal(state.showSelectionButton, false);

  await clearPairing({ unrevokedDeviceId: "dev1" }, area);
  state = await readState(area);
  assert.equal(state.token, "");
  assert.equal(state.deviceId, "");
  assert.equal(state.hubUrl, "https://hub.example.com");
  assert.equal(state.unrevokedDeviceId, "dev1");

  await savePairing(
    { hubUrl: "https://hub.example.com", hubName: "Home", token: "tok2", deviceId: "dev2" },
    area,
  );
  state = await readState(area);
  assert.equal(state.unrevokedDeviceId, "");
  assert.equal(state.token, "tok2");
});
