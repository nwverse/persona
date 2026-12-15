package cardpolicy

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// ScopeMatchState is the three-state result of testing target paths against revoked standing scopes.
type ScopeMatchState struct{ state uint8 }

var (
	ScopeNoMatch = ScopeMatchState{0}
	ScopeMatch   = ScopeMatchState{1}
	ScopeUnknown = ScopeMatchState{2}
)

// RevokedScope records a durable (machine, directory) standing-authorization revocation with an optional
// repository-identity snapshot captured at revocation time. All fields stay unexported.
type RevokedScope struct {
	machine     string
	directory   string
	resolvedCwd string
	root        string
	commonDir   string
	isRepo      bool
	hasIdentity bool
}

type revokedScopeJSON struct {
	MachineID   string `json:"machine_id"`
	Directory   string `json:"directory"`
	ResolvedCwd string `json:"resolved_cwd,omitempty"`
	Root        string `json:"root,omitempty"`
	CommonDir   string `json:"common_dir,omitempty"`
	IsRepo      bool   `json:"is_repo,omitempty"`
	HasIdentity bool   `json:"has_identity,omitempty"`
}

func (r RevokedScope) MarshalJSON() ([]byte, error) {
	return json.Marshal(revokedScopeJSON{
		MachineID:   r.machine,
		Directory:   r.directory,
		ResolvedCwd: r.resolvedCwd,
		Root:        r.root,
		CommonDir:   r.commonDir,
		IsRepo:      r.isRepo,
		HasIdentity: r.hasIdentity,
	})
}

func (r *RevokedScope) UnmarshalJSON(raw []byte) error {
	var w revokedScopeJSON
	if err := json.Unmarshal(raw, &w); err != nil {
		return err
	}
	*r = RevokedScope{
		machine:     w.MachineID,
		directory:   w.Directory,
		resolvedCwd: w.ResolvedCwd,
		root:        w.Root,
		commonDir:   w.CommonDir,
		isRepo:      w.IsRepo,
		hasIdentity: w.HasIdentity,
	}
	return nil
}

const (
	// MaxRevokedScopes bounds retained directory revocation entries (including room reserved for active directory grants).
	MaxRevokedScopes = 64
	// MaxRevokedScopesBytes bounds serialized JSON bytes for retained directory revocation entries.
	MaxRevokedScopesBytes = 16384
)

func validRepoIdentity(id proto.RepositoryIdentity) bool {
	if id.Version != 1 || !path.IsAbs(id.Cwd) || id.Cwd != path.Clean(id.Cwd) {
		return false
	}
	if !id.IsRepo {
		return true
	}
	return path.IsAbs(id.Root) && id.Root == path.Clean(id.Root) &&
		path.IsAbs(id.CommonDir) && id.CommonDir == path.Clean(id.CommonDir) &&
		standingDirContains(id.Root, id.Cwd)
}

func (r RevokedScope) identity() proto.RepositoryIdentity {
	return proto.RepositoryIdentity{
		Version:   1,
		IsRepo:    r.isRepo,
		Cwd:       r.resolvedCwd,
		Root:      r.root,
		CommonDir: r.commonDir,
	}
}

// NewRevokedScope builds a RevokedScope preserving the exact validated machine and directory names.
// When id is a valid version-1 repository identity, its physical/repository coordinates are snapshotted.
func NewRevokedScope(machine, directory string, id *proto.RepositoryIdentity) (RevokedScope, bool) {
	if machine == "" || directory == "" || strings.ContainsRune(machine, '\n') || strings.ContainsRune(directory, '\n') {
		return RevokedScope{}, false
	}
	sc := RevokedScope{machine: machine, directory: directory}
	if id != nil && validRepoIdentity(*id) {
		sc.hasIdentity = true
		sc.resolvedCwd = id.Cwd
		sc.isRepo = id.IsRepo
		sc.root = id.Root
		sc.commonDir = id.CommonDir
	}
	return sc, true
}

// AppendRevokedScope appends sc, upgrades an existing (machine, directory) entry with a captured identity,
// and compacts verified redundant narrower scopes on the same machine without ever evicting uncovered denials.
func AppendRevokedScope(scopes []RevokedScope, sc RevokedScope) []RevokedScope {
	if sc.machine == "" || sc.directory == "" {
		return scopes
	}
	out := make([]RevokedScope, 0, len(scopes)+1)
	replaced := false
	for _, existing := range scopes {
		if existing.machine == sc.machine && existing.directory == sc.directory {
			if sc.hasIdentity {
				out = append(out, sc)
			} else {
				out = append(out, existing)
			}
			replaced = true
			continue
		}
		if sc.hasIdentity && existing.hasIdentity && existing.machine == sc.machine {
			if revokedIdentityCovers(existing.identity(), sc.identity()) {
				return slices.Clone(scopes)
			}
			if revokedIdentityCovers(sc.identity(), existing.identity()) {
				continue
			}
		}
		out = append(out, existing)
	}
	if !replaced {
		out = append(out, sc)
	}
	return out
}

