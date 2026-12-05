package domainrules

import "strings"

// movesHint is how the lists follow code that moved between packages: it carries their lines along git's renames
// (Carried), and adds no room beyond the records a move exported.
const movesHint = "python3 scripts/test/name_freezes.py moves"

// A Move is one .go file git found renamed since the merge base: the package directory it was in there and the one
// it is in now, and the file's path there and now, all under the root.
type Move struct{ From, To, Old, New string }

// A Base is what a change is held to besides its own lists, given a merge base whose lists have landed: the counts
// there, its lists, and the files the change moved. A count may not rise above its count at the merge base, and the
// lists take no line the merge base's lack unless a move carried it, so no change grants itself room.
type Base struct {
	Measure Measure // the merge base's tree, measured with its files put back
	Lists   Lists   // the merge base's undeclared.txt, legacy_edges.txt and baseline.txt
	Moves   []Move
	Structs map[string]map[string]bool // the struct types the moved files declared there (MovedStructs)
}

// recordRule is the count a move may carry a record into although the move exported it (Base.exports).
const recordRule = "app-exported-record"

// MovedStructs is the struct types each file of moves declared in pkgs, the merge base's tree, by its path there:
// each one's name, and whether its shape was a record's (an exported name and an exported field). Base.Structs.
func MovedStructs(pkgs []*Pkg, moves []Move) (map[string]map[string]bool, error) {
	old := map[string]bool{}
	for _, m := range moves {
		old[m.Old] = true
	}
	return structs(pkgs, func(rel string) bool { return old[rel] })
}

// exports is, by group ("<group> app-exported-record"), the records the moves carried although the move exported
// them. A file renamed from one package directory to another carries as many of the records it counts now that the
// group's packages did not count at the merge base as it had struct types there that were no record (an unexported
// name, or no exported field) and that the group's packages no longer declare uncounted under that name: the types
// the move exported or renamed. A record a moved file adds beyond those, one in a file that is no rename, one whose
// original the group still declares uncounted (a copy) and one outside the moves' groups are new, and only the
// merge base holds them. The records named like a type the file had (Foo for foo) are taken first, for the messages.
func (b *Base) exports(now Measure, pkgs []*Pkg, g groups) (map[string][]string, error) {
	out := map[string][]string{}
	nowStructs, err := structs(pkgs, func(rel string) bool { return g.moved(dirOf(rel)) })
	if err != nil {
		return nil, err
	}
	counted := func(m Measure, dir, name string) bool { return m.Names[dir+" "+recordRule][name] }
	had := map[string]bool{} // "<group> <name>": a record the group's packages counted at the merge base
	for id, names := range b.Measure.Names {
		if key, rule, _ := strings.Cut(id, " "); rule == recordRule && g.moved(key) {
			for name := range names {
				had[g.of(key)+" "+name] = true
			}
		}
	}
	kept := map[string]bool{} // "<group> <name>": a struct type the group's packages declare now and do not count
	for file, names := range nowStructs {
		for name := range names {
			if dir := dirOf(file); !counted(now, dir, name) {
				kept[g.of(dir)+" "+name] = true
			}
		}
	}
	for _, m := range b.Moves {
		if m.From == m.To {
			continue
		}
		group := g.of(m.To)
		var added, freed []string
		for name := range nowStructs[m.New] {
			if counted(now, m.To, name) && !had[group+" "+name] {
				added = append(added, name)
			}
		}
		for name, record := range b.Structs[m.Old] {
			if !record && !kept[group+" "+name] {
				freed = append(freed, name)
			}
		}
		out[group+" "+recordRule] = append(out[group+" "+recordRule], paired(added, freed)...)
	}
	for _, names := range out {
		sortStrings(names)
	}
	return out, nil
}

