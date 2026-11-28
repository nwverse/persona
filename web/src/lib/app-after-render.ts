import { t } from "../i18n";
import { toast } from "../ui/atoms";
import { startLanguageSync } from "./language-sync";
import { startNewVersion } from "./new-version";
import { getState, subscribe } from "./store";

// An open page switches to a new build or another tab's language when idle, or offers to reload.
startNewVersion((reloadNow) => toast(t("app.new_version"), "info", { label: t("app.new_version_reload"), run: reloadNow, sticky: true }));
startLanguageSync();

// The first uncertain send starts recovery for this tab and loads its event listeners on demand.
let seenOutbox: ReturnType<typeof getState>["outbox"] | undefined;
const watchForUncertainSend = () => {
  const { outbox } = getState();
  if (outbox === seenOutbox) return;
  seenOutbox = outbox;
  if (!Object.values(outbox).some((entries) => entries.some((entry) => entry.inDoubt))) return;
  stopWatching();
  void import("./outbox-recovery").then(({ startOutboxRechecks }) => startOutboxRechecks());
};
const stopWatching = subscribe(watchForUncertainSend);
watchForUncertainSend();