// ClearRegrantedScope removes revoked scopes covered by an explicitly owner-regranted (machine, directory) scope.
// When a revoked scope captured a verified physical/repository identity, string equality alone never clears it:
// a moved symlink or narrower subdirectory grant preserves the prior physical denial.
func ClearRegrantedScope(scopes []RevokedScope, machine, directory string, id *proto.RepositoryIdentity) []RevokedScope {
	if len(scopes) == 0 || machine == "" || directory == "" {
		return scopes
	}
	validID := id != nil && validRepoIdentity(*id)
	var out []RevokedScope
	for _, sc := range scopes {
		if sc.machine == machine {
			if sc.hasIdentity {
				if validID && ScopeMatchesIdentity(*id, sc.identity()) {
					continue
				}
			} else if sc.directory == directory {
				continue
			}
		}
		out = append(out, sc)
	}
	return out
}

// UpdateRevokedScopes computes net scope changes: records net removals first (skipping exact same-edit
// replacements of the same (machine, directory)), then clears scopes explicitly reapproved by added grants.
func UpdateRevokedScopes(base []RevokedScope, removed, added [][2]string, read func(machine, dir string) (proto.RepositoryIdentity, bool)) []RevokedScope {
	type cacheEntry struct {
		id proto.RepositoryIdentity
		ok bool
	}
	cache := map[[2]string]cacheEntry{}
	readCached := func(pair [2]string) *proto.RepositoryIdentity {
		if read == nil {
			return nil
		}
		if c, seen := cache[pair]; seen {
			if c.ok {
				id := c.id
				return &id
			}
			return nil
		}
		id, ok := read(pair[0], pair[1])
		ok = ok && validRepoIdentity(id)
		cache[pair] = cacheEntry{id: id, ok: ok}
		if !ok {
			return nil
		}
		return &id
	}
	addedExact := make(map[[2]string]bool, len(added))
	for _, pair := range added {
		addedExact[pair] = true
	}
	scopes := slices.Clone(base)
	for _, pair := range removed {
		if addedExact[pair] {
			continue
		}
		if sc, ok := NewRevokedScope(pair[0], pair[1], readCached(pair)); ok {
			scopes = AppendRevokedScope(scopes, sc)
		}
	}
	for _, pair := range added {
		scopes = ClearRegrantedScope(scopes, pair[0], pair[1], readCached(pair))
	}
	return scopes
}

// CheckRevokedScopeCapacity reserves room for revoking active directory grants within the bounded
// revocation history. Callers invoke this only when adding new directory grants, never on revocation.
func CheckRevokedScopeCapacity(revoked []RevokedScope, activeDirCount int) error {
	raw, err := json.Marshal(revoked)
	if err != nil {
		return err
	}
	if len(revoked)+activeDirCount > MaxRevokedScopes || len(raw) > MaxRevokedScopesBytes {
		return fmt.Errorf(
			"standing authorization revocation history is at capacity (%d revoked, %d bytes); clear resolved revocations (clear_revoked_scopes: true) before adding new directory authorizations",
			len(revoked), len(raw),
		)
	}
	return nil
}

// ScopeMatchesIdentity reports whether a verified task repository identity falls inside a verified grant identity.
func ScopeMatchesIdentity(grant, task proto.RepositoryIdentity) bool {
	if !validRepoIdentity(grant) || !validRepoIdentity(task) {
		return false
	}
	if !grant.IsRepo {
		return standingDirContains(grant.Cwd, task.Cwd)
	}
	if !task.IsRepo || grant.CommonDir != task.CommonDir {
		return false
	}
	return standingDirContains(path.Clean(task.Root+strings.TrimPrefix(grant.Cwd, grant.Root)), task.Cwd)
}

// revokedIdentityCovers reports whether revoked scope broader covers task/narrower either physically
// (same directory or descendant, including when .git was moved aside) or via the same Git repository's
// linked worktree relative path.
func revokedIdentityCovers(broader, narrower proto.RepositoryIdentity) bool {
	if !validRepoIdentity(broader) || !validRepoIdentity(narrower) {
		return false
	}
	if standingDirContains(broader.Cwd, narrower.Cwd) {
		return true
	}
	if broader.IsRepo && narrower.IsRepo && broader.CommonDir == narrower.CommonDir {
		rel := strings.TrimPrefix(broader.Cwd, broader.Root)
		return standingDirContains(path.Clean(narrower.Root+rel), narrower.Cwd)
	}
	return false
}

func standingDirContains(scope, cwd string) bool {
	return scope == cwd || strings.HasPrefix(cwd, scope+"/")
}

func hasParentSegment(dir string) bool {
	return dir == ".." || strings.HasPrefix(dir, "../") || strings.Contains(dir, "/../") || strings.HasSuffix(dir, "/..")
}