// exportNotices says, for each group the moves carried records into although they exported them (Base.exports),
// how many and which, so that a count line that rises by them is read as carried.
func exportNotices(g groups, carried map[string][]string) []string {
	var gids []string
	for gid, names := range carried {
		if len(names) > 0 {
			gids = append(gids, gid)
		}
	}
	sortStrings(gids)
	var out []string
	for _, gid := range gids {
		group, rule, _ := strings.Cut(gid, " ")
		var keys []string
		for d, r := range g {
			if r == group {
				keys = append(keys, d)
			}
		}
		sortStrings(keys)
		n := itoa(len(carried[gid]))
		out = append(out, strings.Join(keys, ", ")+" "+rule+": "+n+" records the moves exported are carried: the "+
			"merge base declared them in the moved files with an unexported name or no exported field, so their count "+
			"and lines may rise by "+n+" ("+movesHint+" writes the lines): "+strings.Join(carried[gid], ", "))
	}
	return out
}

// paired is as many of added as there are freed, the ones named like one of freed (Foo for foo or Foo) first.
func paired(added, freed []string) []string {
	sortStrings(added)
	left := map[string]bool{}
	for _, f := range freed {
		left[f] = true
	}
	var out, rest []string
	for _, a := range added {
		f := strings.ToLower(a[:1]) + a[1:]
		if !left[f] {
			f = a
		}
		if left[f] {
			delete(left, f)
			out = append(out, a)
		} else {
			rest = append(rest, a)
		}
	}
	for _, a := range rest {
		if len(left) == 0 {
			break
		}
		for f := range left {
			delete(left, f)
			break
		}
		out = append(out, a)
	}
	return out
}

// groups is the package directories the moves connect: moved code takes its counts and its frozen names along, so the
// directories files moved between are held together. Each directory a move touches maps to its group's name, the
// least directory in it; one no move touches is in no group.
type groups map[string]string

// newGroups is the groups of moves, a file renamed within its directory left out.
func newGroups(moves []Move) groups {
	parent := map[string]string{}
	var find func(d string) string
	find = func(d string) string {
		if p, ok := parent[d]; ok && p != d {
			root := find(p)
			parent[d] = root
			return root
		}
		parent[d] = d
		return d
	}
	for _, m := range moves {
		if m.From == m.To {
			continue
		}
		a, b := find(m.From), find(m.To)
		if b < a {
			a, b = b, a
		}
		parent[b] = a
	}
	g := groups{}
	for d := range parent {
		g[d] = find(d)
	}
	return g
}

// of is the group dir is in: its name, or dir itself when no move touches it.
func (g groups) of(dir string) string {
	if r, ok := g[dir]; ok {
		return r
	}
	return dir
}

// moved says whether a move touches dir.
func (g groups) moved(dir string) bool {
	_, ok := g[dir]
	return ok
}

// edgeParts is a frozen import's package and path, "(test)" kept with the package: "internal/hub (test) imports
// internal/sessionhistory" -> "internal/hub (test)", "internal/sessionhistory".
func edgeParts(name string) (string, string) {
	pkg, path, _ := strings.Cut(name, " imports ")
	return pkg, path
}

// edgeDir is the package directory an edge's package part names, "(test)" left out.
func edgeDir(pkg string) string { return strings.TrimSuffix(pkg, " (test)") }

// edgeGroup is the edge a frozen import is, wherever its package and path moved: the groups of both.
func (g groups) edgeGroup(name string) string {
	pkg, path := edgeParts(name)
	return g.of(edgeDir(pkg)) + strings.TrimPrefix(pkg, edgeDir(pkg)) + " imports " + g.of(path)
}

// edgeMoved says whether a move touches the package or the path of a frozen import.
func (g groups) edgeMoved(name string) bool {
	pkg, path := edgeParts(name)
	return g.moved(edgeDir(pkg)) || g.moved(path)
}

