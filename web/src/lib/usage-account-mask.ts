// Device-local account-email masking state and pure email-redaction helpers for all subscription quota views
// (UsagePopover, UsagePanel, UsageBars, ComposerQuotaRing, ResourcesSummary, UltracodeControls).
// Modeled after sidebar-usage.ts: stored only in localStorage and broadcast via StorageEvent so every view
// and tab updates immediately, independent of whether the header button placement is currently shown.
import { useSyncExternalStore } from "react";
import { t as tr } from "../i18n";

export const USAGE_HIDE_ACCOUNTS_KEY = "persona.usage-hide-accounts";

const EMAIL_RE = /[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+/g;

export type UsageAccountMaskPart =
  | { kind: "text"; text: string }
  | { kind: "masked"; prefix: string };

function subscribe(listener: () => void) {
  addEventListener("storage", listener);
  return () => removeEventListener("storage", listener);
}

/** Whether account emails in subscription quota displays are currently masked on this device (default: false). */
export function usageAccountsHidden(): boolean {
  try {
    return localStorage.getItem(USAGE_HIDE_ACCOUNTS_KEY) === "1";
  } catch {
    return false;
  }
}

/** React hook that subscribes to local account-masking changes across views and tabs. */
export function useUsageAccountsHidden(): boolean {
  return useSyncExternalStore(subscribe, usageAccountsHidden, () => false);
}

/** Persists the device-local account-masking preference and notifies other views in this window. */
export function setUsageAccountsHidden(hidden: boolean): void {
  try {
    if (hidden) localStorage.setItem(USAGE_HIDE_ACCOUNTS_KEY, "1");
    else localStorage.removeItem(USAGE_HIDE_ACCOUNTS_KEY);
  } catch {
    // storage unavailable: default (false) stays
  }
  dispatchEvent(new StorageEvent("storage", { key: USAGE_HIDE_ACCOUNTS_KEY }));
}

/** Splits `text` into plain text and masked-email segments when `hidden` is true.
 *  Each email keeps at most the first 2 characters before `@`; the remainder (including `@` and domain)
 *  is replaced by a fixed-length mosaic so neither email length nor domain leaks into the DOM.
 *  Non-email labels (aliases, plan names, sources, computer names) pass through untouched. */
export function usageAccountMaskParts(text: string, hidden: boolean): UsageAccountMaskPart[] {
  if (!hidden || !text || !text.includes("@")) return [{ kind: "text", text }];
  const parts: UsageAccountMaskPart[] = [];
  EMAIL_RE.lastIndex = 0;
  let last = 0;
  let match: RegExpExecArray | null;
  while ((match = EMAIL_RE.exec(text)) !== null) {
    if (match.index > last) parts.push({ kind: "text", text: text.slice(last, match.index) });
    const email = match[0];
    const at = email.indexOf("@");
    const prefix = Array.from(email.slice(0, at)).slice(0, 2).join("");
    parts.push({ kind: "masked", prefix });
    last = match.index + email.length;
  }
  if (last === 0) return [{ kind: "text", text }];
  if (last < text.length) parts.push({ kind: "text", text: text.slice(last) });
  return parts;
}

/** Replaces any email address inside `text` with a readable localized label (e.g. "Account hidden")
 *  for `title`, `aria-label`, tooltips, and spoken quota strings when `hidden` is true. */
export function maskUsageAccountText(text: string, hidden: boolean, hiddenLabel?: string): string {
  if (!hidden || !text || !text.includes("@")) return text;
  const parts = usageAccountMaskParts(text, true);
  if (parts.length === 1 && parts[0].kind === "text") return text;
  const label = hiddenLabel ?? tr("usage.account_hidden");
  return parts.map((p) => (p.kind === "text" ? p.text : label)).join("");
}

/** Short non-leaking prefix (at most 2 chars before `@`) for compact collision tags when `hidden` is true. */
export function usageAccountShortPrefix(text: string): string {
  const parts = usageAccountMaskParts(text, true);
  const masked = parts.find((p): p is { kind: "masked"; prefix: string } => p.kind === "masked");
  return masked ? masked.prefix : text;
}
