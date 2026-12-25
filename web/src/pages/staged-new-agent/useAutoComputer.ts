// The computer "Auto" stands for on the New Agent page: the hub's best one for the engine this start runs
// (POST /assistant/placement/recommend, the rule automatic dispatch uses). Asked without the engine, the hub judges by the
// background tasks' own and can name a computer this start can't run on.
import { useMemo, useRef } from "react";
import type { PlacementRecommendation, PlacementRecommendResponse } from "../../lib/machine-resources";
import { usePlacementRecommend, type PlacementLoadState } from "../../lib/placement-recommend";

export interface AutoComputer {
  /** The answer to show: the last one while the next is read, so nothing on the page comes and goes. */
  state: PlacementLoadState<PlacementRecommendResponse>;
  recommendations: PlacementRecommendation[] | undefined;
  /** The hub's best computer, "" for none. */
  best: string;
  /** The one Auto runs on: `stayOn` while it can run the engine, else the best. */
  target: string;
}

export function useAutoComputer({ enabled, launcher, headers, scope, online, stayOn }: {
  enabled: boolean;
  /** The launcher this start runs; "" when it is not known by name, undefined until that is read (nothing is asked). */
  launcher: string | undefined;
  headers?: Record<string, string>;
  /** Whose computers these are (the account and the manager): an answer for another scope is never shown. */
  scope: string;
  online: readonly { id: string }[];
  /** The computer whose model was picked by hand: a less busy one elsewhere is no reason to leave it. */
  stayOn: string;
}): AutoComputer {
  const request = useMemo(() => (launcher === undefined ? null : { launcher }), [launcher]);
  const read = usePlacementRecommend(request, { enabled, headers });
  const last = useRef<{ scope: string; data: PlacementRecommendResponse } | null>(null);
  if (read.data) last.current = { scope, data: read.data };
  else if (!enabled || read.status !== "loading" || last.current?.scope !== scope) last.current = null;
  const held = last.current?.data;
  const state = read.data || !held ? read : { ...read, status: "ready" as const, data: held };
  const recommendations = state.data?.recommendations;
  const known = (id: string | undefined) => (id && online.some((m) => m.id === id) ? id : "");
  const best = known(state.data?.auto_machine_id);
  const stays = Boolean(stayOn && recommendations?.some((r) => r.machine_id === stayOn && r.eligible));
  return { state, recommendations, best, target: (stays && known(stayOn)) || best };
}