// added is what the lists have that the merge base's lack and no move carried: undeclared and frozen-import names,
// allowances, and room in a count: a count line and the allowances beside it may give no more room than the merge
// base's did, the packages files moved between taken together, and the records the moves exported (carried). A line
// comes only from the change that adds a list, the day it lands; after that it is the merge base's, or it followed
// code that moved, and a count's room only falls (lower_baselines.py taking an allowance into its count keeps it the
// same).
func (b *Base) added(l Lists, g groups, carried map[string][]string) []string {
	var out []string
	for _, e := range l.Undeclared.Entries {
		if !b.carriesName(b.Lists.Undeclared, e.Name, g.of) {
			out = append(out, undeclaredFile+" line "+itoa(e.Line)+": "+e.Name+" is not on the merge base's list, and no "+
				"package on it moved there: a new package declares its layer from its first line (docs/server/"+
				"architecture.md \"Domain model\"); one that moved carries its line with "+movesHint)
		}
	}
	for _, e := range l.Edges.Entries {
		if !b.carriesName(b.Lists.Edges, e.Name, g.edgeGroup) {
			out = append(out, edgesFile+" line "+itoa(e.Line)+": "+e.Name+" is not on the merge base's list, and no "+
				"import on it moved there: change the import (the line above names its rule); one that moved carries "+
				"its line with "+movesHint)
		}
	}
	for _, e := range l.Baseline.Entries {
		if e.Allowance() && !b.allowsType(e, g) {
			out = append(out, baselineFile+" line "+itoa(e.Line)+": the allowance for "+e.Name+" ("+strings.Join(e.PRs, " ")+
				") is not on the merge base's baseline: allowances were the open PRs' the day the baseline landed, "+
				"and none is added since")
		}
	}
	return append(out, b.roomRises(l, g, carried)...)
}

// roomRises is the counts whose lines give more room than the merge base's: a count line's count plus one for each
// allowance beside it that the merge base lists (one it does not list fails on its own), summed over the packages
// files moved between, the records the moves exported (carried) added to the merge base's. Without it, a raised or
// new count line would pass wherever a base holds the count and give room wherever none does.
func (b *Base) roomRises(l Lists, g groups, carried map[string][]string) []string {
	room := func(bl Baseline, listed func(BaselineEntry) bool) (map[string]int, map[string][]BaselineEntry, []string) {
		total, lines := map[string]int{}, map[string][]BaselineEntry{}
		var order []string
		for _, e := range bl.Entries {
			n := e.Count
			if e.Allowance() {
				if !listed(e) {
					continue
				}
				n = 1
			}
			gid := g.of(e.Key) + " " + e.Rule
			if _, ok := lines[gid]; !ok {
				order = append(order, gid)
			}
			total[gid] += n
			lines[gid] = append(lines[gid], e)
		}
		return total, lines, order
	}
	now, lines, order := room(l.Baseline, func(e BaselineEntry) bool { return b.allowsType(e, g) })
	then, _, _ := room(b.Lists.Baseline, func(BaselineEntry) bool { return true })
	var out []string
	for _, gid := range order {
		exported := len(carried[gid])
		if now[gid] <= then[gid]+exported {
			continue
		}
		var at []string
		for _, e := range lines[gid] {
			at = append(at, itoa(e.Line))
		}
		_, rule, _ := strings.Cut(gid, " ")
		var keys []string
		for _, e := range lines[gid] {
			if !contains(keys, e.Key) {
				keys = append(keys, e.Key)
			}
		}
		gives := "the " + itoa(then[gid]) + " the merge base's baseline gives"
		if exported > 0 {
			gives += " and the " + itoa(exported) + " records the moves exported"
		}
		out = append(out, baselineFile+" line "+strings.Join(at, ", ")+": "+strings.Join(keys, ", ")+" "+rule+
			" gives room for "+itoa(now[gid])+", more than "+gives+": a count's line only falls, so put it back "+
			"and fix the code its count names; code that only moved here carries its lines with "+movesHint)
	}
	return out
}

// carriesName says whether the merge base's list has name, or a name in the same group (as key puts it).
func (b *Base) carriesName(list Names, name string, key func(string) string) bool {
	for _, o := range list.Entries {
		if o.Name == name || key(o.Name) == key(name) {
			return true
		}
	}
	return false
}

// allowsType says whether the merge base's baseline has allowance e, in its package or one it moved from.
func (b *Base) allowsType(e BaselineEntry, g groups) bool {
	for _, o := range b.Lists.Baseline.Entries {
		if o.Allowance() && o.Rule == e.Rule && o.Name == e.Name && g.of(o.Key) == g.of(e.Key) {
			return true
		}
	}
	return false
}

