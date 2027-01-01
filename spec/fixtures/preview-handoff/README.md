# Remote browser preview handoff (`preview-handoff`)

Shared fixtures for RFC #51948 Stage A1 Slice 4: one-click native app-link and device-bound SSO handoff from the
remote browser preview to the target computer's real browser through the existing
`POST /api/v1/machines/{mid}/open-url` route.

The Go node policy `server/internal/node/preview/local/handoff_rules.go` replays every case in `cases.json` through
`handoff_rules_test.go`. The Web helper `web/src/lib/preview-handoff.ts` replays the same fixture through
`web/src/lib/preview-handoff.test.ts` for additive event parsing and strict client-side preconditions.

## Rules

- **Allowlisted custom schemes:** `lark`, `feishu`, `slack`, `vscode`, `vscode-insiders`, `zoommtg`, `teams`,
  `msteams`, `notion`, `linear`, `figma` (case-insensitive). A blocked top-frame navigation to one of these offers
  handoff only when the tab's current originating page URL is a strict valid `http(s)` URL within 8192 bytes.
- **Denied schemes:** `javascript`, `file`, `data`, `chrome`, `chrome-extension`, `vbscript`, `about`, `blob`, and
  every unknown scheme fail closed: `handoff_eligible: false`, no `handoff_reason`, no `handoff_url`.
- **Known `http(s)` redirector hosts:** `applink.larkoffice.com`, `applink.larksuite.com` and `applink.feishu.cn`
  emit non-blocking `handoff_reason: "app_link"`; `login.microsoftonline.com`, `login.microsoft.com`, `login.live.com`, `okta.com`
  and `oktapreview.com` emit `handoff_reason: "sso_device_binding"`. Matching is exact domain or subdomain at a dot
  boundary, case-insensitive, and never a substring match. Normal `http(s)` rendering is never blocked.
- **Hard invariant:** `open-url` and every `handoff_url` stay strictly `http(s)`. A custom scheme is never placed in
  `handoff_url` and never sent to `open-url`. Audit and logs keep host-only detail.

## Structure

`cases.json` is `{ "version": 1, "cases": [...] }`. Each case has `name`, `description`, `source`, `input` and
`expected`.

- `input.kind: "blocked"` carries `url` (the blocked top-frame navigation), `origin` (the tab's current page URL, may
  be empty) and `allow_private`. Expected fields: `include_eligible`, `handoff_eligible`, `handoff_reason`,
  `handoff_url` (empty string means omitted).
- `input.kind: "page"` carries `url` and `allow_private`. Expected fields: `handoff_eligible`, `handoff_reason`,
  `handoff_url`, `handoff_host` (empty strings mean absent).

Expected values are authored policy, never generated from either implementation under test. Verify with:

```sh
cd server && go test ./internal/node/preview/local -run TestHandoff
cd web && npx vitest run src/lib/preview-handoff.test.ts
```
