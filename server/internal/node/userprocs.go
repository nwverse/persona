package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

// User process argv/environ scanning and snapshot caching live in
// agentexec/termhost/hostproc. These minimal one-line adapters remain for
// out-of-slice root callers and the untouched darwin re-exec test.

func userProcessArgv(fresh bool) (procs map[int][]string, complete, ok bool) {
	return hostproc.UserProcessArgv(fresh)
}

func readProcArgvChecked(root string, uid uint32) (map[int][]string, bool) {
	return hostproc.ReadProcArgvChecked(root, uid)
}

func readProcEnviron(pid int) (string, error) {
	return hostproc.ReadProcEnviron(pid)
}
