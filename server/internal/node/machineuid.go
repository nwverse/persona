package node

import machinelocal "github.com/nwverse/persona/server/internal/node/machineops/local"

// LoadMachineUID reads the computer id, creating it on first use or when the stored value is invalid.
// The implementation lives in machineops/local; this delegate stays for the connection kernel (node.go).
func LoadMachineUID(dir string) (string, error) { return machinelocal.LoadMachineUID(dir) }
