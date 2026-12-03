// The native gateway authorizes requests using an HttpOnly cookie. This public value lets features
// that check for a signed-in session run without placing a device credential in this document.
export const SPACEPRO_SESSION = "persona-native-session";
let signedOut = false;

export function isSpaceProGateway(): boolean {
  return typeof location !== "undefined" && location.protocol === "http:"
    && /^p-[a-f0-9]{32}\.persona\.localhost$/.test(location.hostname)
    && Number(location.port) >= 1024 && Number(location.port) <= 65535
    && typeof navigator !== "undefined" && /(?:^|\s)PersonaSpacePro\/1(?:\s|$)/.test(navigator.userAgent);
}

/** Each document starts with its native session. A confirmed refusal retires its work until a new page is opened. */
export function spaceProSession(): string | null {
  return isSpaceProGateway() ? (signedOut ? "" : SPACEPRO_SESSION) : null;
}

export function endSpaceProSession() {
  signedOut = true;
}

/** Browser WebSockets cannot set an Authorization header. The gateway authenticates the handshake by cookie. */
export function socketCredentialQuery(token: string): string {
  return isSpaceProGateway() ? "" : `token=${encodeURIComponent(token)}`;
}

export function socketCredentialSearch(token: string | null): string {
  const query = token === null ? "" : socketCredentialQuery(token);
  return query ? "?" + query : "";
}
