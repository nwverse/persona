package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/managedworkspace"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() {
	nodeRPC(nodeproto.MethodWorkspaceSpacePrepare, (*Node).prepareSpaceWorkspaceRPC)
}

const spaceWorkDirName = "space-work"

type spaceWorkspaceReceipt struct {
	SchemaVersion   int       `json:"schema_version"`
	TodoID          string    `json:"todo_id"`
	Slug            string    `json:"slug"`
	Path            string    `json:"path"`
	SpaceDir        string    `json:"space_dir"`
	TargetSubpath   string    `json:"target_subpath,omitempty"`
	Categories      string    `json:"categories,omitempty"`
	CategoriesKnown bool      `json:"categories_known,omitempty"`
	FileID          string    `json:"file_id"`
	CreatedAt       time.Time `json:"created_at"`
}

func (n *Node) prepareSpaceWorkspaceRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	var req nodeproto.SpaceWorkspaceRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, refusal("invalid_space_request", fmt.Sprintf("invalid space workspace request: %v", err), nil)
		}
	}
	return n.prepareSpaceWorkspace(ctx, req)
}

// prepareSpaceWorkspace creates or reuses the isolated cwd <state>/space-work/<slug>/<todo_id>. Unlike a directory
// below the Space, this sibling cannot make a runtime load the Space's CLAUDE.md, AGENTS.md, rules or project
// history. The Space itself is only an explicitly authorized data directory.
func (n *Node) prepareSpaceWorkspace(ctx context.Context, req nodeproto.SpaceWorkspaceRequest) (nodeproto.SpaceWorkspaceResult, error) {
	todoID := string(req.TodoID)
	if !nodeproto.ValidScratchID(todoID) {
		return nodeproto.SpaceWorkspaceResult{}, refusal("invalid_space_id", "space workspace todo_id must be 1-96 ASCII letters, digits, hyphens, or underscores starting with a letter or digit", nil)
	}
	if !nodeproto.ValidScratchID(req.Slug) {
		return nodeproto.SpaceWorkspaceResult{}, refusal("invalid_space_slug", "space workspace slug is not a safe single path segment", nil)
	}
	if err := validSpaceTargetSubpath(req.TargetSubpath); err != nil {
		return nodeproto.SpaceWorkspaceResult{}, err
	}
	baseDir := strings.TrimSpace(n.dir)
	if baseDir == "" {
		baseDir = identity.DataDir(n.home)
	}
	if baseDir == "" || !filepath.IsAbs(baseDir) {
		return nodeproto.SpaceWorkspaceResult{}, refusal("space_unavailable", "node data directory is unavailable for managed Space workspaces", nil)
	}
	state, err := n.realPath(filepath.Clean(baseDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", fmt.Sprintf("managed Space base directory is unsafe: %v", err), nil)
	}
	spaceDir, err := n.verifySpaceDataDir(state, req.Slug, req.SpaceDir)
	if err != nil {
		return nodeproto.SpaceWorkspaceResult{}, err
	}
	targetDir := ""
	if req.TargetSubpath != "" {
		targetDir = filepath.Join(spaceDir, filepath.FromSlash(req.TargetSubpath))
		if !spacePathWithin(spaceDir, targetDir) {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", "Space target subpath escapes the Space directory", nil)
		}
		if err := managedworkspace.NoLinks(targetDir); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", "Space target subpath contains a symbolic link", nil)
		}
		if !req.Readonly && !req.DryRun {
			if err := os.MkdirAll(targetDir, 0o700); err != nil {
				return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create Space target directory: %w", err)
			}
			if err := managedworkspace.NoLinks(targetDir); err != nil {
				return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", "Space target directory contains a symbolic link", nil)
			}
		}
	}
	root := filepath.Join(state, spaceWorkDirName)
	scope := filepath.Join(root, req.Slug)
	metaDir := filepath.Join(scope, scratchMetaDirName)
	target := filepath.Join(scope, todoID)
	receiptPath := filepath.Join(metaDir, todoID+".json")
	if filepath.Dir(target) != scope || filepath.Base(target) != todoID {
		return nodeproto.SpaceWorkspaceResult{}, refusal("invalid_space_id", "Space workspace path escapes managed root", nil)
	}

	n.scratchMu.Lock()
	defer n.scratchMu.Unlock()

	for _, container := range []struct{ path, label string }{
		{root, "managed Space-work root"},
		{scope, "managed Space scope directory"},
		{metaDir, "managed Space metadata directory"},
	} {
		if err := checkManagedSpaceContainer(container.path, container.label); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
	}
	if !n.sessionScopeAllows(target) {
		return nodeproto.SpaceWorkspaceResult{}, refusal("space_out_of_scope", "Space workspace is outside this node's scope", nil)
	}
	if err := n.offLimitsResolved(target); err != nil {
		return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", err.Error(), nil)
	}
	if err := n.guardAgentDirectory(ctx, target); err != nil {
		return nodeproto.SpaceWorkspaceResult{}, err
	}

	st, statErr := os.Lstat(target)
	switch {
	case statErr == nil:
		if st.Mode()&os.ModeSymlink != 0 {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", "Space workspace path is a symbolic link", nil)
		}
		if !st.IsDir() {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_conflict", "Space workspace path already exists and is not a directory", nil)
		}
		fileID, err := workspaceFileID(target)
		if err != nil {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", fmt.Sprintf("cannot verify Space directory identity: %v", err), nil)
		}
		owned, hasReceipt, err := verifyScratchReceipt(receiptPath, todoID, fileID)
		if err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if hasReceipt && !owned {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_identity_mismatch", "existing Space directory does not match managed ownership record", nil)
		}
		if !owned {
			entries, err := os.ReadDir(target)
			if err != nil {
				return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("inspect existing Space directory: %w", err)
			}
			if len(entries) > 0 {
				return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_conflict", "existing Space directory is non-empty and unmanaged; refusing to reuse", nil)
			}
		}
		if req.DryRun {
			return nodeproto.SpaceWorkspaceResult{Path: n.visiblePath(target), SpaceDir: n.visiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(n, targetDir)}, nil
		}
		if err := os.MkdirAll(metaDir, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create Space metadata directory: %w", err)
		}
		if err := writeSpaceReceipt(receiptPath, req, target, spaceDir, fileID); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("record Space workspace ownership: %w", err)
		}
		return nodeproto.SpaceWorkspaceResult{Path: n.visiblePath(target), SpaceDir: n.visiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(n, targetDir), Reused: true}, nil

	case errors.Is(statErr, os.ErrNotExist):
		if req.DryRun {
			return nodeproto.SpaceWorkspaceResult{Path: spaceVisiblePath(n, state, root, target), SpaceDir: n.visiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(n, targetDir)}, nil
		}
		if err := os.MkdirAll(scope, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create managed Space scope: %w", err)
		}
		if err := checkManagedSpaceContainer(root, "managed Space-work root"); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if err := checkManagedSpaceContainer(scope, "managed Space scope directory"); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if err := os.MkdirAll(metaDir, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create Space metadata directory: %w", err)
		}
		if err := os.Mkdir(target, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create managed Space directory: %w", err)
		}
		fileID, err := workspaceFileID(target)
		if err != nil {
			return nodeproto.SpaceWorkspaceResult{}, refusal("space_path_unsafe", fmt.Sprintf("cannot verify created Space directory identity: %v", err), nil)
		}
		if err := n.guardAgentDirectory(ctx, target); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if err := writeSpaceReceipt(receiptPath, req, target, spaceDir, fileID); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("record Space workspace ownership: %w", err)
		}
		return nodeproto.SpaceWorkspaceResult{Path: n.visiblePath(target), SpaceDir: n.visiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(n, targetDir), Created: true}, nil

	default:
		return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("inspect Space workspace path: %w", statErr)
	}
}

