package mcpserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

const reportToSupervisorTool = "report_to_supervisor"

// reportArtifactArgs inspects relative file/image paths in report_to_supervisor criteria[].artifacts[]
// against the local agent working directory. Clean in-workspace files that exist locally are resolved
// to canonical absolute paths after verifying no component traverses ".." or escapes the workspace
// root through a symlink. Unsafe relative paths and symlink escapes are rejected immediately without
// leaking path content.
func reportArtifactArgs(args json.RawMessage, cwd string) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return args, nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return args, nil
	}
	rawCriteria, hasCriteria := top["criteria"]
	if !hasCriteria {
		return args, nil
	}
	var criteria []map[string]json.RawMessage
	if err := json.Unmarshal(rawCriteria, &criteria); err != nil || len(criteria) == 0 {
		return args, nil
	}
	changed := false
	for ci, crit := range criteria {
		rawArtifacts, ok := crit["artifacts"]
		if !ok {
			continue
		}
		var artifacts []map[string]json.RawMessage
		if err := json.Unmarshal(rawArtifacts, &artifacts); err != nil || len(artifacts) == 0 {
			continue
		}
		critNum := ci + 1
		if rawNum, hasNum := crit["number"]; hasNum {
			var n int
			if json.Unmarshal(rawNum, &n) == nil && n > 0 {
				critNum = n
			}
		}
		artChanged := false
		for aj, art := range artifacts {
			var kind, pathStr, machineID string
			if rawKind, ok := art["kind"]; ok {
				_ = json.Unmarshal(rawKind, &kind)
			}
			kind = strings.ToLower(strings.TrimSpace(kind))
			if kind != "file" && kind != "image" {
				continue
			}
			rawPath, hasPath := art["path"]
			if !hasPath || json.Unmarshal(rawPath, &pathStr) != nil {
				continue
			}
			if rawMachine, ok := art["machine_id"]; ok {
				_ = json.Unmarshal(rawMachine, &machineID)
			}
			// Only inspect local-machine relative paths; absolute paths and explicit remote machine paths
			// are validated by the hub.
			if strings.TrimSpace(machineID) != "" || proto.NodeAbs(pathStr) {
				continue
			}
			loc := fmt.Sprintf("criteria[%d].artifacts[%d] (%s)", critNum, aj, kind)
			resolved, err := resolveLocalArtifactPath(cwd, pathStr, loc)
			if err != nil {
				return nil, err
			}
			if resolved != "" && resolved != pathStr {
				encoded, err := json.Marshal(resolved)
				if err != nil {
					continue
				}
				art["path"] = encoded
				artifacts[aj] = art
				artChanged = true
			}
		}
		if artChanged {
			encodedArts, err := json.Marshal(artifacts)
			if err != nil {
				continue
			}
			crit["artifacts"] = encodedArts
			criteria[ci] = crit
			changed = true
		}
	}
	if !changed {
		return args, nil
	}
	encodedCriteria, err := json.Marshal(criteria)
	if err != nil {
		return args, nil
	}
	top["criteria"] = encodedCriteria
	out, err := json.Marshal(top)
	if err != nil {
		return args, nil
	}
	return out, nil
}

func resolveLocalArtifactPath(cwd, rawPath, loc string) (string, error) {
	if hasControlChar(rawPath) {
		return "", fmt.Errorf(`%s: absolute file path required in "path" (control characters are not allowed; for example, "/tmp/report.png")`, loc)
	}
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return "", nil
	}
	if strings.HasPrefix(p, "~") || strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//") || (len(p) >= 2 && p[1] == ':') {
		return "", fmt.Errorf(`%s: absolute file path required in "path" (relative paths with "..", "~", or invalid segments are rejected; pass a full path such as "/tmp/report.png")`, loc)
	}
	if !proto.WindowsPath(cwd) && strings.Contains(p, `\`) {
		return "", fmt.Errorf(`%s: absolute file path required in "path" (relative paths with "..", "~", or invalid segments are rejected; pass a full path such as "/tmp/report.png")`, loc)
	}
	normalized := p
	if proto.WindowsPath(cwd) {
		normalized = strings.ReplaceAll(normalized, `\`, "/")
	}
	var segs []string
	for _, seg := range strings.Split(normalized, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			return "", fmt.Errorf(`%s: absolute file path required in "path" (relative paths with "..", "~", or invalid segments are rejected; pass a full path such as "/tmp/report.png")`, loc)
		default:
			segs = append(segs, seg)
		}
	}
	if len(segs) == 0 {
		return "", fmt.Errorf(`%s: absolute file path required in "path" (relative paths with "..", "~", or invalid segments are rejected; pass a full path such as "/tmp/report.png")`, loc)
	}
	cwd = strings.TrimSpace(cwd)
	if cwd == "" || !filepath.IsAbs(cwd) || isLocalRootDir(cwd) {
		return "", nil
	}
	realRoot, err := filepath.EvalSymlinks(cwd)
	if err != nil || isLocalRootDir(realRoot) {
		return "", nil
	}
	cur := realRoot
	exists := true
	for i, seg := range segs {
		cur = filepath.Join(cur, seg)
		st, lerr := os.Lstat(cur)
		if errors.Is(lerr, fs.ErrNotExist) {
			exists = false
			break
		}
		if lerr != nil {
			return "", fmt.Errorf(`%s: relative path could not be verified inside the workspace; pass an absolute file path in "path"`, loc)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			realComp, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", fmt.Errorf(`%s: relative path traverses an unresolvable symlink; pass a valid absolute path inside the workspace`, loc)
			}
			isFinal := i == len(segs)-1
			if !insideDir(realRoot, realComp) && (isFinal || filepath.Clean(realComp) != filepath.Clean(realRoot)) {
				return "", fmt.Errorf(`%s: relative path resolves through a symlink outside the workspace; pass a valid absolute path inside the workspace`, loc)
			}
		}
	}
	if !exists {
		return "", nil
	}
	realFinal, err := filepath.EvalSymlinks(cur)
	if err != nil || !insideDir(realRoot, realFinal) {
		return "", fmt.Errorf(`%s: relative path resolves through a symlink outside the workspace; pass a valid absolute path inside the workspace`, loc)
	}
	return realFinal, nil
}

func hasControlChar(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isLocalRootDir(dir string) bool {
	clean := filepath.Clean(strings.TrimSpace(dir))
	return clean == "" || clean == "." || filepath.Dir(clean) == clean
}
