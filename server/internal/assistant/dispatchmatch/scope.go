package dispatchmatch

import (
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

func cleanScopePath(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if proto.WindowsPath(dir) {
		return proto.NodeKey(dir)
	}
	if strings.HasPrefix(dir, "/") {
		return path.Clean(dir)
	}
	return path.Clean(strings.ReplaceAll(dir, "\\", "/"))
}

func cleanLookupPath(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if proto.WindowsPath(dir) {
		return proto.NodeClean(dir)
	}
	if strings.HasPrefix(dir, "/") {
		return path.Clean(dir)
	}
	return path.Clean(strings.ReplaceAll(dir, "\\", "/"))
}

func isScratchDir(dir string) bool {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return false
	}
	clean := strings.ReplaceAll(dir, "\\", "/")
	if proto.WindowsPath(dir) {
		return strings.Contains(strings.ToLower(clean), "/scratch/todo_")
	}
	return strings.Contains(clean, "/scratch/todo_")
}

func SameOriginOrDirection(self, direction, origin, todoDirection string) bool {
	taskDir := strings.TrimSpace(direction)
	todoDir := strings.TrimSpace(todoDirection)
	if taskDir != "" && todoDir != "" {
		return taskDir == todoDir
	}
	if self != "" && origin == self {
		return true
	}
	if self != "" && todoDir != "" && todoDir == self {
		return true
	}
	if taskDir != "" && origin == taskDir {
		return true
	}
	return false
}

// Location carries one eligible Agent's workspace for scope comparison.
type Location struct{ machine, dir string }

func NewLocation(machine, dir string) Location { return Location{machine, dir} }

// EffectiveScopeMatches reports whether task and todo target the same effective workspace scope:
//   - Same resolved Git Repo when both sides have one
//   - Same Machine + Cwd when both target non-scratch folders
//   - Same Project + Direction/Origin (and Machine when set) when both use scratch workspaces or neither names a folder
//
// Cross-repo and cross-folder matches return false so they remain suspected rather than auto-dismissed. So does a
// host directory (hostDir: the home, "/", /tmp), where unrelated work starts: it is no folder scope, and a repository
// rooted at one (a home kept in Git) is no repository scope.
func EffectiveScopeMatches(machine, dir, repo, project, todoProject string, scratch, sameOrigin bool, agents []Location,
	isHost, sameMachine func(string, string) bool, cachedRepo func(string, string) string) bool {
	taskMachine := strings.TrimSpace(machine)
	taskLookupDir := cleanLookupPath(dir)
	taskDir := cleanScopePath(dir)
	taskScratch := scratch || isScratchDir(taskLookupDir)
	taskHost := !taskScratch && taskLookupDir != "" && isHost(taskMachine, taskLookupDir)
	taskRepoRaw := cleanLookupPath(repo)
	if taskRepoRaw == "" && !taskScratch && taskLookupDir != "" {
		taskRepoRaw = cleanLookupPath(cachedRepo(taskMachine, taskLookupDir))
	}
	taskRepo := cleanScopePath(taskRepoRaw)
	if taskHost || taskRepoRaw != "" && isHost(taskMachine, taskRepoRaw) {
		taskRepo = ""
	}

	type machineDir struct {
		machine string
		dir     string
		host    bool
	}
	var todoRepos []string
	var todoDirs []machineDir
	var todoMachines []string
	todoHasScratch := false
	for _, a := range agents {
		m := strings.TrimSpace(a.machine)
		if m != "" {
			todoMachines = append(todoMachines, m)
		}
		lookup := cleanLookupPath(a.dir)
		if lookup == "" {
			continue
		}
		if isScratchDir(lookup) {
			todoHasScratch = true
			continue
		}
		todoDirs = append(todoDirs, machineDir{machine: m, dir: cleanScopePath(a.dir), host: isHost(m, lookup)})
		if r := cleanLookupPath(cachedRepo(m, lookup)); r != "" && !isHost(m, r) {
			todoRepos = append(todoRepos, cleanScopePath(r))
		}
	}

	// 1. Resolved Git repository scope takes precedence when both sides know their repo.
	if taskRepo != "" && len(todoRepos) > 0 {
		return slices.Contains(todoRepos, taskRepo)
	}

	// 2. Both tasks run in per-todo scratch folders: match on project + direction/origin (+ machine if set).
	if taskScratch && todoHasScratch {
		if !strings.EqualFold(strings.TrimSpace(project), strings.TrimSpace(todoProject)) {
			return false
		}
		if !sameOrigin {
			return false
		}
		if taskMachine != "" && len(todoMachines) > 0 {
			return slices.ContainsFunc(todoMachines, func(m string) bool { return sameMachine(taskMachine, m) })
		}
		return true
	}

	// 3. Both tasks name concrete non-scratch folders: require matching directory (and machine when known). A host
	//    directory on either side matches nothing; rule 4 still does not apply, since a folder was named.
	if !taskScratch && taskDir != "" && len(todoDirs) > 0 {
		for _, td := range todoDirs {
			if taskHost || td.host || td.dir != taskDir {
				continue
			}
			if taskMachine == "" || td.machine == "" || sameMachine(taskMachine, td.machine) {
				return true
			}
		}
		return false
	}

	// 4. Neither side has concrete folder/repo scope: match on project + direction/origin (+ machine if set).
	if !taskScratch && taskRepo == "" && taskDir == "" && !todoHasScratch && len(todoRepos) == 0 && len(todoDirs) == 0 {
		if !strings.EqualFold(strings.TrimSpace(project), strings.TrimSpace(todoProject)) {
			return false
		}
		if !sameOrigin {
			return false
		}
		if taskMachine != "" && len(todoMachines) > 0 {
			return slices.ContainsFunc(todoMachines, func(m string) bool { return sameMachine(taskMachine, m) })
		}
		return true
	}

	return false
}

