/** Resolve an authenticated roster before opening any manager-owned state. */
export function resolveManagerScope(requested: string, defaultId: string, managerIds: readonly string[]): string {
  if (!defaultId) throw new Error('invalid_manager_roster');
  // A fresh or external-assistant Hub can legitimately return managers: [] while advertising its default id.
  if (managerIds.length === 0) return defaultId;
  if (!managerIds.includes(defaultId)) throw new Error('invalid_manager_roster');
  return requested && managerIds.includes(requested) ? requested : defaultId;
}
