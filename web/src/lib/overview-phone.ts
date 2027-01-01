// Whether the user's phones draw Overview as arranged on the web (navigation's `overview_phone`, docs/protocol/protocol.md
// "Navigation"). Settings › Appearance shows and changes it. A default manager from before the field answers no `overview`
// with the list of cards: there is then no switch.
import { useCallback, useEffect, useState } from "react";
import { api, CLIENT_PLATFORM } from "./api";
import { extRoot } from "./extension-api";
import { fromDefaultManager } from "./manager-choice";
import { onHubEvent } from "./store";

/** `on`: null until known, and where the manager can't keep it. `set` rejects when the change was not saved. */
export function useOverviewPhone(): { on: boolean | null; set: (on: boolean) => Promise<void> } {
  const [on, setOn] = useState<boolean | null>(null);
  useEffect(() => {
    let live = true;
    let pushed = false;
    const q = new URLSearchParams({ placement: "overview_card", overview: "1", platform: CLIENT_PLATFORM });
    api<{ overview?: { phone?: unknown } }>(`${extRoot()}/-/ui?${q}`).then(
      (r) => live && !pushed && typeof r.overview?.phone === "boolean" && setOn(r.overview.phone),
      () => {}, // not known: no switch
    );
    const off = onHubEvent("navigation", (msg) => {
      if (typeof msg.overview_phone !== "boolean" || !fromDefaultManager(msg)) return;
      pushed = true;
      setOn(msg.overview_phone);
    });
    return () => {
      live = false;
      off();
    };
  }, []);
  const set = useCallback(async (next: boolean) => {
    setOn(next);
    try {
      await api("/navigation", { method: "PUT", json: { overview_phone: next } });
    } catch (e) {
      setOn(!next);
      throw e;
    }
  }, []);
  return { on, set };
}
