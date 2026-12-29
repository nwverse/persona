import { storedCredentials } from "./compatibility";

// A nonsecret sign-in marker shared by tabs. It follows the same storage scope as persona.token.
export const CREDENTIAL_EPOCH_KEY = "persona.credentialEpoch";

export function credentialEpoch(): string {
  try { return localStorage.getItem(CREDENTIAL_EPOCH_KEY) ?? ""; }
  catch { return ""; }
}

let unshared: (ReturnType<typeof storedCredentials> & { epoch: string }) | undefined;

/** A local pairing could not publish a new epoch for these credentials. */
export function unsharedCredentialEpoch(token: string, tokenId: string, epoch: string): boolean {
  return unshared?.token === token && unshared.tokenId === tokenId && unshared.epoch === epoch;
}

let sequence = 0;
export function renewCredentialEpoch(): boolean {
  let marker: string;
  try { marker = globalThis.crypto.randomUUID(); }
  catch { marker = `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}-${++sequence}`; }
  const epoch = credentialEpoch();
  try {
    localStorage.setItem(CREDENTIAL_EPOCH_KEY, marker);
    if (credentialEpoch() === marker) {
      unshared = undefined;
      return true;
    }
  } catch {
    // Pairing already succeeded; the new epoch could not be shared.
  }
  unshared = { epoch, ...storedCredentials() };
  return false;
}
