import { api, enc, credentialOwner } from "./api";
import { MANAGER_HEADER } from "./manager-choice";

/** The server coalesces both surfaces and all clients for 30 seconds. No user task is started. */
export async function queryAGYQuota(machine?: string, launcher?: string, manager?: string): Promise<void> {
  const owner = credentialOwner();
  const q = [...(machine ? [`machine=${enc(machine)}`] : []), ...(launcher ? [`launcher=${enc(launcher)}`] : [])].join("&");
  await api(`/launchers/health/quota/check?${q}`, { method: "POST", timeout: 180_000, headers: manager ? { [MANAGER_HEADER]: manager } : undefined });
  if (credentialOwner() !== owner) throw new DOMException("Superseded", "AbortError");
  // The caller refreshes its shared readings/details after this explicit native query.
}
