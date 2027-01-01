package browsercookieswire

// CDPOriginClearStorageTypes is the Storage.clearDataForOrigin storageTypes value used for remote-profile per-site
// revocation of origin-scoped storage. Cookies are deliberately excluded: Chromium's origin cookie clearing can
// remove parent-domain cookies (for example .example.com visible to app.example.com) during a subdomain clear. Cookie
// deletion is owned by the scope-precise Network.deleteCookies pass (or Storage.clearCookies for all=true).
const CDPOriginClearStorageTypes = "local_storage,indexeddb,service_workers,cache_storage"

// StorageStateOrigin is one Playwright-compatible origin entry of a storage state payload.
type StorageStateOrigin struct {
	Origin       string             `json:"origin"`
	LocalStorage []StorageStateItem `json:"localStorage"`
}

// StorageStateItem is one localStorage key and value of a storage state origin.
type StorageStateItem struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
