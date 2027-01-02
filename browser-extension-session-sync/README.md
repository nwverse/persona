# Persona Browser Session Sync (Chrome / Edge MV3 companion)

A thin Manifest V3 companion extension for the Persona sidebar remote browser profiles
(`remote_strict` and `remote_private_allowed`). It pushes one site's cookies and the active tab's
`localStorage` into a remote browser profile, and revokes a site's cookies and origin storage with one
explicit action. It talks to the Hub contract landed in PR #52466 and keeps personal browser jars
private, site-scoped and revocable.

This companion lives at the top level beside `browser-extension/` on purpose: `extensions/<id>/` is
reserved for Persona Hub marketplace extensions (each requires `persona-extension.json` and a
`catalog/l10n.json` entry), and `browser-extension/` keeps persistent all-site host permissions,
a background service worker and content scripts that this least-privilege companion must not carry.

## Install (unpacked)

1. Open `chrome://extensions` (Chrome) or `edge://extensions` (Edge).
2. Turn on **Developer mode**.
3. Click **Load unpacked** and select this `browser-extension-session-sync/` directory.

There is no background service worker, no content script and no automatic sync. Nothing runs until you
open the popup and click an action.

## Pairing (own-device credential)

1. Open the popup and enter your Persona server address (for example `https://persona.example.com`).
2. Click **Start sign-in**. The extension first asks for host access to that Persona server origin so
   the popup can call the Hub API, verifies the grant, then starts the existing Browser QR sign-in
   handshake (`POST /api/v1/auth/browser-login/start`, `/poll`, `/confirm`).
3. Click **Open Persona Web to approve** and approve the request from your signed-in Persona Web, or
   approve it from a signed-in Persona app. If the approving device shows a two-digit number, enter it
   in the popup and confirm.
4. The Hub issues an independent, revocable `kind: web`, `role: full` device credential. Only that
   credential is stored, in `chrome.storage.local`; the extension never asks for a master token, never
   reads `hub.json` and never writes the token into the DOM or a console.

The cookie and storage-state routes are strictly owner-device-only on the Hub (`byOwnDevice`): a
pairing token, an assistant tool, an extension API token or a read-only credential is refused.

## Push one site

1. Open the site you want to sync in the active tab. The popup shows the site (eTLD+1) and the exact
   page origin.
2. Select the target computer and a remote browser profile. Both start unselected; nothing is
   preselected or pre-checked.
3. Click **Grant site access and review**. The extension requests the browser's optional host
   permission only for the active tab's eTLD+1 (for example `https://example.com/*`,
   `https://*.example.com/*`, `http://example.com/*`, `http://*.example.com/*`), verifies the returned
   grant with `chrome.permissions.contains` and `chrome.permissions.getAll`, and only then reads the
   site's cookies and the active tab's `localStorage`.
4. The confirmation sheet lists only the site, origin, target computer/profile and item counts. It
   never shows cookie names, cookie values, `localStorage` keys or values.
5. Click **Push to remote browser**. The extension sends:

   `POST /api/v1/machines/{mid}/browser/profiles/{profile}/storage-state`

   with the Playwright-compatible body `{ "sites": [site], "cookies": [...], "origins": [{ "origin",
   "localStorage": [{ "name", "value" }] }] }`. The Hub keeps nothing on disk or in the database and
   forwards the payload to the node's `browser.storage_state.import` method.

## Revoke one site

Select the target computer and remote browser profile, then click **Revoke this site**. The extension
sends:

`DELETE /api/v1/machines/{mid}/browser/profiles/{profile}/cookies?site=<etld1>&include_storage=1`

The Hub clears the site's cookies and its origin storage (`localStorage`, IndexedDB, service workers
and cache storage) in one atomic node call.

## Permissions and privacy

- `manifest_version: 3` with `optional_host_permissions` only: `https://*/*` and `http://*/*`. There
  is no `host_permissions` key and no `<all_urls>` pattern. A host permission is requested only for
  (a) the Persona server origin when you click **Start sign-in** and (b) the active tab's eTLD+1 when
  you click **Grant site access and review**. Each grant is verified with `chrome.permissions.contains`
  and `chrome.permissions.getAll` before use, and every Hub call re-checks the Hub origin grant.
- Permissions: `activeTab`, `cookies`, `scripting` and `storage`.
- No background page or service worker, no content scripts, no web accessible resources, no telemetry.
- Zero default selection: the target computer and profile selects start empty, and the confirmation
  sheet has no pre-checked boxes. Pushing and revoking require explicit clicks.
- Zero plaintext display: the DOM, error banners and console show only site names, origins, target
  computer/profile labels and counts. The pending payload stays in popup memory only and is discarded
  after a push, on discard, or when the popup closes. Errors are mapped to stable localized messages;
  raw server text, cookie values, `localStorage` values and tokens are never echoed.
- Fail-closed site rules: only HTTPS registrable sites, or explicit loopback pages (`localhost`,
  `127.0.0.1`, `::1`, HTTP allowed), are accepted. Bare public suffixes, non-loopback IP addresses,
  malformed labels and non-HTTP(S) pages are refused before any permission request or read.
- The extension bundles the complete multi-label, wildcard and exception rules from the Public
  Suffix List snapshot embedded in the Hub's publicsuffix library, so a host the Hub treats as a bare
  public suffix is refused here instead of widening cookie collection. The Hub re-validates every
  site, origin, cookie and quota with the same full Public Suffix List (`server/internal/browsercookies`).

## Limits and errors

Client-side checks fail closed before sending, and Hub errors map to actionable messages:

- Quotas: 8 MiB request body, 20 origins, 500 `localStorage` entries and 1 MiB per origin, 20,000
  cookies, 8,192 bytes per cookie value.
- Missing `remote_browser_storage_state_v1` capability: the Hub answers HTTP 409; the popup says that
  Persona on that computer does not support browser storage sync and asks you to update it. Nothing
  is sent silently as cookies only.
- Offline computer, unsupported remote browser cookies capability, invalid sites, oversized payloads,
  expired or forbidden sign-in, older Hub without the route: each maps to its own localized message.
- Values are never part of an error message.

## Run tests

```sh
node --test browser-extension-session-sync/test/*.test.mjs
# or
cd browser-extension-session-sync && npm test
```

The suite uses Node's built-in test runner with no dependencies. It covers manifest permission hard
gates, eTLD+1 derivation, zero-plaintext redaction, payload and quota construction, request
construction, push and revoke flows, capability-missing and error handling, and the popup's
zero-default-selection and zero-plaintext behavior.
