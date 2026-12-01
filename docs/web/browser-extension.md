# Browser extension

Who this serves: everyday people reading webpages who want to highlight a passage, write a short comment or question, and send it straight to their Persona main conversation without leaving the page.

The unpacked Manifest V3 extension lives in `browser-extension/` (no build step required for development or loading unpacked in Chromium-based browsers).

## Pairing and credentials

- The extension pairs with a Persona hub using the existing **Browser QR sign-in** handshake (`POST /api/v1/auth/browser-login/start`, `/poll`, `/confirm`; `docs/protocol/protocol.md`, "Browser QR sign-in").
- The hub accepts verified browser-extension origins (`chrome-extension://`, `moz-extension://`, `safari-web-extension://`) on the `start`, `poll`, and `confirm` handshake routes while keeping `approve`, `/admin`, and all web origins strictly same-origin.
- After the user scans the QR code on a paired phone and enters the two-digit confirmation number in the popup, the hub issues a revocable `kind: web`, `role: full` device credential stored only in `chrome.storage.local`.
- The extension never asks for or stores a plaintext master token and never reads `hub.json`.
- Signing out in the popup calls `DELETE /api/v1/auth/tokens/{id}` to revoke the device credential on the hub. If the hub cannot be reached, the popup explains the failure and offers **Sign out locally**, retaining the unrevoked device ID so the next QR sign-in passes `replaces` and revokes it automatically.

## In-page selection and comment flow

- **Entry points**:
  - Highlighting text on any `http://` or `https://` page shows a lightweight floating pill (`Ask Persona`) near the selection. Users can turn this button off in the extension popup.
  - Right-clicking any text selection offers **Comment to Persona** regardless of the floating button setting.
- **Popover**: rendered inside an isolated Shadow DOM (`content.js`) that follows `prefers-color-scheme` (light and dark) so host page styles never interfere with Persona UI and Persona styles never leak into webpages.
- **Message format**: matches iOS, Android, and Web (`browser-extension/lib/context-xml.js`, matching `web/src/lib/context-xml.ts` and `web/src/lib/context-body.ts`):

  ```xml
  <persona-context kind="context" title="…" url="…">
  Selected passage
  </persona-context>

  User comment (or localized default prompt when left blank)
  ```

  Any literal `<persona-context>` / `</persona-context>` / `<jarvis-context>` tag inside the selected text is escaped (`&lt;…`), attributes are XML-escaped, and only `http://` / `https://` URLs are included in `url`.
- **Delivery and failure recovery**:
  - Resolves the main conversation via `GET /api/v1/assistant`, then sends to `POST /api/v1/sessions/{mid}/{sid}/messages` with `client_msg_id` and `X-Persona-Op-Id` (or `POST /api/v1/assistant/conversations` with `main: true` when no main conversation exists yet).
  - Never navigates away from the current page.
  - Shows immediate local `Sending…` feedback, confirms with an in-page toast on receipt, and retains the comment draft on failure with clear error feedback and idempotent retry (reusing `client_msg_id` on uncertain network/5xx errors, minting a new ID after explicit 4xx refusals, and prompting re-sign-in on `401`).

## Localization

All user-facing copy ships in `en`, `zh_CN`, and `ja` under `browser-extension/_locales/`.

## Verification

- Extension unit tests: `node --test browser-extension/test/*.test.mjs`
- Hub browser-login extension origin tests: `cd server && go test ./internal/hub -run TestBrowserLogin`
