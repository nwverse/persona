// Settings › Notifications › Extension alerts (#13402): one owner-wide switch per alert category an installed
// extension declares with `contributes.notification_categories[]`. The section is a thin view over the server list
// (lib/extension-alerts.ts, generated wire types): it appears only when the hub announces `extension_notify_categories`
// and the list is non-empty, so an older hub or a manager without the route shows nothing. Each switch is the existing
// contribution mute (`PUT .../contributions/notification_categories/<id>`), which holds for every device; the change
// shows at once and goes back with a message if the hub refuses. A category the server marks `can_disable: false`
// (for example a read-only hub.json extension) and a read-only view session cannot flip a switch, the same editability
// rule the extension page's contribution switches use.
//
// Credential isolation: the list and every toggle belong to the credential generation that loaded them (the login
// token / pairing epoch, including another tab replacing the token). The loaded snapshot carries the owner generation
// AND the exact token read at load. On a generation change the loaded rows are hidden in the same render, the previous
// list read is aborted and its late answer fenced out, pending switch state is cleared, and the list is read again under
// the new credential. A toggle first re-verifies the generation and token SYNCHRONOUSLY before the optimistic mutation
// or the request, so a token written to localStorage by another tab but whose `storage` event is still queued retires the
// click with no PUT; a click that passes pins the token/generation onto the PUT via an explicit auth context. A write
// started under the old generation is fenced too: its late success or failure never optimistically mutates, reverts or
// toasts into the replacement login, so a retained old category can never be applied through the new credential. This is
// the same mounted-control rule NotificationConsumers follows (NotificationConsumers.credential.test.tsx,
// ExtensionAlertSettings.credential-race.test.tsx, notify-credential-order.test.ts "detects a credential replaced
// directly in storage before dispatch", docs/web/web.md "Notification settings").
import { useEffect, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { credentialOwner, errorText, getToken, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { getState, hubHas, useStore } from "../../lib/store";
import type { ExtensionAlertCategory } from "../../lib/extension-notifications-wire";
import { loadAlertCategories, setAlertCategory, EXTENSION_NOTIFY_CATEGORIES_FEATURE } from "../../lib/extension-alerts";
import type { ExtensionWriteAuth } from "../../lib/extensions";
import { toast } from "../../ui/atoms";
import { Group, Row, Switch } from "./SettingsParts";

function categoryKey(c: Pick<ExtensionAlertCategory, "extension" | "id">): string {
  return `${c.extension}/${c.id}`;
}

function sameCategory(a: ExtensionAlertCategory, b: Pick<ExtensionAlertCategory, "extension" | "id">): boolean {
  return a.extension === b.extension && a.id === b.id;
}

/**
 * The categories loaded for one credential generation. `gen` is the opaque `credentialOwner()` value and `token`
 * the exact bearer token read with the list; both are re-verified synchronously before a toggle dispatches and are
 * pinned onto the write request (#23142 round 4).
 */
type LoadedCategories = { gen: string; token: string; categories: ExtensionAlertCategory[] };

export function ExtensionAlertSettings() {
  // Subscribe so the section appears as soon as the hello's features arrive; the gate reads the same state the rest
  // of Settings uses (hubHas(getState().features, …)).
  const features = useStore((s) => s.features);
  const readOnlySession = useStore((s) => s.readOnlySession);
  const featureOn = hubHas(features, EXTENSION_NOTIFY_CATEGORIES_FEATURE);
  // The current credential generation; a token replacement (sign-in/out or another tab) changes this snapshot and
  // immediately hides rows loaded for an older generation (the derived `categories` below).
  const credential = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  const credentialRef = useRef(credential);
  credentialRef.current = credential;
  const [loaded, setLoaded] = useState<LoadedCategories | null>(null);
  const [pending, setPending] = useState<ReadonlySet<string>>(new Set());

  useEffect(() => {
    if (!featureOn) {
      setLoaded(null);
      setPending(new Set());
      return;
    }
    const gen = credential;
    // Capture the exact bearer token this generation loaded under, alongside the opaque generation, so a toggle can
    // prove the credential is still the same one before it mutates or dispatches and can pin it onto the PUT.
    const token = getToken();
    // Drop the previous generation's pending switches; the rows themselves are hidden by the generation compare
    // during render, and the old read is aborted by this cleanup.
    setPending(new Set());
    const controller = new AbortController();
    let alive = true;
    void loadAlertCategories(controller.signal).then((list) => {
      // Fence the answer: an aborted/superseded read (or a credential replacement) must not publish its categories.
      if (!alive || credentialRef.current !== gen) return;
      setLoaded({ gen, token, categories: list ?? [] });
    }).catch(() => {
      // loadAlertCategories maps every failure to null; keep the fence here for a rejected mock/transport.
    });
    return () => {
      alive = false;
      controller.abort();
    };
  }, [featureOn, credential]);

  // Only the list loaded for the CURRENT credential may render or be toggled; a replacement hides stale rows at once.
  const categories = loaded && loaded.gen === credential ? loaded.categories : null;

  if (!featureOn || !categories || categories.length === 0) return null;

  const deviceCanEdit = !readOnlySession && !getState().readOnlySession;

  const toggle = async (category: ExtensionAlertCategory, on: boolean) => {
    const snapshot = loaded;
    if (!snapshot) return;
    const key = categoryKey(category);
    // Synchronous credential verification BEFORE any optimistic mutation or dispatch. credentialOwner() re-reads the
    // token from storage and advances the owner generation when another tab replaced the credential directly (the
    // cross-tab `storage` event can still be queued), so a stale row whose credential is no longer current is retired
    // here: no optimistic flip and no PUT that could submit the old category through the replacement login's token.
    // This is the direct-storage detection notify.ts performs before every save.
    const currentOwner = credentialOwner();
    const currentToken = getToken();
    if (currentOwner !== snapshot.gen || currentToken !== snapshot.token) {
      return;
    }
    const gen = snapshot.gen;
    // Pin the verified credential onto the request: the PUT's Authorization header and the 401/redirect fencing use
    // this exact token and owner generation instead of re-reading the ambient credential when the fetch is built.
    const auth: ExtensionWriteAuth = {
      token: snapshot.token || undefined,
      tokenOwner: gen,
      isAuthContextCurrent: () => credentialOwner() === gen && getToken() === snapshot.token,
    };
    // Optimistic: the switch follows the click before the PUT answers (principle 7, fast feedback). The update is
    // gated to the generation that owns the rows this click came from.
    setLoaded((current) =>
      current && current.gen === gen
        ? { ...current, categories: current.categories.map((row) => (sameCategory(row, category) ? { ...row, enabled: on } : row)) }
        : current,
    );
    setPending((keys) => new Set(keys).add(key));
    try {
      await setAlertCategory(category, on, auth);
    } catch (e) {
      // A credential replacement retired this write: its late result belongs to the old login and must not touch the
      // new generation's rows, revert the optimistic value or show a toast.
      if (credentialRef.current !== gen) return;
      if (isAbort(e)) return;
      setLoaded((current) =>
        current && current.gen === gen
          ? { ...current, categories: current.categories.map((row) => (sameCategory(row, category) ? { ...row, enabled: !on } : row)) }
          : current,
      );
      toast(t("settings-notifications.extension_alerts_failed", { error: errorText(e) }), "error");
    } finally {
      if (credentialRef.current === gen) {
        setPending((keys) => {
          const next = new Set(keys);
          next.delete(key);
          return next;
        });
      }
    }
  };

  const title = t("settings-notifications.extension_alerts_title");
  return (
    <Group anchor="extension-alerts" title={title} footer={t("settings-notifications.extension_alerts_footer")}>
      {categories.map((category) => {
        const key = categoryKey(category);
        const disabled = !category.can_disable || !deviceCanEdit || pending.has(key);
        return (
          <Row key={key} label={category.title} hint={category.extension_name}>
            <Switch
              label={category.title}
              on={category.enabled}
              disabled={disabled}
              onChange={(on) => void toggle(category, on)}
            />
          </Row>
        );
      })}
    </Group>
  );
}