// SameDirectoryMatch reports whether one of the active agent locations runs on the same machine and in the exact
// directory as the task, including host directories such as a home or "/". It is an identity signal, not a generic
// similarity hint; the caller still requires the same title and a running Agent.
func SameDirectoryMatch(machine, dir string, agents []Location, sameMachine func(string, string) bool) bool {
	taskMachine := strings.TrimSpace(machine)
	taskDir := cleanScopePath(dir)
	if taskMachine == "" || taskDir == "" {
		return false
	}
	for _, a := range agents {
		if a.machine == "" || !sameMachine(taskMachine, a.machine) {
			continue
		}
		if cleanScopePath(a.dir) == taskDir {
			return true
		}
	}
	return false
}

// ScopeTarget carries one execution workspace for scope-disjointness checks.
type ScopeTarget struct {
	machine  string
	flexible bool
	dir      string
	altDir   string
	repo     string
	scratch  bool
}

// NewScopeTarget constructs a ScopeTarget for scope-disjointness checks.
func NewScopeTarget(machine string, flexible bool, dir, altDir, repo string, scratch bool) ScopeTarget {
	return ScopeTarget{machine: machine, flexible: flexible, dir: dir, altDir: altDir, repo: repo, scratch: scratch}
}

// BuildLocations converts eligible entries into scope locations.
func BuildLocations(count int, at func(int) (machine, dir string, ok bool)) []Location {
	var out []Location
	for i := range count {
		if m, d, ok := at(i); ok {
			out = append(out, NewLocation(m, d))
		}
	}
	return out
}

// BuildTaskScopeTarget normalizes a task's machine, run directory, original cwd and repo into a ScopeTarget.
func BuildTaskScopeTarget(machine string, flexible bool, runDir, cwd, repo string, scratch bool,
	resolve func(machine, dir string) (string, string)) ScopeTarget {
	m, dir := resolve(machine, runDir)
	_, altDir := resolve(machine, cwd)
	if altDir == dir {
		altDir = ""
	}
	_, resolvedRepo := resolve(machine, repo)
	return NewScopeTarget(m, flexible, dir, altDir, resolvedRepo, scratch)
}

// HomeScopeResolvers returns a machine/directory normalizer and a cached-repo lookup that expand "~"
// and fold linked-home aliases (HomeReal -> Home) via proto.HomeNamed so lexically distinct aliases of
// the same directory or cached repository are compared under one canonical spelling.
func HomeScopeResolvers(
	machineInfo func(machine string) (id, home, homeReal string),
	rawCachedRepo func(machine, dir string) string,
) (resolve func(machine, dir string) (string, string), cachedRepo func(machine, dir string) string) {
	resolve = func(machine, dir string) (string, string) {
		machine, dir = strings.TrimSpace(machine), strings.TrimSpace(dir)
		if id, home, homeReal := machineInfo(machine); id != "" || home != "" || homeReal != "" {
			if id != "" {
				machine = id
			}
			if dir != "" {
				dir = proto.HomeNamed(proto.ExpandHome(dir, home), home, homeReal)
			}
		}
		return machine, dir
	}
	cachedRepo = func(machine, dir string) string {
		if rawCachedRepo == nil || strings.TrimSpace(dir) == "" {
			return ""
		}
		m, normDir := resolve(machine, dir)
		repo := rawCachedRepo(m, normDir)
		if repo == "" {
			if _, home, homeReal := machineInfo(m); home != "" && homeReal != "" {
				if alt := proto.HomeNamed(normDir, homeReal, home); alt != normDir {
					repo = rawCachedRepo(m, alt)
				}
			}
		}
		if repo == "" {
			return ""
		}
		_, normRepo := resolve(m, repo)
		return normRepo
	}
	return resolve, cachedRepo
}