func (n *Node) verifySpaceDataDir(state, slug, raw string) (string, error) {
	dir := filepath.Clean(proto.ExpandHome(strings.TrimSpace(raw), n.home))
	if dir == "" || !filepath.IsAbs(dir) {
		return "", refusal("space_dir_invalid", "Space directory must be an absolute path on this computer", nil)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", refusal("space_dir_missing", "Space directory does not exist on the space host", nil)
	}
	realDir, err := n.realPath(dir)
	if err != nil {
		return "", refusal("space_path_unsafe", fmt.Sprintf("cannot resolve Space directory: %v", err), nil)
	}
	if !spacePathWithin(state, realDir) {
		return "", refusal("space_out_of_scope", "Space directory is outside this node's data directory", nil)
	}
	if identity.IsMainAssistantDir(dir) || identity.IsMainAssistantDir(realDir) {
		return "", refusal("space_out_of_scope", "the main assistant directory is not a Space data directory", nil)
	}
	for _, candidate := range []string{dir, realDir} {
		if told := identity.SpaceAt(candidate); told != "" && told != slug {
			return "", refusal("cross_space", "the directory belongs to another Space", nil)
		}
	}
	return realDir, nil
}

func validSpaceTargetSubpath(raw string) error {
	if raw == "" {
		return nil
	}
	clean := strings.ReplaceAll(raw, `\`, "/")
	if strings.HasPrefix(clean, "/") || spacePathClean(clean) != clean || clean == "." {
		return refusal("space_target_unsafe", "Space target subpath must be a clean relative path", nil)
	}
	for _, segment := range strings.Split(clean, "/") {
		switch segment {
		case "..", ".space", ".claude", "CLAUDE.md", "AGENTS.md":
			return refusal("space_target_forbidden", "Space target subpath names protected assistant metadata or escapes the Space", nil)
		}
	}
	return nil
}

func spacePathClean(p string) string {
	return filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
}

func spacePathWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func checkManagedSpaceContainer(path, label string) error {
	if err := managedworkspace.NoLinks(path); err != nil {
		return refusal("space_path_unsafe", fmt.Sprintf("%s contains a symbolic link or invalid path", label), nil)
	}
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", label, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return refusal("space_path_unsafe", fmt.Sprintf("%s is not a real directory", label), nil)
	}
	return nil
}

func writeSpaceReceipt(path string, req nodeproto.SpaceWorkspaceRequest, target, spaceDir, fileID string) error {
	return workspaceWrite(path, spaceWorkspaceReceipt{
		SchemaVersion: 1, TodoID: string(req.TodoID), Slug: req.Slug, Path: target, SpaceDir: spaceDir,
		TargetSubpath: req.TargetSubpath, Categories: strings.Join(req.Categories, ","),
		CategoriesKnown: req.CategoriesKnown, FileID: fileID, CreatedAt: time.Now().UTC(),
	})
}

func visibleOptionalSpacePath(n *Node, path string) string {
	if path == "" {
		return ""
	}
	return n.visiblePath(path)
}

func spaceVisiblePath(n *Node, state, root, target string) string {
	if _, err := os.Stat(target); err == nil {
		return n.visiblePath(target)
	}
	if _, err := os.Stat(root); err == nil {
		return filepath.Join(n.visiblePath(root), filepath.Base(filepath.Dir(target)), filepath.Base(target))
	}
	return target
}

// spaceLaunchContext reads the ownership receipt of a prepared cwd. It is best effort: an ordinary Agent cwd has no
// receipt and keeps exactly the launch behavior it had before.
func (n *Node) spaceLaunchContext(cwd string) (spaceWorkspaceReceipt, bool) {
	target := filepath.Clean(cwd)
	scope := filepath.Dir(target)
	todoID := filepath.Base(target)
	raw, err := os.ReadFile(filepath.Join(scope, scratchMetaDirName, todoID+".json"))
	if err != nil {
		return spaceWorkspaceReceipt{}, false
	}
	var receipt spaceWorkspaceReceipt
	if json.Unmarshal(raw, &receipt) != nil || receipt.TodoID != todoID || receipt.SpaceDir == "" {
		return spaceWorkspaceReceipt{}, false
	}
	fileID, err := workspaceFileID(target)
	if err != nil || fileID != receipt.FileID {
		return spaceWorkspaceReceipt{}, false
	}
	return receipt, true
}

// applySpaceClaudeLaunch gives a Claude Code worker access to its Space data directory while excluding the Space's
// assistant instructions and control tree. The receipt, not the model, supplies the Space path and categories.
func (n *Node) applySpaceClaudeLaunch(cwd, settingsPath string, dirs []string) (string, []string) {
	receipt, ok := n.spaceLaunchContext(cwd)
	if !ok {
		return settingsPath, dirs
	}
	dirs = appendUniqueStrings(dirs, receipt.SpaceDir)
	settings := map[string]any{}
	if settingsPath != "" {
		if current, err := readSettingsFile(settingsPath); err == nil && current != nil {
			settings = current
		}
	}
	excludes := []string{
		filepath.Join(receipt.SpaceDir, "CLAUDE.md"),
		filepath.Join(receipt.SpaceDir, "AGENTS.md"),
		filepath.Join(receipt.SpaceDir, ".claude", "**"),
	}
	settings["claudeMdExcludes"] = mergeUniqueStrings(stringSlice(settings["claudeMdExcludes"]), excludes)
	permissions, _ := settings["permissions"].(map[string]any)
	if permissions == nil {
		permissions = map[string]any{}
	}
	permissions["additionalDirectories"] = mergeUniqueStrings(stringSlice(permissions["additionalDirectories"]), []string{receipt.SpaceDir})
	deny := stringSlice(permissions["deny"])
	for _, file := range []string{"CLAUDE.md", "AGENTS.md"} {
		for _, tool := range []string{"Edit", "Write", "MultiEdit"} {
			deny = appendUniqueStrings(deny, tool+"("+filepath.Join(receipt.SpaceDir, file)+")")
		}
	}
	for _, tree := range []string{".space", ".claude"} {
		for _, tool := range []string{"Edit", "Write", "MultiEdit"} {
			deny = appendUniqueStrings(deny, tool+"("+filepath.Join(receipt.SpaceDir, tree, "**")+")")
		}
	}
	permissions["deny"] = deny
	settings["permissions"] = permissions
	if receipt.CategoriesKnown {
		env, _ := settings["env"].(map[string]any)
		if env == nil {
			env = map[string]any{}
		}
		env[categoriesEnv] = receipt.Categories
		settings["env"] = env
	}
	if path, err := writeSettings(n.dir, "space-"+receipt.TodoID+"-settings.json", settings); err == nil {
		settingsPath = path
	}
	return settingsPath, dirs
}

func stringSlice(v any) []string {
	switch list := v.(type) {
	case []string:
		return slices.Clone(list)
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func appendUniqueStrings(list []string, values ...string) []string {
	for _, value := range values {
		if value != "" && !slices.Contains(list, value) {
			list = append(list, value)
		}
	}
	return list
}
