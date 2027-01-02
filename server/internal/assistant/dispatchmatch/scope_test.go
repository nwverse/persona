package dispatchmatch

import (
	"path"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestDirsOverlapCrossPlatform(t *testing.T) {
	cases := []struct {
		name string
		a, b string
		want bool
	}{
		{name: "posix equal", a: "/code/app", b: "/code/app", want: true},
		{name: "posix trailing slash", a: "/code/app/", b: "/code/app", want: true},
		{name: "posix nested", a: "/code/app", b: "/code/app/sub", want: true},
		{name: "posix uncleaned dotdot", a: "/code/app/sub/..", b: "/code/app", want: true},
		{name: "posix dotdot avoids false sibling overlap", a: "/code/app/../other", b: "/code/app", want: false},
		{name: "posix double slash", a: "/code//app/sub", b: "/code/app", want: true},
		{name: "posix root and child", a: "/", b: "/code/app", want: true},
		{name: "posix sibling prefix", a: "/code/app", b: "/code/app2", want: false},
		{name: "windows backslash nested", a: `C:\code\app`, b: `C:\code\app\sub`, want: true},
		{name: "windows trailing backslash", a: `C:\code\app\`, b: `C:\code\app`, want: true},
		{name: "windows mixed slash and case", a: `C:\Code\App`, b: `c:/code/app/sub`, want: true},
		{name: "windows dotdot", a: `C:\code\app\sub\..`, b: `c:\code\app`, want: true},
		{name: "windows sibling prefix", a: `C:\code\app`, b: `C:\code\app2`, want: false},
		{name: "windows different drives", a: `C:\code\app`, b: `D:\code\app`, want: false},
		{name: "windows drive root and child", a: `C:\`, b: `c:\code\app`, want: true},
		{name: "windows unc nested and case", a: `\\server\share\repo`, b: `\\SERVER\SHARE\repo\sub`, want: true},
		{name: "windows unc share sibling", a: `\\server\share`, b: `\\server\share2`, want: false},
		{name: "windows vs posix", a: `C:\code\app`, b: `/code/app`, want: false},
		{name: "empty path", a: "", b: `C:\code\app`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DirsOverlap(tc.a, tc.b); got != tc.want {
				t.Fatalf("DirsOverlap(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
			if got := DirsOverlap(tc.b, tc.a); got != tc.want {
				t.Fatalf("DirsOverlap(%q, %q) = %v, want %v (symmetry)", tc.b, tc.a, got, tc.want)
			}
		})
	}
}

func TestEffectiveScopeMatchesWindowsCrossPlatform(t *testing.T) {
	isHost := func(_, dir string) bool { return HostDir(dir, `C:\Users\Alice`, "") }
	sameMachine := func(a, b string) bool { return a == b }
	noRepo := func(_, _ string) string { return "" }

	t.Run("windows slash and trailing separator variants match", func(t *testing.T) {
		agents := []Location{NewLocation("win1", `C:\Users\Alice\Repo\`)}
		if !EffectiveScopeMatches("win1", `c:/users/alice/repo/sub/..`, "", "", "", false, true, agents, isHost, sameMachine, noRepo) {
			t.Fatal("expected Windows directory variants to match")
		}
	})

	t.Run("windows UNC variants match", func(t *testing.T) {
		agents := []Location{NewLocation("win1", `\\fileserver\team\repo\`)}
		if !EffectiveScopeMatches("win1", `\\FILESERVER\Team\repo\sub\..`, "", "", "", false, true, agents, isHost, sameMachine, noRepo) {
			t.Fatal("expected Windows UNC directory variants to match")
		}
	})

	t.Run("cachedRepo lookup preserves NodeClean casing for Windows paths", func(t *testing.T) {
		// Mirrors planproposal.TaskDirCacheKey which keys on proto.NodeClean(dir).
		cache := map[string]string{
			"win1\x00" + proto.NodeClean(`C:\Users\Alice\Repo\sub`): `C:\Users\Alice\Repo`,
			"win1\x00" + proto.NodeClean(`C:\Users\Alice\Repo`):     `C:\Users\Alice\Repo`,
		}
		cachedRepo := func(machine, dir string) string {
			return cache[machine+"\x00"+proto.NodeClean(dir)]
		}
		agents := []Location{NewLocation("win1", `C:\Users\Alice\Repo\sub\`)}
		if !EffectiveScopeMatches("win1", `C:\Users\Alice\Repo`, "", "", "", false, true, agents, isHost, sameMachine, cachedRepo) {
			t.Fatal("expected Windows repo cache lookup to preserve original casing and match")
		}
	})

	t.Run("mixed-case Windows scratch folder matches scratch rule", func(t *testing.T) {
		agents := []Location{NewLocation("win1", `C:/Users/Alice/.persona/Scratch/todo_123`)}
		if !EffectiveScopeMatches("win1", `C:\Users\Alice\.persona\SCRATCH\todo_456`, "", "proj", "proj", false, true, agents, isHost, sameMachine, noRepo) {
			t.Fatal("expected mixed-case Windows scratch folders to match on project + origin")
		}
	})

	t.Run("worker matches across Windows slash and trailing separator variants", func(t *testing.T) {
		a := NewWorker("parent", "win1", `C:\Users\Alice\Repo\`, "proj").WithBrief("Fix", "Do it", "", nil)
		b := NewWorker("parent", "win1", `c:/users/alice/repo/sub/..`, "proj").WithBrief("Fix", "Do it", "", nil)
		if ids := UniqueCoverage([]Worker{a}, map[string]Worker{"todo_1": b}); len(ids) != 1 || ids[0] != "todo_1" {
			t.Fatalf("UniqueCoverage = %v, want [todo_1]", ids)
		}
	})
}

func TestRapidDispatchMatchPathNormalization(t *testing.T) {
	segGen := rapid.StringMatching(`[A-Za-z0-9_-]{1,6}`)
	rapid.Check(t, func(rt *rapid.T) {
		depth := rapid.IntRange(1, 3).Draw(rt, "depth")
		segs := make([]string, depth)
		for i := range segs {
			segs[i] = segGen.Draw(rt, "seg")
		}
		extra := segGen.Draw(rt, "extra")

		if rapid.Bool().Draw(rt, "windows") {
			drive := rapid.SampledFrom([]string{"C", "c", "D", "d"}).Draw(rt, "drive")
			a := drive + `:\` + strings.Join(segs, `\`) + `\`
			b := strings.ToLower(drive) + `:/` + strings.ToUpper(strings.Join(segs, `/`)) + `/tmp/..`
			child := drive + `:\` + strings.Join(segs, `\`) + `\` + extra
			sibling := drive + `:\` + strings.Join(segs, `\`) + "x"

			if cleanScopePath(a) != cleanScopePath(b) {
				rt.Fatalf("cleanScopePath(%q) = %q != cleanScopePath(%q) = %q", a, cleanScopePath(a), b, cleanScopePath(b))
			}
			if !DirsOverlap(a, b) || !DirsOverlap(a, child) || !DirsOverlap(child, b) {
				rt.Fatalf("expected overlap among %q, %q, %q", a, b, child)
			}
			if DirsOverlap(a, sibling) {
				rt.Fatalf("unexpected overlap between %q and sibling %q", a, sibling)
			}
			return
		}

		base := "/" + path.Join(segs...)
		noisy := "//" + strings.Join(segs, "//") + "/tmp/../"
		child := base + "/" + extra
		sibling := base + "x"
		if cleanScopePath(base) != cleanScopePath(noisy) {
			rt.Fatalf("cleanScopePath(%q) != cleanScopePath(%q)", base, noisy)
		}
		if !DirsOverlap(base, noisy) || !DirsOverlap(base, child) || !DirsOverlap(child, noisy) {
			rt.Fatalf("expected overlap among %q, %q, %q", base, noisy, child)
		}
		if DirsOverlap(base, sibling) {
			rt.Fatalf("unexpected overlap between %q and sibling %q", base, sibling)
		}
	})
}

func TestScopesProvablyDisjoint(t *testing.T) {
	isHost := func(_, dir string) bool { return HostDir(dir, "/home/alice", "") }
	sameMachine := func(a, b string) bool { return strings.EqualFold(a, b) }
	repos := map[string]string{
		"box-a\x00/code/app-wt1": "/code/app",
		"box-a\x00/code/app-wt2": "/code/app",
	}
	cachedRepo := func(machine, dir string) string { return repos[machine+"\x00"+dir] }

	cases := []struct {
		name string
		task ScopeTarget
		todo []ScopeTarget
		want bool
	}{
		{
			name: "different fixed machines even with readonly host dir",
			task: NewScopeTarget("box-b", false, "/code/repo-b", "", "/code/repo-b", false),
			todo: []ScopeTarget{NewScopeTarget("box-a", false, "/home/alice", "", "", false)},
			want: true,
		},
		{
			name: "flexible task machine fails closed across machines",
			task: NewScopeTarget("box-b", true, "/code/repo-b", "", "", false),
			todo: []ScopeTarget{NewScopeTarget("box-a", false, "/home/alice", "", "", false)},
			want: false,
		},
		{
			name: "same machine different concrete repos are disjoint",
			task: NewScopeTarget("box-a", false, "/code/repo-b", "", "/code/repo-b", false),
			todo: []ScopeTarget{NewScopeTarget("box-a", false, "/code/repo-a", "", "/code/repo-a", false)},
			want: true,
		},
		{
			name: "same machine same directory overlaps",
			task: NewScopeTarget("box-a", false, "/code/repo-a", "", "", false),
			todo: []ScopeTarget{NewScopeTarget("box-a", false, "/code/repo-a", "", "", false)},
			want: false,
		},
		{
			name: "same machine nested directory overlaps",
			task: NewScopeTarget("box-a", false, "/code/repo-a/sub", "", "", false),
			todo: []ScopeTarget{NewScopeTarget("box-a", false, "/code/repo-a", "", "", false)},
			want: false,
		},
		{
			name: "same machine same repo different worktrees via cache overlaps",
			task: NewScopeTarget("box-a", false, "/code/app-wt2", "", "", false),
			todo: []ScopeTarget{NewScopeTarget("box-a", false, "/code/app-wt1", "", "", false)},
			want: false,
		},
		{
			name: "same machine worktree and main checkout overlaps via task repo",
			task: NewScopeTarget("box-a", false, "/worktrees/app-fix", "", "/code/app", false),
			todo: []ScopeTarget{NewScopeTarget("box-a", false, "/code/app", "", "", false)},
			want: false,
		},
		{
			name: "same machine host dir on readonly todo fails closed",
			task: NewScopeTarget("box-a", false, "/work/code/repo-b", "", "", false),
			todo: []ScopeTarget{NewScopeTarget("box-a", false, "/home/alice", "", "", false)},
			want: false,
		},
		{
			name: "same machine scratch workspace fails closed",
			task: NewScopeTarget("box-a", false, "/code/repo-b", "", "", false),
			todo: []ScopeTarget{NewScopeTarget("box-a", false, "/home/alice/.persona/scratch/todo_1", "", "", true)},
			want: false,
		},
		{
			name: "empty task machine fails closed",
			task: NewScopeTarget("", false, "/code/repo-b", "", "", false),
			todo: []ScopeTarget{NewScopeTarget("box-a", false, "/code/repo-a", "", "", false)},
			want: false,
		},
		{
			name: "empty todo targets fails closed",
			task: NewScopeTarget("box-b", false, "/code/repo-b", "", "", false),
			todo: nil,
			want: false,
		},
		{
			name: "relative path on same machine fails closed",
			task: NewScopeTarget("box-a", false, "repo-b", "", "", false),
			todo: []ScopeTarget{NewScopeTarget("box-a", false, "/code/repo-a", "", "", false)},
			want: false,
		},
		{
			name: "multi-target todo fails if any target overlaps",
			task: NewScopeTarget("box-b", false, "/code/repo-b", "", "", false),
			todo: []ScopeTarget{
				NewScopeTarget("box-a", false, "/home/alice", "", "", false),
				NewScopeTarget("box-b", false, "/code/repo-b/sub", "", "", false),
			},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ScopesProvablyDisjoint(tc.task, tc.todo, isHost, sameMachine, cachedRepo); got != tc.want {
				t.Fatalf("ScopesProvablyDisjoint() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestScopesProvablyDisjointLinkedHomeAliasRegression retains the linked-home alias failure example:
// Home=/home/me with HomeReal=/data/home/me must fold /data/home/me/notes and /home/me/notes (and
// cached repository paths under either spelling) to the same canonical path so they are never disjoint.
func TestScopesProvablyDisjointLinkedHomeAliasRegression(t *testing.T) {
	isHost := func(_, dir string) bool { return HostDir(dir, "/home/me", "/data/home/me") }
	sameMachine := func(a, b string) bool { return strings.EqualFold(a, b) }
	machineInfo := func(machine string) (string, string, string) {
		if strings.EqualFold(machine, "box-a") || strings.EqualFold(machine, "Box A") {
			return "box-a", "/home/me", "/data/home/me"
		}
		return machine, "", ""
	}
	rawCache := map[string]string{
		"box-a\x00/data/home/me/app-wt1": "/data/home/me/app",
		"box-a\x00/home/me/app-wt2":      "/home/me/app",
	}
	resolve, cachedRepo := HomeScopeResolvers(machineInfo, func(machine, dir string) string {
		return rawCache[machine+"\x00"+dir]
	})

	t.Run("same non-git dir via Home and HomeReal aliases", func(t *testing.T) {
		task := BuildTaskScopeTarget("box-a", false, "/home/me/notes", "/home/me/notes", "", false, resolve)
		todo := BuildTodoScopeTargets(1, func(int) (string, string, bool) {
			return "Box A", "/data/home/me/notes", true
		}, nil, resolve, sameMachine)
		if ScopesProvablyDisjoint(task, todo, isHost, sameMachine, cachedRepo) {
			t.Fatal("linked-home alias of the same directory was falsely reported disjoint")
		}
	})

	t.Run("cached repo keyed under HomeReal matches Home spelling", func(t *testing.T) {
		task := BuildTaskScopeTarget("box-a", false, "/home/me/app-wt2", "/home/me/app-wt2", "", false, resolve)
		todo := BuildTodoScopeTargets(1, func(int) (string, string, bool) {
			return "box-a", "/data/home/me/app-wt1", true
		}, nil, resolve, sameMachine)
		if ScopesProvablyDisjoint(task, todo, isHost, sameMachine, cachedRepo) {
			t.Fatal("worktrees sharing a cached repo across linked-home aliases were falsely reported disjoint")
		}
	})

	t.Run("distinct sibling repos under linked-home aliases remain disjoint", func(t *testing.T) {
		task := BuildTaskScopeTarget("box-a", false, "/home/me/repo-b", "/home/me/repo-b", "", false, resolve)
		todo := BuildTodoScopeTargets(1, func(int) (string, string, bool) {
			return "box-a", "/data/home/me/repo-a", true
		}, nil, resolve, sameMachine)
		if !ScopesProvablyDisjoint(task, todo, isHost, sameMachine, cachedRepo) {
			t.Fatal("distinct sibling directories under linked-home aliases should be disjoint")
		}
	})
}

func TestRapidScopesProvablyDisjointInvariants(t *testing.T) {
	segGen := rapid.StringMatching(`[a-z0-9][a-z0-9_-]{0,6}`)
	rapid.Check(t, func(rt *rapid.T) {
		win := rapid.Bool().Draw(rt, "windows")
		var home, homeReal, root string
		if win {
			home, homeReal, root = `C:\Users\Alice`, `D:\Data\Users\Alice`, `C:\Work`
		} else {
			home, homeReal, root = "/home/alice", "/data/home/alice", "/work"
		}
		isHost := func(_, dir string) bool { return HostDir(dir, home, homeReal) }
		sameMachine := func(a, b string) bool { return strings.EqualFold(a, b) }
		machineInfo := func(machine string) (string, string, string) {
			switch strings.ToLower(strings.TrimSpace(machine)) {
			case "box-a", "alias-a":
				return "box-a", home, homeReal
			case "box-b", "alias-b":
				return "box-b", home, homeReal
			default:
				return machine, "", ""
			}
		}

		join := func(base string, parts ...string) string {
			if win {
				out := base
				for _, p := range parts {
					out = proto.NodeJoin(out, p)
				}
				return out
			}
			return path.Join(append([]string{base}, parts...)...)
		}
		spell := func(rel ...string) string {
			mode := rapid.IntRange(0, 2).Draw(rt, "spelling")
			switch mode {
			case 0:
				return join(home, rel...)
			case 1:
				return join(homeReal, rel...)
			default:
				if win {
					return `~\` + strings.Join(rel, `\`)
				}
				return "~/" + strings.Join(rel, "/")
			}
		}

		dirSeg := segGen.Draw(rt, "dirSeg")
		childSeg := segGen.Draw(rt, "childSeg")
		siblingSeg := segGen.Draw(rt, "siblingSeg")
		machineA := rapid.SampledFrom([]string{"box-a", "alias-a"}).Draw(rt, "machineA")
		machineA2 := rapid.SampledFrom([]string{"box-a", "alias-a"}).Draw(rt, "machineA2")
		machineB := rapid.SampledFrom([]string{"box-b", "alias-b"}).Draw(rt, "machineB")

		// 1. Overlapping same-machine directories (same or nested, across ~ / Home / HomeReal / alias) are NEVER disjoint.
		rawCache := map[string]string{}
		resolve, cachedRepo := HomeScopeResolvers(machineInfo, func(m, d string) string { return rawCache[m+"\x00"+d] })
		dirTodo := spell("proj", dirSeg)
		var dirTask string
		if rapid.Bool().Draw(rt, "nested") {
			dirTask = spell("proj", dirSeg, childSeg)
		} else {
			dirTask = spell("proj", dirSeg)
		}
		taskOverlap := BuildTaskScopeTarget(machineA, false, dirTask, dirTask, "", false, resolve)
		todoOverlap := BuildTodoScopeTargets(1, func(int) (string, string, bool) {
			return machineA2, dirTodo, true
		}, nil, resolve, sameMachine)
		if ScopesProvablyDisjoint(taskOverlap, todoOverlap, isHost, sameMachine, cachedRepo) {
			rt.Fatalf("overlapping paths %q and %q on same machine reported disjoint", dirTask, dirTodo)
		}

		// 2. Distinct worktrees sharing a cached repository (even keyed under HomeReal) are NEVER disjoint.
		wt1 := join(homeReal, "wt", dirSeg+"-1")
		wt2 := join(home, "wt", dirSeg+"-2")
		repoRaw := spell("repos", dirSeg)
		rawCache["box-a\x00"+wt1] = repoRaw
		rawCache["box-a\x00"+wt2] = join(home, "repos", dirSeg)
		taskWT := BuildTaskScopeTarget(machineA, false, wt2, wt2, "", false, resolve)
		todoWT := BuildTodoScopeTargets(1, func(int) (string, string, bool) {
			return machineA2, wt1, true
		}, nil, resolve, sameMachine)
		if ScopesProvablyDisjoint(taskWT, todoWT, isHost, sameMachine, cachedRepo) {
			rt.Fatalf("shared-repo worktrees %q and %q (repo %q) reported disjoint", wt2, wt1, repoRaw)
		}

		// 3. Multi-target to-do containing any overlapping target is NEVER disjoint, even alongside a disjoint machine.
		todoMixed := []ScopeTarget{
			BuildTaskScopeTarget(machineB, false, join(root, "other"), "", "", false, resolve),
			todoOverlap[0],
		}
		if ScopesProvablyDisjoint(taskOverlap, todoMixed, isHost, sameMachine, cachedRepo) {
			rt.Fatalf("multi-target todo with overlapping entry reported disjoint")
		}

		// 4. Flexible machine across different machines ALWAYS fails closed; fixed distinct machines ARE disjoint.
		taskFlex := BuildTaskScopeTarget(machineB, true, join(root, dirSeg), "", "", false, resolve)
		if ScopesProvablyDisjoint(taskFlex, todoOverlap, isHost, sameMachine, cachedRepo) {
			rt.Fatalf("flexible task machine reported disjoint across machines")
		}
		taskFixedOther := BuildTaskScopeTarget(machineB, false, join(root, dirSeg), "", "", false, resolve)
		if !ScopesProvablyDisjoint(taskFixedOther, todoOverlap, isHost, sameMachine, cachedRepo) {
			rt.Fatalf("distinct fixed machines (%q vs %q) should be disjoint", machineB, machineA2)
		}

		// 5. Same-machine host directory ALWAYS fails closed.
		hostDir := rapid.SampledFrom([]string{home, homeReal, "~"}).Draw(rt, "hostDir")
		todoHost := BuildTodoScopeTargets(1, func(int) (string, string, bool) {
			return machineA2, hostDir, true
		}, nil, resolve, sameMachine)
		taskConcrete := BuildTaskScopeTarget(machineA, false, join(root, "sib-"+siblingSeg), "", "", false, resolve)
		if ScopesProvablyDisjoint(taskConcrete, todoHost, isHost, sameMachine, cachedRepo) {
			rt.Fatalf("same-machine host directory %q reported disjoint from %q", hostDir, join(root, "sib-"+siblingSeg))
		}

		// 6. Distinct concrete sibling directories on the same machine ARE disjoint across Home/HomeReal spellings.
		sibA := spell("sib-a", dirSeg)
		sibB := spell("sib-b", siblingSeg)
		taskSib := BuildTaskScopeTarget(machineA, false, sibB, "", "", false, resolve)
		todoSib := BuildTodoScopeTargets(1, func(int) (string, string, bool) {
			return machineA2, sibA, true
		}, nil, resolve, sameMachine)
		if !ScopesProvablyDisjoint(taskSib, todoSib, isHost, sameMachine, cachedRepo) {
			rt.Fatalf("distinct sibling dirs %q and %q should be disjoint", sibB, sibA)
		}
	})
}
