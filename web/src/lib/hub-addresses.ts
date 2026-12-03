/** A candidate advertised by the hub's hello or GET /endpoints. */
export interface HubEndpoint {
  url?: string;
  kind?: string;
  scheme?: string;
}

export interface HubAddresses {
  public_url?: unknown;
  endpoints?: unknown;
}

/** The configured web address first, then HTTPS hostnames, then the hub's remaining HTTPS listeners. */
export function advertisedHTTPSAddresses(hello: HubAddresses): URL[] {
  const parse = (raw: unknown): URL | null => {
    if (typeof raw !== "string" || !raw.trim()) return null;
    try {
      const u = new URL(raw.trim());
      return u.protocol === "https:" && u.hostname && !u.username && !u.password ? u : null;
    } catch {
      return null;
    }
  };
  const endpoints = (Array.isArray(hello.endpoints) ? hello.endpoints : []) as HubEndpoint[];
  const named = endpoints.filter((e) => e?.kind === "name").map((e) => parse(e.url));
  const others = endpoints.filter((e) => e && e.kind !== "name").map((e) => parse(e.url));
  return [parse(hello.public_url), ...named, ...others].filter((u): u is URL => u !== null);
}