// BuildTodoScopeTargets collects normalized scope targets from a to-do's non-dismissed agents, enriching
// same-machine entries with planTarget metadata and falling back to planTarget before any agent links.
func BuildTodoScopeTargets(agents int, agentAt func(int) (machine, dir string, eligible bool), planTarget *ScopeTarget,
	resolve func(machine, dir string) (string, string), sameMachine func(string, string) bool) []ScopeTarget {
	var targets []ScopeTarget
	for i := range agents {
		aMachine, aDir, ok := agentAt(i)
		if !ok {
			continue
		}
		machine, dir := resolve(aMachine, aDir)
		var altDir, repo string
		var scratch bool
		if planTarget != nil && sameMachine(machine, planTarget.machine) {
			repo = planTarget.repo
			scratch = planTarget.scratch
			if planTarget.dir != "" && planTarget.dir != dir {
				altDir = planTarget.dir
			} else if planTarget.altDir != "" && planTarget.altDir != dir {
				altDir = planTarget.altDir
			}
		}
		targets = append(targets, NewScopeTarget(machine, false, dir, altDir, repo, scratch))
	}
	if len(targets) == 0 && planTarget != nil {
		targets = append(targets, *planTarget)
	}
	return targets
}

// ScopesProvablyDisjoint reports whether task and every target in todoTargets are provably disjoint in
// machine, directory and repository scope. Any missing, relative, flexible-machine, scratch, same-machine
// host-directory or overlapping path fails closed (returns false) so the read-only scope gate remains intact
// whenever overlap cannot be ruled out.
func ScopesProvablyDisjoint(task ScopeTarget, todoTargets []ScopeTarget,
	isHost, sameMachine func(string, string) bool, cachedRepo func(string, string) string) bool {
	if len(todoTargets) == 0 {
		return false
	}
	taskMachine := strings.TrimSpace(task.machine)
	if taskMachine == "" {
		return false
	}
	taskDirRaw := cleanLookupPath(task.dir)
	taskAltDirRaw := cleanLookupPath(task.altDir)
	taskScratch := task.scratch || isScratchDir(taskDirRaw) || isScratchDir(taskAltDirRaw)
	taskRepoRaw := cleanLookupPath(task.repo)
	if taskRepoRaw == "" && !taskScratch && cachedRepo != nil {
		if taskDirRaw != "" {
			taskRepoRaw = cleanLookupPath(cachedRepo(taskMachine, taskDirRaw))
		}
		if taskRepoRaw == "" && taskAltDirRaw != "" {
			taskRepoRaw = cleanLookupPath(cachedRepo(taskMachine, taskAltDirRaw))
		}
	}

	for _, todo := range todoTargets {
		todoMachine := strings.TrimSpace(todo.machine)
		if todoMachine == "" {
			return false
		}
		if !sameMachine(taskMachine, todoMachine) {
			if task.flexible || todo.flexible {
				return false
			}
			continue
		}
		todoDirRaw := cleanLookupPath(todo.dir)
		todoAltDirRaw := cleanLookupPath(todo.altDir)
		todoScratch := todo.scratch || isScratchDir(todoDirRaw) || isScratchDir(todoAltDirRaw)
		if taskScratch || todoScratch {
			return false
		}
		todoRepoRaw := cleanLookupPath(todo.repo)
		if todoRepoRaw == "" && cachedRepo != nil {
			if todoDirRaw != "" {
				todoRepoRaw = cleanLookupPath(cachedRepo(todoMachine, todoDirRaw))
			}
			if todoRepoRaw == "" && todoAltDirRaw != "" {
				todoRepoRaw = cleanLookupPath(cachedRepo(todoMachine, todoAltDirRaw))
			}
		}

		taskPaths, ok := concreteScopePaths(taskMachine, taskDirRaw, taskAltDirRaw, taskRepoRaw, isHost)
		if !ok {
			return false
		}
		todoPaths, ok := concreteScopePaths(todoMachine, todoDirRaw, todoAltDirRaw, todoRepoRaw, isHost)
		if !ok {
			return false
		}
		for _, tp := range taskPaths {
			for _, op := range todoPaths {
				if DirsOverlap(tp, op) {
					return false
				}
			}
		}
	}
	return true
}

func concreteScopePaths(machine, dir, altDir, repo string, isHost func(string, string) bool) ([]string, bool) {
	if dir == "" || !proto.NodeAbs(dir) || isHost(machine, dir) {
		return nil, false
	}
	paths := []string{dir}
	if altDir != "" {
		if !proto.NodeAbs(altDir) || isHost(machine, altDir) {
			return nil, false
		}
		paths = append(paths, altDir)
	}
	if repo != "" {
		if !proto.NodeAbs(repo) {
			return nil, false
		}
		if !isHost(machine, repo) {
			paths = append(paths, repo)
		}
	}
	return paths, true
}
