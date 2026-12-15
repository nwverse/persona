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

// NewRevokedScope builds a RevokedScope preserving the exact validated machine and directory names.
// When id is a valid version-1 repository identity, its physical/repository coordinates are snapshotted.
func NewRevokedScope(machine, directory string, id *proto.RepositoryIdentity) (RevokedScope, bool) {
	if machine == "" || directory == "" || strings.ContainsRune(machine, '\n') || strings.ContainsRune(directory, '\n') {
		return RevokedScope{}, false
	}
	sc := RevokedScope{machine: machine, directory: directory}
	if id != nil && id.Version == 1 && path.IsAbs(id.Cwd) {
		sc.hasIdentity = true
		sc.resolvedCwd = id.Cwd
		sc.isRepo = id.IsRepo
		sc.root = id.Root
		sc.commonDir = id.CommonDir
	}
	return sc, true
}

// AppendRevokedScope appends sc or upgrades an existing (machine, directory) entry with a captured identity.
func AppendRevokedScope(scopes []RevokedScope, sc RevokedScope) []RevokedScope {
	if sc.machine == "" || sc.directory == "" {
		return scopes
	}
	out := slices.Clone(scopes)
	for i := range out {
		if out[i].machine == sc.machine && out[i].directory == sc.directory {
			if sc.hasIdentity {
				out[i] = sc
			}
			return out
		}
	}
	return append(out, sc)
}

// ClearRegrantedScope removes revoked scopes that match an explicitly owner-regranted (machine, directory) scope.
func ClearRegrantedScope(scopes []RevokedScope, machine, directory string, id *proto.RepositoryIdentity) []RevokedScope {
	if len(scopes) == 0 || machine == "" || directory == "" {
		return scopes
	}
	var out []RevokedScope
	for _, sc := range scopes {
		if sc.machine == machine && (sc.directory == directory || revokedIdentityExactMatch(sc, id)) {
			continue
		}
		out = append(out, sc)
	}
	return out
}

// UpdateRevokedScopes clears regranted scopes and records removed directory scopes using an optional identity reader.
func UpdateRevokedScopes(base []RevokedScope, removed, added [][2]string, read func(machine, dir string) (proto.RepositoryIdentity, bool)) []RevokedScope {
	scopes := slices.Clone(base)
	for _, pair := range added {
		var idPtr *proto.RepositoryIdentity
		if read != nil {
			if id, ok := read(pair[0], pair[1]); ok {
				idPtr = &id
			}
		}
		scopes = ClearRegrantedScope(scopes, pair[0], pair[1], idPtr)
	}
	for _, pair := range removed {
		var idPtr *proto.RepositoryIdentity
		if read != nil {
			if id, ok := read(pair[0], pair[1]); ok {
				idPtr = &id
			}
		}
		if sc, ok := NewRevokedScope(pair[0], pair[1], idPtr); ok {
			scopes = AppendRevokedScope(scopes, sc)
		}
	}
	return scopes
}

// ScopeMatchesIdentity reports whether a verified task repository identity falls inside a verified grant identity.
func ScopeMatchesIdentity(grant, task proto.RepositoryIdentity) bool {
	if !grant.IsRepo {
		return standingDirContains(grant.Cwd, task.Cwd)
	}
	if !task.IsRepo || !path.IsAbs(grant.Root) || !path.IsAbs(task.Root) || grant.CommonDir == "" || grant.CommonDir != task.CommonDir {
		return false
	}
	if grant.Cwd != grant.Root && !strings.HasPrefix(grant.Cwd, grant.Root+"/") {
		return false
	}
	return standingDirContains(path.Clean(task.Root+strings.TrimPrefix(grant.Cwd, grant.Root)), task.Cwd)
}

func revokedIdentityExactMatch(sc RevokedScope, id *proto.RepositoryIdentity) bool {
	if !sc.hasIdentity || id == nil || id.Version != 1 || !path.IsAbs(id.Cwd) || sc.isRepo != id.IsRepo {
		return false
	}
	if !sc.isRepo {
		return sc.resolvedCwd == id.Cwd
	}
	if sc.commonDir == "" || sc.commonDir != id.CommonDir || !path.IsAbs(sc.root) || !path.IsAbs(id.Root) {
		return false
	}
	return strings.TrimPrefix(sc.resolvedCwd, sc.root) == strings.TrimPrefix(id.Cwd, id.Root)
}

func standingDirContains(scope, cwd string) bool {
	return scope == cwd || strings.HasPrefix(cwd, scope+"/")
}

// MatchRevokedScopes tests targetPaths on machine against scopes using three-state semantics:
//   - ScopeNoMatch when machine has no revoked scopes or every target path is proven disjoint;
//   - ScopeMatch when any target path matches a revoked scope (exact, subtree, or linked worktree);
//   - ScopeUnknown when machine has at least one revoked scope and any target or scope identity cannot be verified.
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
		cleaned := path.Clean(rawDir)
		for _, sc := range onMachine {
			if rawDir == sc.directory || cleaned == sc.directory {
				return ScopeMatch
			}
		}
		taskID, taskOK := lookup(rawDir)
		if !taskOK || taskID.Version != 1 || !path.IsAbs(taskID.Cwd) {
			unknown = true
			continue
		}
		for _, sc := range onMachine {
			var grantID proto.RepositoryIdentity
			var grantOK bool
			if sc.hasIdentity {
				grantID, grantOK = proto.RepositoryIdentity{
					Version: 1, IsRepo: sc.isRepo, Cwd: sc.resolvedCwd, Root: sc.root, CommonDir: sc.commonDir,
				}, true
			} else {
				grantID, grantOK = lookup(sc.directory)
			}
			if !grantOK || grantID.Version != 1 || !path.IsAbs(grantID.Cwd) {
				unknown = true
				continue
			}
			if !grantID.IsRepo {
				if standingDirContains(grantID.Cwd, taskID.Cwd) {
					return ScopeMatch
				}
				continue
			}
			if !path.IsAbs(grantID.Root) || grantID.CommonDir == "" {
				unknown = true
				continue
			}
			if !taskID.IsRepo {
				continue
			}
			if !path.IsAbs(taskID.Root) || taskID.CommonDir == "" {
				unknown = true
				continue
			}
			if grantID.CommonDir != taskID.CommonDir {
				continue
			}
			if grantID.Cwd != grantID.Root && !strings.HasPrefix(grantID.Cwd, grantID.Root+"/") {
				unknown = true
				continue
			}
			rel := strings.TrimPrefix(grantID.Cwd, grantID.Root)
			if standingDirContains(path.Clean(taskID.Root+rel), taskID.Cwd) {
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
