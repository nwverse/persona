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

// RevokedScopeSelector names one retained revocation for selective owner-approved reconciliation.
// All fields stay unexported; JSON unmarshaling accepts machine_id, directory, and optional resolved_cwd.
type RevokedScopeSelector struct {
	machine     string
	directory   string
	resolvedCwd string
}

// NewRevokedScopeSelector constructs a selector for selective revocation removal.
func NewRevokedScopeSelector(machine, directory, resolvedCwd string) RevokedScopeSelector {
	return RevokedScopeSelector{machine: machine, directory: directory, resolvedCwd: resolvedCwd}
}

func (s *RevokedScopeSelector) UnmarshalJSON(raw []byte) error {
	var w struct {
		MachineID   string `json:"machine_id"`
		Directory   string `json:"directory"`
		ResolvedCwd string `json:"resolved_cwd,omitempty"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return err
	}
	*s = RevokedScopeSelector{machine: w.MachineID, directory: w.Directory, resolvedCwd: w.ResolvedCwd}
	return nil
}

// RevokedScopeInput carries a removed or active directory grant's coordinates plus any verified identity
// captured while the grant was live (used as fallback if the node is offline during revocation).
type RevokedScopeInput struct {
	machine       string
	directory     string
	savedIdentity *proto.RepositoryIdentity
}

// NewRevokedScopeInput constructs a RevokedScopeInput for standing revocation updates or capacity checks.
func NewRevokedScopeInput(machine, directory string, savedIdentity *proto.RepositoryIdentity) RevokedScopeInput {
	return RevokedScopeInput{machine: machine, directory: directory, savedIdentity: savedIdentity}
}

// ValidRepoIdentity reports whether id is a well-formed, normalized version-1 repository identity.
func ValidRepoIdentity(id proto.RepositoryIdentity) bool { return validRepoIdentity(id) }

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
		Version:         1,
		PathResolved:    true,
		NonRepoVerified: !r.isRepo,
		IsRepo:          r.isRepo,
		Cwd:             r.resolvedCwd,
		Root:            r.root,
		CommonDir:       r.commonDir,
	}
}

// Label returns a concise human-readable identifier for approval cards and audit descriptions.
func (r RevokedScope) Label() string {
	if r.hasIdentity && r.resolvedCwd != "" && r.resolvedCwd != r.directory {
		return fmt.Sprintf("%s:%s (%s)", r.machine, r.directory, r.resolvedCwd)
	}
	return fmt.Sprintf("%s:%s", r.machine, r.directory)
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

// scopeProvablySubsumes reports whether broader provably covers every coordinate narrower protects,
// including physical descendants AND (when narrower is a Git repository) all external linked worktrees
// sharing narrower's CommonDir. A non-Git parent never subsumes a child Git repository.
func scopeProvablySubsumes(broader, narrower RevokedScope) bool {
	if broader.machine != narrower.machine || !broader.hasIdentity || !narrower.hasIdentity {
		return false
	}
	b, n := broader.identity(), narrower.identity()
	if !validRepoIdentity(b) || !validRepoIdentity(n) {
		return false
	}
	if !standingDirContains(b.Cwd, n.Cwd) {
		return false
	}
	if !n.IsRepo {
		return true
	}
	if !b.IsRepo || b.CommonDir != n.CommonDir {
		return false
	}
	rel := strings.TrimPrefix(b.Cwd, b.Root)
	return standingDirContains(path.Clean(n.Root+rel), n.Cwd)
}

// regrantCoversRevoked reports whether an explicitly owner-reapproved grant identity covers every
// coordinate protected by a revoked scope identity. Unlike point-match ScopeMatchesIdentity, a non-Git
// parent grant never clears a child Git repo's revocation (whose external linked worktrees live outside
// the parent directory), while an equivalent linked checkout of the same repository root does cover it.
func regrantCoversRevoked(grant, revoked proto.RepositoryIdentity) bool {
	if !validRepoIdentity(grant) || !validRepoIdentity(revoked) {
		return false
	}
	if !revoked.IsRepo {
		return standingDirContains(grant.Cwd, revoked.Cwd)
	}
	if !grant.IsRepo || grant.CommonDir != revoked.CommonDir {
		return false
	}
	rel := strings.TrimPrefix(grant.Cwd, grant.Root)
	return standingDirContains(path.Clean(revoked.Root+rel), revoked.Cwd)
}

// AppendRevokedScope appends sc and compacts only entries provably subsumed on every protected coordinate.
// Distinct physical/repository identities under the same alias spelling are always preserved, and live
// denials are never overwritten or evicted.
func AppendRevokedScope(scopes []RevokedScope, sc RevokedScope) []RevokedScope {
	if sc.machine == "" || sc.directory == "" {
		return scopes
	}
	out := make([]RevokedScope, 0, len(scopes)+1)
	for _, existing := range scopes {
		if !sc.hasIdentity && !existing.hasIdentity && existing.machine == sc.machine && existing.directory == sc.directory {
			return slices.Clone(scopes)
		}
		if sc.hasIdentity && existing.hasIdentity && existing.machine == sc.machine {
			if scopeProvablySubsumes(existing, sc) {
				return slices.Clone(scopes)
			}
			if scopeProvablySubsumes(sc, existing) {
				continue
			}
		}
		out = append(out, existing)
	}
	out = append(out, sc)
	return out
}

// ClearRegrantedScope removes revoked scopes covered by an explicitly owner-regranted (machine, directory) scope.
// When a revoked scope captured a verified physical/repository identity, string equality alone never clears it:
// a moved symlink, narrower subdirectory grant, or non-Git parent grant preserves the prior denial.
func ClearRegrantedScope(scopes []RevokedScope, machine, directory string, id *proto.RepositoryIdentity) []RevokedScope {
	if len(scopes) == 0 || machine == "" || directory == "" {
		return scopes
	}
	validID := id != nil && validRepoIdentity(*id)
	var out []RevokedScope
	for _, sc := range scopes {
		if sc.machine == machine {
			if sc.hasIdentity {
				if validID && regrantCoversRevoked(*id, sc.identity()) {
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

// RemoveRevokedScopes selectively removes entries matching selectors (for explicit owner-approved
// reconciliation) and returns the remaining scopes plus the removed entries for card display.
func RemoveRevokedScopes(scopes []RevokedScope, selectors []RevokedScopeSelector) (remaining, removed []RevokedScope) {
	if len(scopes) == 0 || len(selectors) == 0 {
		return slices.Clone(scopes), nil
	}
	matches := func(sc RevokedScope) bool {
		for _, sel := range selectors {
			if sel.machine == "" || sel.directory == "" {
				continue
			}
			if sc.machine != sel.machine || sc.directory != sel.directory {
				continue
			}
			if sel.resolvedCwd != "" && sc.resolvedCwd != sel.resolvedCwd {
				continue
			}
			return true
		}
		return false
	}
	for _, sc := range scopes {
		if matches(sc) {
			removed = append(removed, sc)
			continue
		}
		remaining = append(remaining, sc)
	}
	return remaining, removed
}

// UpdateRevokedScopes computes net scope changes without saved grant snapshots.
func UpdateRevokedScopes(base []RevokedScope, removed, added [][2]string, read func(machine, dir string) (proto.RepositoryIdentity, bool)) []RevokedScope {
	inputs := make([]RevokedScopeInput, 0, len(removed))
	for _, pair := range removed {
		inputs = append(inputs, NewRevokedScopeInput(pair[0], pair[1], nil))
	}
	return UpdateRevokedScopesWithSnapshots(base, inputs, added, read)
}

// UpdateRevokedScopesWithSnapshots computes net scope changes: records net removals first (skipping exact
// same-edit replacements of the same (machine, directory) and falling back to each removed grant's saved
// live identity when the node is unreachable), then clears scopes explicitly reapproved by added grants.
func UpdateRevokedScopesWithSnapshots(base []RevokedScope, removed []RevokedScopeInput, added [][2]string, read func(machine, dir string) (proto.RepositoryIdentity, bool)) []RevokedScope {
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
	for _, rem := range removed {
		pair := [2]string{rem.machine, rem.directory}
		if addedExact[pair] {
			continue
		}
		id := readCached(pair)
		if id == nil && rem.savedIdentity != nil && validRepoIdentity(*rem.savedIdentity) {
			cp := *rem.savedIdentity
			id = &cp
		}
		if sc, ok := NewRevokedScope(rem.machine, rem.directory, id); ok {
			scopes = AppendRevokedScope(scopes, sc)
		}
	}
	for _, pair := range added {
		scopes = ClearRegrantedScope(scopes, pair[0], pair[1], readCached(pair))
	}
	return scopes
}

// BuildActiveDirScopes converts active directory grants (and their saved or freshly read identities)
// into projected RevokedScopes for capacity reservation.
func BuildActiveDirScopes(inputs []RevokedScopeInput, read func(machine, dir string) (proto.RepositoryIdentity, bool)) []RevokedScope {
	out := make([]RevokedScope, 0, len(inputs))
	for _, in := range inputs {
		id := in.savedIdentity
		if id == nil && read != nil {
			if got, ok := read(in.machine, in.directory); ok && validRepoIdentity(got) {
				cp := got
				id = &cp
			}
		}
		if sc, ok := NewRevokedScope(in.machine, in.directory, id); ok {
			out = append(out, sc)
		}
	}
	return out
}

// CheckRevokedScopeCapacity reserves both entry count and serialized byte budget (including full
// repository identities) for revoking all active directory grants within the bounded history.
// Callers invoke this only when adding new directory grants, never on revocation.
func CheckRevokedScopeCapacity(revoked []RevokedScope, activeDirScopes []RevokedScope) error {
	combined := make([]RevokedScope, 0, len(revoked)+len(activeDirScopes))
	combined = append(combined, revoked...)
	combined = append(combined, activeDirScopes...)
	raw, err := json.Marshal(combined)
	if err != nil {
		return err
	}
	projectedBytes := len(raw)
	for _, sc := range activeDirScopes {
		if !sc.hasIdentity {
			// Reserve worst-case identity fields (resolved_cwd, root, common_dir + keys) if node is offline at grant time.
			projectedBytes += 3*len(sc.directory) + 160
		}
	}
	if len(combined) > MaxRevokedScopes || projectedBytes > MaxRevokedScopesBytes {
		return fmt.Errorf(
			"standing authorization revocation history is at capacity (%d revoked + %d active reserved, %d/%d projected bytes); reapprove an existing revoked directory, selectively clear resolved entries via remove_revoked_scopes, or pass clear_revoked_scopes: true before adding new directory authorizations",
			len(revoked), len(activeDirScopes), projectedBytes, MaxRevokedScopesBytes,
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
			if !sc.hasIdentity {
				// Never re-resolve today's alias path as yesterday's revoked identity: require confirmation/reconciliation.
				unknown = true
				continue
			}
			grantID := sc.identity()
			if !validRepoIdentity(grantID) {
				unknown = true
				continue
			}
			if revokedIdentityCovers(grantID, taskID) {
				return ScopeMatch
			}
			// Legacy nodes without NonRepoVerified cannot distinguish a plain non-repo from a broken linked worktree.
			if grantID.IsRepo && !taskID.IsRepo && !taskID.NonRepoVerified {
				unknown = true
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