// fresh is how many of allowed (allowances whose types are in the tree, at key and rule) the merge base's baseline
// lists while the merge base's tree lacks their types: the room the PR they name takes when it lands. An allowance the
// change wrote itself gives none.
func (b *Base) fresh(allowed []BaselineEntry, g groups, keys []string) int {
	n := 0
	for _, e := range allowed {
		if !b.allowsType(e, g) {
			continue
		}
		had := false
		for _, k := range keys {
			had = had || b.Measure.Names[k+" "+e.Rule][e.Name]
		}
		if !had {
			n++
		}
	}
	return n
}

// movedRises is the failures of the groups whose counts rose: with a base, the packages files moved between are held
// together to their total at the merge base, plus the room their allowances give and the records the moves exported
// (carried), since moved code carries its count. byID and found are the counts and the findings by "<key> <rule>", for
// the lines that name what was counted; a record count's line names the records new since the merge base too.
func (b *Base) movedRises(now Measure, lists Lists, g groups, carried map[string][]string, byID map[string]Count,
	found map[string][]Finding) []string {
	type total struct {
		now, base int
		keys      []string
		allowed   []BaselineEntry
	}
	totals := map[string]*total{}
	var order []string
	at := func(id string) (*total, string) {
		key, rule, _ := strings.Cut(id, " ")
		if !g.moved(key) {
			return nil, ""
		}
		gid := g.of(key) + " " + rule
		t := totals[gid]
		if t == nil {
			t = &total{}
			totals[gid] = t
			order = append(order, gid)
		}
		if !contains(t.keys, key) {
			t.keys = append(t.keys, key)
		}
		return t, rule
	}
	for id, n := range now.Counts {
		if t, rule := at(id); t != nil && !strict(rule) {
			t.now += n
		}
	}
	for id, n := range b.Measure.Counts {
		if t, rule := at(id); t != nil && !strict(rule) {
			t.base += n
		}
	}
	for _, e := range lists.Baseline.Entries {
		if t, _ := at(e.ID()); t != nil && e.Allowance() && now.Names[e.ID()][e.Name] {
			t.allowed = append(t.allowed, e)
		}
	}
	sortStrings(order)
	var out []string
	for _, gid := range order {
		t := totals[gid]
		_, rule, _ := strings.Cut(gid, " ")
		exported := carried[gid]
		top := t.base + b.fresh(t.allowed, g, t.keys) + len(exported)
		if t.now <= top {
			continue
		}
		sortStrings(t.keys)
		var counted []string
		var pos string
		for _, k := range t.keys {
			id := k + " " + rule
			if c, ok := byID[id]; ok {
				if pos == "" {
					pos = c.Pos.Filename
				}
				counted = append(counted, c.Names...)
			}
			for _, f := range found[id] {
				out = append(out, f.String())
			}
		}
		keys := strings.Join(t.keys, ", ")
		over, above := itoa(top)+" together", "their "+itoa(top)+" at the merge base"
		if len(exported) > 0 {
			over = itoa(top) + " together: " + itoa(top-len(exported)) + " at the merge base and " +
				itoa(len(exported)) + " records the moves exported"
			above = "their " + itoa(top-len(exported)) + " at the merge base and the " + itoa(len(exported)) +
				" records the moves exported (" + strings.Join(exported, ", ") + ")"
		}
		if pos != "" {
			line := pos + ":1: " + message(rule, keys+" add "+countWhat(rule)+" (count "+itoa(t.now)+" > "+over+")") +
				". Counted: " + strings.Join(counted, ", ") + "."
			if fresh := b.recordsAdded(now, t.keys, exported); rule == recordRule && len(fresh) > 0 {
				line += " New since the merge base, and no move exported them: " + strings.Join(fresh, ", ") + "."
			}
			out = append(out, line)
		}
		out = append(out, keys+" "+rule+": "+itoa(t.now)+" now together, above "+above+": code that moves carries "+
			"its count, and the packages it moved between are held together, so the count only falls; fix the code "+
			"the lines above name")
	}
	return out
}

