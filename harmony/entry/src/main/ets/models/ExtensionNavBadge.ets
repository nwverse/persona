import type { NavBadgeChoice, NavBadgePreference, NavBadgeTaken } from '../core/ExtensionNavBadge';

/** Traced, so that an extension's rows in navigation and the switch in its settings change together. */
@ObservedV2
export class TracedNavBadgePreference implements NavBadgePreference {
  @Trace saidOff: boolean = false;
  saidAt: number = 0;
  @Trace choice: NavBadgeChoice | undefined = undefined;
  @Trace taken: NavBadgeTaken | undefined = undefined;
}

const preferences: Map<string, TracedNavBadgePreference> = new Map<string, TracedNavBadgePreference>();

/** The one preference of an extension on the hub and assistant that `scope` (the client's) names, for every window. */
export function sharedNavBadge(scope: string, extensionId: string): TracedNavBadgePreference {
  const key = JSON.stringify([scope, extensionId]);
  let preference = preferences.get(key);
  if (!preference) {
    preference = new TracedNavBadgePreference();
    preferences.set(key, preference);
  }
  return preference;
}
