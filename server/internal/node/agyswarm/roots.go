package agyswarm

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// CleanDataDir returns a cleaned absolute directory path, or "" if invalid.
func CleanDataDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return ""
	}
	return dir
}

// DataDirFromEnvMap resolves ANTIGRAVITY_CLI_CONFIG_DIR or HOME/.gemini/antigravity-cli from an env map.
func DataDirFromEnvMap(env map[string]string) string {
	if len(env) == 0 {
		return ""
	}
	if d := CleanDataDir(env["ANTIGRAVITY_CLI_CONFIG_DIR"]); d != "" {
		return d
	}
	if h := CleanDataDir(env["HOME"]); h != "" {
		return filepath.Join(h, ".gemini", "antigravity-cli")
	}
	return ""
}

// DataDirFromEnvSlice resolves ANTIGRAVITY_CLI_CONFIG_DIR or HOME/.gemini/antigravity-cli from KEY=VALUE entries.
func DataDirFromEnvSlice(env []string) string {
	var cfgDir, home string
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "ANTIGRAVITY_CLI_CONFIG_DIR":
			cfgDir = v
		case "HOME":
			home = v
		}
	}
	if d := CleanDataDir(cfgDir); d != "" {
		return d
	}
	if h := CleanDataDir(home); h != "" {
		return filepath.Join(h, ".gemini", "antigravity-cli")
	}
	return ""
}

// HasBrainDir reports whether root has a real brain subdirectory.
func HasBrainDir(root string) bool {
	if root == "" {
		return false
	}
	st, err := os.Stat(filepath.Join(root, "brain"))
	return err == nil && st.IsDir()
}

// HasConversation reports whether root/brain/conversation exists as a real directory (not a symlink).
func HasConversation(root, conversation string) bool {
	if root == "" || !ValidConversationID(conversation) {
		return false
	}
	st, err := os.Lstat(filepath.Join(root, "brain", conversation))
	return err == nil && st.IsDir()
}

// OpenBrainDir opens root/brain/conversation safely as an os.Root, rejecting symlinks and non-directories.
func OpenBrainDir(rootDir, conversation string) (*os.Root, error) {
	if !ValidConversationID(conversation) || rootDir == "" {
		return nil, os.ErrNotExist
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	rel := filepath.Join("brain", conversation)
	entry, err := root.Lstat(rel)
	if err != nil || !entry.IsDir() || entry.Mode()&os.ModeSymlink != 0 {
		return nil, os.ErrNotExist
	}
	brain, err := root.OpenRoot(rel)
	if err != nil {
		return nil, err
	}
	opened, err := brain.Stat(".")
	if err != nil || !os.SameFile(entry, opened) {
		_ = brain.Close()
		return nil, os.ErrNotExist
	}
	return brain, nil
}

// CandidateDataRoots deduplicates and cleans candidate Antigravity data roots excluding def.
func CandidateDataRoots(def string, dirs []string) []string {
	def = filepath.Clean(def)
	var out []string
	for _, d := range dirs {
		d = CleanDataDir(d)
		if d != "" && d != def && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// PrefixForRoot resolves the session ID prefix (e.g. "agy2-") belonging to rootDir across active runtimes.
func PrefixForRoot(def, rootDir, defaultRuntimeID string, visitRuntimes func(yield func(runtimeID, dataDir, firstSessionID string) bool), sameDir func(a, b string) bool) string {
	rootDir = CleanDataDir(rootDir)
	if rootDir == "" || visitRuntimes == nil {
		return ""
	}
	if sameDir == nil {
		sameDir = func(a, b string) bool { return a == b }
	}
	def = filepath.Clean(def)
	var prefix string
	visitRuntimes(func(runtimeID, dataDir, firstSessionID string) bool {
		dir := CleanDataDir(dataDir)
		matched := (dir != "" && sameDir(dir, rootDir)) || (dir == "" && runtimeID == defaultRuntimeID && sameDir(def, rootDir))
		if !matched {
			return true
		}
		if _, pfx, ok := ExtractConversationID(firstSessionID, runtimeID); ok {
			prefix = pfx
			return false
		}
		if runtimeID != "" {
			prefix = runtimeID + "-"
			return false
		}
		return true
	})
	return prefix
}

// ValidTranscriptPath reports whether path is empty or lies under def or any discovered extra root.
// extra returns a locked snapshot of the currently known extra roots.
func ValidTranscriptPath(def, path string, extra func() []string, scan func(), pathUnder func(root, p string) bool) bool {
	if path == "" {
		return true
	}
	if pathUnder == nil {
		return false
	}
	if pathUnder(def, path) {
		return true
	}
	if extra == nil {
		return false
	}
	known := extra()
	for _, root := range known {
		if pathUnder(root, path) {
			return true
		}
	}
	if scan != nil {
		scan()
	}
	current := extra()
	var added []string
	if len(current) > len(known) {
		added = current[len(known):]
	}
	for _, root := range added {
		if pathUnder(root, path) {
			return true
		}
	}
	return false
}

// WalkProcRoots performs a bounded BFS over a process tree collecting unique Antigravity data roots.
func WalkProcRoots(ctx context.Context, roots []int, children map[int][]int, maxProcs int, rootOfPID func(int) string) []string {
	if rootOfPID == nil {
		return nil
	}
	seen := map[int]bool{}
	queue := slices.Clone(roots)
	var out []string
	for len(queue) > 0 && len(seen) < maxProcs && ctx.Err() == nil {
		pid := queue[0]
		queue = queue[1:]
		if seen[pid] || pid <= 0 {
			continue
		}
		seen[pid] = true
		queue = append(queue, children[pid]...)
		if root := rootOfPID(pid); root != "" && !slices.Contains(out, root) {
			out = append(out, root)
		}
	}
	return out
}

// ParseRPCQuery validates raw JSON parameters for the session.swarm node RPC.
func ParseRPCQuery(raw json.RawMessage) (proto.SwarmQuery, error) {
	var p proto.SwarmRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return proto.SwarmQuery{}, errors.New("bad session.swarm params")
		}
	}
	if p.SinceSeq < 0 || (p.Limit != nil && *p.Limit < 0) {
		return proto.SwarmQuery{}, errors.New("bad session.swarm params")
	}
	return p.SwarmQuery, nil
}

// ResolveWorkerSession maps a Swarm member conversation UUID to its routable session ID if available.
func ResolveWorkerSession(conversation, sessionID, prefix, rootDir, workerConv string, hasSession func(string) bool) string {
	if workerConv == conversation {
		return sessionID
	}
	if prefix == "" || !IsUUID(workerConv) {
		return ""
	}
	candidate := prefix + workerConv
	if (hasSession != nil && hasSession(candidate)) || HasConversation(rootDir, workerConv) {
		return candidate
	}
	return ""
}