// recordsAdded is the records keys' packages count now that none of them counted at the merge base and that are not
// among exported, sorted.
func (b *Base) recordsAdded(now Measure, keys, exported []string) []string {
	var out []string
	for _, k := range keys {
		for name := range now.Names[k+" "+recordRule] {
			had := contains(exported, name) || contains(out, name)
			for _, o := range keys {
				had = had || b.Measure.Names[o+" "+recordRule][name]
			}
			if !had {
				out = append(out, name)
			}
		}
	}
	sortStrings(out)
	return out
}

// ListTexts is the text of the three lists under archguard/testdata/domain_layers.
type ListTexts struct{ Undeclared, Edges, Baseline string }

// Carried is the lists' texts with what moved carried along (python3 scripts/test/name_freezes.py moves, from git's
// renames since the merge base, base.Moves). In each group of directories the moves connect: undeclared.txt lists the
// group's packages that declare no layer, if it listed one of the group's before; legacy_edges.txt holds the group's
// frozen imports under their names now, if it held them before; and baseline.txt's count lines become the group's
// counts now, if its lines held them all before, with the records the moves exported (Base.exports), the allowances
// whose types are in the tree taken in, and a waiting allowance of a package that is gone moves to the package most
// of its files went to. It adds no other room: a group whose counts rose beyond that keeps its lines, and the check
// fails on it.
func Carried(t ListTexts, l Lists, findings []Finding, counts []Count, pkgs []*Pkg, base *Base) (ListTexts, error) {
	moves := base.Moves
	g := newGroups(moves)
	now := Measured(findings, counts)
	exported, err := base.exports(now, pkgs, g)
	if err != nil {
		return t, err
	}
	exists, bare := map[string]bool{}, map[string]bool{}
	for _, p := range pkgs {
		exists[p.Rel] = true
		if p.Layer == "" && len(p.declared) == 0 {
			bare[p.Rel] = true
		}
	}

	// undeclared.txt: the packages of a group it froze that declare no layer now.
	frozen := map[string]bool{}
	listed := map[string]bool{}
	for _, e := range l.Undeclared.Entries {
		listed[e.Name] = true
		if len(e.PRs) == 0 && g.moved(e.Name) {
			frozen[g.of(e.Name)] = true
		}
	}
	drop, add := map[string]bool{}, map[string]bool{}
	for _, e := range l.Undeclared.Entries {
		if len(e.PRs) == 0 && frozen[g.of(e.Name)] && !bare[e.Name] {
			drop[e.Name] = true
		}
	}
	for d := range bare {
		if g.moved(d) && frozen[g.of(d)] && !listed[d] {
			add[d] = true
		}
	}
	out := t
	out.Undeclared = renamed(t.Undeclared, l.Undeclared, drop, add)

	// legacy_edges.txt: the imports that happen now in place of a frozen one that moved.
	happening := map[string]bool{}
	for _, f := range findings {
		if f.Edge != "" && f.Rule != "layer-declared" {
			happening[f.Edge] = true
		}
	}
	carried := map[string]bool{}
	listed = map[string]bool{}
	for _, e := range l.Edges.Entries {
		listed[e.Name] = true
		if g.edgeMoved(e.Name) {
			carried[g.edgeGroup(e.Name)] = true
		}
	}
	drop, add = map[string]bool{}, map[string]bool{}
	for _, e := range l.Edges.Entries {
		if g.edgeMoved(e.Name) && !happening[e.Name] {
			drop[e.Name] = true
		}
	}
	for name := range happening {
		if !listed[name] && carried[g.edgeGroup(name)] {
			add[name] = true
		}
	}
	out.Edges = renamed(t.Edges, l.Edges, drop, add)

	out.Baseline = carriedBaseline(t.Baseline, l.Baseline, now, g, exists, moves, exported)
	return out, nil
}

