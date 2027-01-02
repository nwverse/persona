// Zero-plaintext display rules. Errors are reduced to a stable kind and a localization key: raw server
// text, cookie values, localStorage values and auth tokens never reach a banner, the DOM or a log.

export const REDACTED = "[redacted]";

export const ERROR_KEYS = Object.freeze({
  auth: "errorAuth",
  forbidden: "errorForbidden",
  capability_missing: "errorCapabilityMissing",
  cookies_capability_missing: "errorRemoteCookiesUnsupported",
  offline: "errorOffline",
  quota: "errorQuota",
  quota_body: "errorQuota",
  quota_origins: "errorQuota",
  quota_cookies: "errorQuota",
  quota_cookie_value: "errorQuota",
  quota_local_storage_keys: "errorQuota",
  quota_local_storage_bytes: "errorQuota",
  invalid_site: "errorInvalidSite",
  https_required: "errorHttpsRequired",
  unsupported_scheme: "errorUnsupportedScheme",
  ip_not_allowed: "errorIpNotAllowed",
  public_suffix: "errorPublicSuffix",
  invalid_host: "errorInvalidHost",
  invalid_profile: "errorInvalidProfile",
  invalid_request: "errorInvalidRequest",
  no_data: "errorNoData",
  not_found: "errorNotFound",
  permission_denied: "errorPermissionDenied",
  permission_missing: "errorPermissionDenied",
  hub_permission_denied: "errorHubPermissionDenied",
  cookies_unavailable: "errorCookiesUnavailable",
  local_storage_unavailable: "errorLocalStorageUnavailable",
  origin_mismatch: "errorOriginMismatch",
  conflict: "errorConflict",
  hub_too_old: "errorHubTooOld",
  network: "errorNetwork",
  unexpected: "errorUnexpected",
  selection_required: "errorSelectionRequired",
});

export function redactSecrets(text, secrets = []) {
  let out = String(text ?? "");
  const values = (Array.isArray(secrets) ? secrets : [])
    .filter((secret) => typeof secret === "string" && secret.length > 0)
    .sort((a, b) => b.length - a.length);
  for (const secret of values) {
    out = out.split(secret).join(REDACTED);
  }
  return out;
}

export function errorKey(error) {
  const kind = typeof error === "string" ? error : error?.kind;
  return ERROR_KEYS[kind] || ERROR_KEYS.unexpected;
}

// errorPresentation returns only a localization key. It intentionally has no detail field so a server
// message or thrown value can never be echoed into the popup.
export function errorPresentation(error) {
  return { key: errorKey(error) };
}