// MatchRevokedScopes tests targetPaths on machine against scopes using three-state semantics:
//   - ScopeNoMatch when machine has no revoked scopes or every target path is proven disjoint;
//   - ScopeMatch when any target path matches a revoked scope (exact, physical subtree, or linked worktree);
//   - ScopeUnknown when machine has at least one revoked scope and any required target path is missing or
//     any target or scope identity cannot be verified.
func MatchRevokedScopes(scopes []RevokedScope, machine string, targetPaths []string, readIdentity func(dir string) (proto.RepositoryIdentity, bool)) ScopeMatchState {
	var onMachine []RevokedScope
	for _, sc := range scopes {
		if sc.machine == machine {
			onMachine = append(onMachine, sc)
		}
	}
	if len(onMachine) == 0 {
		return ScopeNoMatch
	}
	if len(targetPaths) == 0 {
		return ScopeUnknown
	}
	type cachedID struct {
		id proto.RepositoryIdentity
		ok bool
	}
	cache := map[string]cachedID{}
	lookup := func(dir string) (proto.RepositoryIdentity, bool) {
		if c, seen := cache[dir]; seen {
			return c.id, c.ok
		}
		if readIdentity == nil {
			return proto.RepositoryIdentity{}, false
		}
		id, ok := readIdentity(dir)
		cache[dir] = cachedID{id: id, ok: ok}
		return id, ok
	}
	seenPaths := map[string]bool{}
	unknown := false
	for _, rawDir := range targetPaths {
		if rawDir == "" {
			unknown = true
			continue
		}
		if seenPaths[rawDir] {
			continue
		}
		seenPaths[rawDir] = true
		if !path.IsAbs(rawDir) || strings.Contains(rawDir, "\\") {
			unknown = true
			continue
		}
		if !hasParentSegment(rawDir) {
			cleaned := path.Clean(rawDir)
			for _, sc := range onMachine {
				if rawDir == sc.directory || cleaned == sc.directory {
					return ScopeMatch
				}
			}
		}
		taskID, taskOK := lookup(rawDir)
		if !taskOK || !validRepoIdentity(taskID) {
			unknown = true
			continue
		}
		for _, sc := range onMachine {
			var grantID proto.RepositoryIdentity
			var grantOK bool
			if sc.hasIdentity {
				grantID, grantOK = sc.identity(), true
			} else {
				grantID, grantOK = lookup(sc.directory)
			}
			if !grantOK || !validRepoIdentity(grantID) {
				unknown = true
				continue
			}
			if revokedIdentityCovers(grantID, taskID) {
				return ScopeMatch
			}
		}
	}
	if unknown {
		return ScopeUnknown
	}
	return ScopeNoMatch
}

// ValidStandingDirectory reports whether dir is a specific absolute directory without wildcards.
func ValidStandingDirectory(dir string) bool {
	return path.IsAbs(dir) && dir == path.Clean(dir) && dir != "/" &&
		strings.Count(dir, "/") >= 2 && !strings.ContainsAny(dir, "*?[]{}\\\n\r\x00")
}

// CheckStandingGrantFields validates the machine/directory scope (when not a message grant) and the shared
// actions, conditions, quote and source fields of a standing authorization.
func CheckStandingGrantFields(isMessage bool, machineID, directory string, actions, conditions []string, quote, source string) error {
	if !isMessage {
		if machineID == "" || strings.TrimSpace(machineID) != machineID ||
			len(machineID) > 200 || strings.ContainsAny(machineID, "*?/\\\n\r\x00") {
			return errors.New("machine_id must name one computer")
		}
		if !ValidStandingDirectory(directory) || len(directory) > 2000 {
			return errors.New("directory must be a specific absolute directory without wildcards")
		}
	}
	if len(actions) == 0 || len(actions) > 7 {
		return errors.New("actions must contain one or more supported actions")
	}
	seen := map[string]bool{}
	for _, action := range actions {
		if !slices.Contains([]string{"merge", "push", "deploy-test", "deploy-production", "send", "delete", "spend"}, action) || seen[action] {
			return fmt.Errorf("unsupported or duplicate action %q", action)
		}
		seen[action] = true
	}
	if len(conditions) > 20 {
		return errors.New("at most 20 conditions are allowed")
	}
	for _, condition := range conditions {
		if strings.TrimSpace(condition) == "" || utf8.RuneCountInString(condition) > 1000 {
			return errors.New("conditions must contain 1–1000 characters")
		}
	}
	if strings.TrimSpace(quote) == "" || utf8.RuneCountInString(quote) > 4000 ||
		strings.TrimSpace(source) == "" || utf8.RuneCountInString(source) > 1000 {
		return errors.New("quote (1–4000 characters) and source (1–1000 characters) are required")
	}
	return nil
}

// StandingGrantDecisionClass folds one newly added or modified standing authorization into class.
func StandingGrantDecisionClass(class proto.DecisionClass, isMessage, reversible bool, actions []string) proto.DecisionClass {
	if isMessage {
		class = proto.HigherDecisionClass(class, proto.DecisionOutward)
	}
	if !reversible {
		class = proto.HigherDecisionClass(class, proto.DecisionIrreversible)
	}
	for _, act := range actions {
		if c := proto.ConnectorVerbDecisionClass(connector.WriteVerb(act)); c.Valid() {
			class = proto.HigherDecisionClass(class, c)
		} else if c := proto.ConnectorVerbDecisionClass(act); c.Valid() {
			class = proto.HigherDecisionClass(class, c)
		}
	}
	return class
}