// carriedBaseline is Carried on baseline.txt: see there.
func carriedBaseline(text string, b Baseline, now Measure, g groups, exists map[string]bool, moves []Move,
	carried map[string][]string) string {
	type total struct {
		lines, now int
		allowed    []BaselineEntry
	}
	totals := map[string]*total{}
	for _, e := range b.Entries {
		if !g.moved(e.Key) {
			continue
		}
		gid := g.of(e.Key) + " " + e.Rule
		if totals[gid] == nil {
			totals[gid] = &total{}
		}
		switch {
		case !e.Allowance():
			totals[gid].lines += e.Count
		case inGroup(now, g, e):
			totals[gid].allowed = append(totals[gid].allowed, e)
		}
	}
	for id, n := range now.Counts {
		key, rule, _ := strings.Cut(id, " ")
		if t := totals[g.of(key)+" "+rule]; t != nil && g.moved(key) {
			t.now += n
		}
	}
	// where[d] is the directory most of d's moved files went to.
	went := map[string]map[string]int{}
	for _, m := range moves {
		if m.From != m.To {
			if went[m.From] == nil {
				went[m.From] = map[string]int{}
			}
			went[m.From][m.To]++
		}
	}
	where := func(d string) string {
		best, most := d, 0
		for to, n := range went[d] {
			if n > most || n == most && to < best {
				best, most = to, n
			}
		}
		return best
	}
	carries := func(e BaselineEntry) bool {
		gid := g.of(e.Key) + " " + e.Rule
		t := totals[gid]
		return t != nil && g.moved(e.Key) && t.now <= t.lines+len(t.allowed)+len(carried[gid])
	}
	var kept []BaselineEntry
	for _, e := range b.Entries {
		switch {
		case !carries(e):
			kept = append(kept, e)
		case e.Allowance() && !inGroup(now, g, e):
			if !exists[e.Key] {
				e.Key = where(e.Key)
			}
			kept = append(kept, e)
		}
	}
	for id, n := range now.Counts {
		key, rule, _ := strings.Cut(id, " ")
		if n > 0 && g.moved(key) && carries(BaselineEntry{Key: key, Rule: rule}) {
			kept = append(kept, BaselineEntry{Key: key, Rule: rule, Count: n})
		}
	}
	return composeBaseline(text, kept)
}

// inGroup says whether an allowance's type is in any package of its group now.
func inGroup(now Measure, g groups, e BaselineEntry) bool {
	for id, names := range now.Names {
		key, rule, _ := strings.Cut(id, " ")
		if rule == e.Rule && g.of(key) == g.of(e.Key) && names[e.Name] {
			return true
		}
	}
	return false
}

// renamed is a freeze list's text with the names in drop taken out and those in add put among the names it had when
// it was frozen, sorted; its comments and pending entries stay where they are.
func renamed(text string, n Names, drop, add map[string]bool) string {
	if len(drop) == 0 && len(add) == 0 {
		return text
	}
	var names []string
	frozen := map[int]bool{} // the lines of the names it had when it was frozen
	for _, e := range n.Entries {
		if len(e.PRs) > 0 {
			continue
		}
		frozen[e.Line] = true
		if !drop[e.Name] {
			names = append(names, e.Name)
		}
	}
	for name := range add {
		names = append(names, name)
	}
	sortStrings(names)
	lines := strings.Split(text, "\n")
	// The names go where the first frozen one was; with none, before the first entry or at the end.
	at := -1
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if frozen[i+1] || at < 0 && t != "" && !strings.HasPrefix(t, "#") {
			at = i
			break
		}
	}
	if at < 0 {
		at = len(lines)
		if at > 0 && lines[at-1] == "" {
			at-- // the newline the text ends with
		}
	}
	var out []string
	for i, line := range lines {
		if i == at {
			out = append(out, names...)
		}
		if !frozen[i+1] {
			out = append(out, line)
		}
	}
	if at == len(lines) {
		out = append(out, names...)
	}
	return strings.Join(out, "\n")
}

// Moves is the package moves among git's renames, each {from, to} as paths under the root: the .go files Load reads,
// as the directory each left and the one it is in now, and the file's paths.
func Moves(renames [][2]string) []Move {
	var out []Move
	for _, r := range renames {
		from, to := r[0], r[1]
		if strings.HasSuffix(from, ".go") && strings.HasSuffix(to, ".go") && !skipped(from) && !skipped(to) {
			out = append(out, Move{From: dirOf(from), To: dirOf(to), Old: from, New: to})
		}
	}
	return out
}
