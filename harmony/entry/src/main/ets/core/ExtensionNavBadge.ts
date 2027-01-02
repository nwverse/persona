/**
 * Which extension badges count in navigation (#53043).
 *
 * The owner can turn one extension's badge off. Its pages stay listed and their badges keep updating; navigation alone
 * leaves them out. The hub says so in its list of pages, in the extension's details and in every badge event. What the
 * owner just tapped is drawn over that, since the reply to a save can be older than an event that is already here.
 */

/** The badge navigation may show for a page: none while the owner has its extension's badge off. */
export function navigationBadge(badge: string, off: boolean): string {
  return off ? '' : badge;
}

/** What a screen reader says for a page in navigation; never a badge that its row leaves out. */
export function navigationLabel(title: string, badge: string): string {
  return title + (badge ? ', ' + badge : '');
}

/** One tap on the switch. Its id keeps a save that ends late from ending a later tap's. */
export interface NavBadgeChoice {
  id: number;
  off: boolean;
}

/** A tap the hub took. */
export interface NavBadgeTaken extends NavBadgeChoice {
  takenAt: number;
  /** The list is being read for it: an event meanwhile may still be from before the save. */
  reading: boolean;
}

/** One extension's preference on one hub and assistant, as this device knows it. */
export interface NavBadgePreference {
  /** The hub's last word, from a read or an event, never from the reply to a save. */
  saidOff: boolean;
  /** The moment that word holds for. */
  saidAt: number;
  /** The tap that is being saved. */
  choice: NavBadgeChoice | undefined;
  /** The last tap the hub took, until a read or an event settles it. It shows again when a later one fails. */
  taken: NavBadgeTaken | undefined;
}

let clock: number = 0;

/** The moment a read begins, to hand to `readNavBadge` with its answer. */
export function navBadgeNow(): number { return ++clock; }

/** What navigation and the switch show. */
export function navBadgeOff(preference: NavBadgePreference): boolean {
  const choice = preference.choice || preference.taken;
  return choice ? choice.off : preference.saidOff;
}

export function navBadgeSaving(preference: NavBadgePreference): boolean {
  return !!preference.choice;
}

/** The hub answered a read that began at `began`. What came since then is newer; a tap it took before then is settled. */
export function readNavBadge(preference: NavBadgePreference, off: boolean, began: number): void {
  if (began > preference.saidAt) { preference.saidOff = off; preference.saidAt = began; }
  if (preference.taken && began > preference.taken.takenAt) preference.taken = undefined;
}

/** The hub said it in an event. */
export function hearNavBadge(preference: NavBadgePreference, off: boolean): void {
  preference.saidOff = off; preference.saidAt = navBadgeNow();
  if (preference.taken && !preference.taken.reading) preference.taken = undefined;
}

/** Shows the tap from now on. 0 while an earlier one is still being saved: one extension's saves go one at a time. */
export function chooseNavBadge(preference: NavBadgePreference, off: boolean): number {
  if (navBadgeSaving(preference)) return 0;
  const id = navBadgeNow();
  preference.choice = { id: id, off: off };
  return id;
}

/** The hub took the tap. It still shows while the list is read again; that read decides. */
export function takeNavBadge(preference: NavBadgePreference, id: number): void {
  const choice = preference.choice;
  if (!choice || choice.id !== id) return;
  preference.taken = { id: id, off: choice.off, takenAt: navBadgeNow(), reading: true };
  preference.choice = undefined;
}

/** That read is over. When it did not say (it failed), the tap still shows until the next read or event that does. */
export function endNavBadgeRead(preference: NavBadgePreference, id: number): void {
  const taken = preference.taken;
  if (taken && taken.id === id) preference.taken = { id: id, off: taken.off, takenAt: taken.takenAt, reading: false };
}

/** The hub did not take the tap: what it took or said last shows again, with every event that came meanwhile. */
export function dropNavBadge(preference: NavBadgePreference, id: number): void {
  if (preference.choice && preference.choice.id === id) preference.choice = undefined;
}
