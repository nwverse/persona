package browsercookieswire

// CDPOriginClearStorageTypes is the Storage.clearDataForOrigin storageTypes value used for remote-profile
// per-site revocation: every storage area a signed-in site can keep beside its cookies.
const CDPOriginClearStorageTypes = "cookies,local_storage,indexeddb,service_workers,cache_storage"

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
