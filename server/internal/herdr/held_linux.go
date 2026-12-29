package herdr

import (
	"context"
	"os"
	"strings"
)

// HeldSockets are the paths of the unix sockets that programs of this computer listen on, as the system tells, not
// herdr. It names a server herdr calls "not running" although it runs: one whose socket file is gone, or (on macOS)
// one that hangs and whose queue of connections is full. A server that ended holds none, even when its file is left.
func HeldSockets(context.Context) ([]string, error) {
	table, err := os.ReadFile("/proc/net/unix")
	if err != nil {
		return nil, err
	}
	return listeningIn(string(table)), nil
}

// listeningIn reads /proc/net/unix: "Num RefCount Protocol Flags Type St Inode Path"; flag 0x10000 is a listener.
func listeningIn(table string) []string {
	var out []string
	for line := range strings.Lines(table) {
		f := strings.Fields(line)
		if i := strings.IndexByte(line, '/'); i > 0 && len(f) >= 8 && f[3] == "00010000" {
			out = append(out, strings.TrimSuffix(line[i:], "\n"))
		}
	}
	return out
}
