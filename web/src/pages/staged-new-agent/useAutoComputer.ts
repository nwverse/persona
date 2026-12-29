// The computer "Auto" stands for on the New Agent page: the hub's best one for the engine this start runs
// (POST /assistant/placement/recommend, the rule automatic dispatch uses). Asked without the engine, the hub judges by the
// background tasks' own and can name a computer this start can't run on.
import { useMemo, useRef } from "react";
import type { PlacementRecommendation, PlacementRecommendResponse } from "../../lib/machine-resources";
import { usePlacementRecommend, type PlacementLoadState } from "../../lib/placement-recommend";

export interface AutoComputer {
  /** The question being asked now: an earlier answer says nothing about why a computer can't run this start. */
  state: PlacementLoadState<PlacementRecommendResponse>;
  /** The last answer's while the next is read, so Auto and its name don't come and go. */
  recommendations: PlacementRecommendation[] | undefined;
  /** The launcher that answer is about. */
  answeredFor: string;
  /** The hub's best computer, "" for none. */
  best: string;
  /** The one Auto runs on: `stayOn` while it is online, else the best. */
  target: string;
}

/** Whether a computer was ruled out because the launcher asked about was not found there. */
export const lacksLauncher = (rec: PlacementRecommendation | undefined) => Boolean(rec?.exclusions?.some((x) => x.key === "launcher_missing"));

/** The same without what it says of the launcher that was asked about, for a start that runs another: what is left is the
 *  computer's own, such as too little memory. */
export function aboutComputer(rec: PlacementRecommendation): PlacementRecommendation {
  const exclusions = rec.exclusions?.filter((x) => !x.key.startsWith("launcher_"));
  if (!exclusions || exclusions.length === rec.exclusions!.length) return rec;
  return { ...rec, exclusions, eligible: exclusions.length === 0, summary: "" };
}

/** Whether none of the online computers, at least `least` of them, has the launcher that was asked about. */
export function foundNowhere(recs: readonly PlacementRecommendation[] | undefined, least = 1): boolean {
  const online = (recs ?? []).filter((r) => !r.exclusions?.some((x) => x.key === "offline"));
  return online.length >= least && online.every(lacksLauncher);
}

export function useAutoComputer({ enabled, launcher, headers, scope, online, stayOn }: {
  enabled: boolean;
  /** The launcher this start runs; "" when it is not known by name, undefined until that is read (nothing is asked). */
  launcher: string | undefined;
  headers?: Record<string, string>;
  /** Whose computers these are (the account and the manager): an answer for another scope is never shown. */
  scope: string;
  online: readonly { id: string }[];
  /** The computer a model or folder was picked on by hand, or that a start was sent to. Leaving it would clear that, so
   *  Auto does not, however late the hub answers and whatever it says of that computer since. */
  stayOn: string;
}): AutoComputer {
  const request = useMemo(() => (launcher === undefined ? null : { launcher }), [launcher]);
  const read = usePlacementRecommend(request, { enabled, headers });
  const last = useRef<{ scope: string; launcher: string; data: PlacementRecommendResponse } | null>(null);
  if (read.data) last.current = { scope, launcher: launcher ?? "", data: read.data };
  else if (!enabled || read.status !== "loading" || last.current?.scope !== scope) last.current = null;
  const data = last.current?.data;
  const recommendations = data?.recommendations;
  const known = (id: string | undefined) => (id && online.some((m) => m.id === id) ? id : "");
  const best = known(data?.auto_machine_id);
  return { state: read, recommendations, answeredFor: last.current?.launcher ?? "", best, target: known(stayOn) || best };
}
