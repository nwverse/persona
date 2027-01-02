package agy

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Multi-account Antigravity data-directory discovery bounds (#17097).
const (
	RootsRescan      = 30 * time.Second
	RootsMaxProcs    = 64
	RootsScanTimeout = 5 * time.Second
)

// RootFromEnvBytes extracts ANTIGRAVITY_CLI_CONFIG_DIR or HOME/.gemini/antigravity-cli
// from a raw process environment buffer (/proc/<pid>/environ, kern.procargs2, or ps -E output).
func RootFromEnvBytes(env []byte) string {
	if len(env) == 0 {
		return ""
	}
	var cfgDir, home string
	if bytes.IndexByte(env, 0) >= 0 {
		for _, entry := range bytes.Split(env, []byte{0}) {
			k, v, ok := bytes.Cut(entry, []byte{'='})
			if !ok {
				continue
			}
			val := string(v)
			if strings.TrimSpace(val) == "" {
				continue
			}
			switch string(k) {
			case "ANTIGRAVITY_CLI_CONFIG_DIR":
				if cfgDir == "" {
					cfgDir = val
				}
			case "HOME":
				if home == "" {
					home = val
				}
			}
		}
	} else {
		s := string(env)
		cfgDir = psEnvValue(s, "ANTIGRAVITY_CLI_CONFIG_DIR")
		if cfgDir == "" {
			home = psEnvValue(s, "HOME")
		}
	}
	if cfgDir != "" {
		return cfgDir
	}
	if home != "" {
		return filepath.Join(home, ".gemini", "antigravity-cli")
	}
	return ""
}

func psEnvValue(s, key string) string {
	prefix := key + "="
	for off := 0; off < len(s); {
		rel := strings.Index(s[off:], prefix)
		if rel < 0 {
			return ""
		}
		idx := off + rel
		if idx > 0 {
			prev := s[idx-1]
			if prev != ' ' && prev != '\n' && prev != '\r' && prev != '\t' {
				off = idx + len(prefix)
				continue
			}
		}
		valStart := idx + len(prefix)
		end := valStart
		for end < len(s) {
			if s[end] == '\n' || s[end] == '\r' {
				break
			}
			if (s[end] == ' ' || s[end] == '\t') && startsEnvAssign(s[end+1:]) {
				break
			}
			end++
		}
		val := strings.TrimRight(s[valStart:end], " \t")
		if strings.TrimSpace(val) != "" {
			return val
		}
		off = end
	}
	return ""
}

func startsEnvAssign(s string) bool {
	if len(s) < 2 {
		return false
	}
	c0 := s[0]
	if !((c0 >= 'A' && c0 <= 'Z') || (c0 >= 'a' && c0 <= 'z') || c0 == '_') {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '=' {
			return true
		}
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return false
}

// CleanRootDir returns a cleaned absolute directory path, or "" if invalid.
func CleanRootDir(dir string) string {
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
	if root == "" || conversation == "" {
		return false
	}
	st, err := os.Lstat(filepath.Join(root, "brain", conversation))
	return err == nil && st.IsDir()
}

// ReportedPane pairs a pane ID with one conversation reported for it.
type ReportedPane struct {
	pane         string
	conversation string
}

// NewReportedPane constructs a ReportedPane entry.
func NewReportedPane(pane, conversation string) ReportedPane {
	return ReportedPane{pane: pane, conversation: conversation}
}
