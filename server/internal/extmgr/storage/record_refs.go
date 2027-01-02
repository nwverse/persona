package storage

import (
	"crypto/sha256"
	"encoding/hex"
)

// RecordInitializationRefs returns manager-generated stable data pseudonyms. The storage key is deliberately not an
// installation timestamp: explicit restore rebinds the same stable space, so plugin business keys remain readable.
// These values are not the current installation generation (db.ExtensionInstallationScope / quickInstallation), the
// phone-visible deviceRelayInstallationID, or the process run checked by the RecordStore; each has its own lifetime.
func RecordInitializationRefs(managerID, storageKey string) (ownerRef, installationRef string) {
	if managerID == "" {
		managerID = "local"
	}
	owner := sha256.Sum256([]byte("persona-records-owner/v1\x00" + managerID))
	ownerRef = hex.EncodeToString(owner[:])
	installation := sha256.Sum256([]byte("persona-records-installation/v1\x00" + ownerRef + "\x00" + storageKey))
	return ownerRef, hex.EncodeToString(installation[:])
}
