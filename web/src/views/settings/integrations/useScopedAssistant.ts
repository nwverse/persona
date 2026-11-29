import { useMemo, useSyncExternalStore } from "react";
import { credentialOwner, subscribeCredentialOwner } from "../../../lib/api";
import { useShownManager } from "../../../lib/manager-choice";
import { useRoster } from "../../../lib/managers";
import { bindScopedAssistant, currentAssistant, ownedAssistant, type AssistantScope } from "../../../lib/scoped-assistant-api";

export function useScopedAssistant(scope: AssistantScope, kind: string, id: string) {
  const credential = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const shown = useShownManager();
  const explicit = scope.kind === "owned" ? scope.managerId : undefined;
  const managerId = explicit ?? shown;
  const roster = useRoster();
  const client = useMemo(() => bindScopedAssistant(explicit === undefined ? currentAssistant : ownedAssistant(explicit), { kind, id }),
    [credential, explicit, managerId, kind, id]);
  const record = roster?.managers.find((m) => m.id === managerId);
  const routing = JSON.stringify([roster !== null, record?.online, record?.installing]);
  return { client, routing, roster };
}
