package sessionlist

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Invariants tested by TestRapidBotHomesCountsPartition and TestRapidBotHomesIncrementalMutations (#42034):
//
//  1. Additive partition across every dimension and filter: for any set of sessions S (mixing bot Home Chats,
//     non-home bot chats, ordinary sessions, folded children, subagents, hidden/private/assistant rows) and any
//     Options filter, Counts(S) == Counts(S \ botHomes) + Counts(S).BotHomes on Total, Machine,
//     ActiveAgentsByMachine, Project, Group, State, PaneSource, Todo, BackgroundWaiting, JustFinished,
//     BackgroundUnread and AgentIntroducedUnread, and Counts(S).BotHomes equals Counts(S ∩ botHomes) (without
//     Revision or nested BotHomes).
//  2. Omission when zero: whenever zero matched items are bot Home Chats, Counts.BotHomes is nil and `"bot_homes"`
//     is absent from marshaled JSON. Whenever non-nil, `"bot_homes"` carries no `"revision"` and no nested
//     `"bot_homes"`.
//  3. Incremental index maintenance: random sequences of Replace mutations (adding, flipping BotHome, changing
//     states/machines/groups, removing) keep the incrementally maintained unfiltered counts identical to a freshly
//     built index, including clearing BotHomes to nil when the last bot Home Chat leaves.
//  4. Frozen cursors and OwnCounts: cursor snapshots stay detached from later bot Home Chat changes, and OwnCounts
//     over any machine subset satisfies the same additive partition and zero-omission rules.

type rapidBotSpec struct {
	id, machine, project, group, state, source, provider, pane, todo, root, rootMachine, foldedState string
	bgWaiting, justFinished, bgUnread, agentIntro, private, hidden, assistant, subagent, botHome     bool
	updated                                                                                          time.Time
}

func (s rapidBotSpec) item() Item {
	var fold *Fold
	if s.root != "" || s.todo != "" || s.foldedState != "" || s.bgUnread || s.botHome {
		st := s.foldedState
		if st == "" {
			st = s.state
		}
		fold = &Fold{
			Root:              s.root,
			RootMachine:       s.rootMachine,
			State:             st,
			Todo:              s.todo,
			BackgroundWaiting: s.bgWaiting && st == "working",
			BackgroundUnread:  s.bgUnread,
			BotHome:           s.botHome,
		}
	}
	return Item{
		ID:                s.id,
		Machine:           s.machine,
		Project:           s.project,
		Group:             s.group,
		State:             s.state,
		Source:            s.source,
		Provider:          s.provider,
		PaneSource:        s.pane,
		BackgroundWaiting: s.bgWaiting,
		JustFinished:      s.justFinished,
		Private:           s.private,
		HiddenByDirectory: s.hidden,
		Assistant:         s.assistant,
		Subagent:          s.subagent,
		AgentIntroduced:   s.agentIntro,
		Fold:              fold,
		UpdatedAt:         s.updated,
		SearchText:        fmt.Sprintf("%s %s %s", s.id, s.machine, s.group),
		Full:              rapidRow{ID: s.id, Title: s.id},
		Summary:           rapidRow{ID: s.id, Title: s.id},
	}
}

func drawRapidBotSpec(rt *rapid.T, idx int) rapidBotSpec {
	states := []string{"working", "idle", "needs_you", "unread", "offline"}
	state := rapid.SampledFrom(states).Draw(rt, fmt.Sprintf("state_%d", idx))
	machine := rapid.SampledFrom([]string{"m1", "m2", "m3"}).Draw(rt, fmt.Sprintf("machine_%d", idx))
	root := ""
	rootMachine := ""
	if idx > 0 && rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("folded_%d", idx)) == 0 {
		root = fmt.Sprintf("s%d", rapid.IntRange(0, idx-1).Draw(rt, fmt.Sprintf("root_%d", idx)))
		if rapid.Bool().Draw(rt, fmt.Sprintf("cross_%d", idx)) {
			rootMachine = rapid.SampledFrom([]string{"m1", "m2", "m3"}).Draw(rt, fmt.Sprintf("rootm_%d", idx))
		}
	}
	foldedState := ""
	if root == "" && rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("fstate_on_%d", idx)) == 0 {
		foldedState = rapid.SampledFrom(states).Draw(rt, fmt.Sprintf("fstate_%d", idx))
	}
	bgWaiting := state == "working" && rapid.Bool().Draw(rt, fmt.Sprintf("bgw_%d", idx))
	justFinished := state == "idle" && rapid.Bool().Draw(rt, fmt.Sprintf("jf_%d", idx))
	bgUnread := state == "unread" && rapid.Bool().Draw(rt, fmt.Sprintf("bgu_%d", idx))
	agentIntro := rapid.Bool().Draw(rt, fmt.Sprintf("ai_%d", idx))
	botHome := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("bh_%d", idx)) == 0
	return rapidBotSpec{
		id:           ListID(machine, fmt.Sprintf("s%d", idx)),
		machine:      machine,
		project:      rapid.SampledFrom([]string{"", "/repo/a", "/repo/b"}).Draw(rt, fmt.Sprintf("proj_%d", idx)),
		group:        rapid.SampledFrom([]string{"", "sp-a", "sp-b"}).Draw(rt, fmt.Sprintf("grp_%d", idx)),
		state:        state,
		source:       rapid.SampledFrom([]string{"runtime", "claude"}).Draw(rt, fmt.Sprintf("src_%d", idx)),
		provider:     rapid.SampledFrom([]string{"claude", "codex"}).Draw(rt, fmt.Sprintf("prov_%d", idx)),
		pane:         rapid.SampledFrom([]string{"", "terminal", "desktop", "feishu"}).Draw(rt, fmt.Sprintf("pane_%d", idx)),
		todo:         rapid.SampledFrom([]string{"", "todo_1", "todo_2"}).Draw(rt, fmt.Sprintf("todo_%d", idx)),
		root:         root,
		rootMachine:  rootMachine,
		foldedState:  foldedState,
		bgWaiting:    bgWaiting,
		justFinished: justFinished,
		bgUnread:     bgUnread,
		agentIntro:   agentIntro,
		private:      rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("priv_%d", idx)) == 0,
		hidden:       rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("hid_%d", idx)) == 0,
		assistant:    rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("asst_%d", idx)) == 0,
		subagent:     rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("sub_%d", idx)) == 0,
		botHome:      botHome,
		updated:      rapidBaseTime.Add(time.Duration(idx) * time.Second),
	}
}

func drawRapidBotFilter(rt *rapid.T) Options {
	return Options{
		Roots:                 rapid.Bool().Draw(rt, "f_roots"),
		CrossMachineHierarchy: rapid.Bool().Draw(rt, "f_cross"),
		State:                 rapid.SampledFrom([]string{"", "working", "idle", "needs_you", "unread", "offline"}).Draw(rt, "f_state"),
		Machine:               rapid.SampledFrom([]string{"", "m1", "m2", "m3"}).Draw(rt, "f_machine"),
		Project:               rapid.SampledFrom([]string{"", "/repo/a", "/repo/b"}).Draw(rt, "f_project"),
		Group:                 rapid.SampledFrom([]string{"", "sp-a", "sp-b"}).Draw(rt, "f_group"),
		PaneSource:            rapid.SampledFrom([]string{"", "terminal", "desktop", "feishu"}).Draw(rt, "f_pane"),
		ExcludePaneSource:     rapid.SampledFrom([]string{"", "feishu"}).Draw(rt, "f_expane"),
		Todo:                  rapid.SampledFrom([]string{"", "todo_1", TodoNone}).Draw(rt, "f_todo"),
		Waiting:               rapid.SampledFrom([]string{"", "0", "1"}).Draw(rt, "f_waiting"),
		JustFinished:          rapid.SampledFrom([]string{"", "0", "1"}).Draw(rt, "f_jf"),
		AgentIntroduced:       rapid.SampledFrom([]string{"", "0", "1"}).Draw(rt, "f_ai"),
		BackgroundUnread:      rapid.SampledFrom([]string{"", "0", "1"}).Draw(rt, "f_bgu"),
		NoPrivate:             rapid.Bool().Draw(rt, "f_nopriv"),
		IncludeHidden:         rapid.Bool().Draw(rt, "f_hidden"),
		AgentsOnly:            rapid.Bool().Draw(rt, "f_agents"),
	}
}

func addMaps(a, b map[string]int) map[string]int {
	if a == nil && b == nil {
		return nil
	}
	out := make(map[string]int, len(a)+len(b))
	maps.Copy(out, a)
	for k, v := range b {
		out[k] += v
	}
	return out
}

func assertAdditivePartition(rt *rapid.T, label string, all, nonBot, botOnly Counts) {
	rt.Helper()
	if botOnly.Total == 0 {
		if all.BotHomes != nil {
			rt.Fatalf("%s: expected nil BotHomes when 0 bot Home Chats match, got %+v", label, all.BotHomes)
		}
		raw, err := json.Marshal(all)
		if err != nil {
			rt.Fatalf("%s: marshal: %v", label, err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			rt.Fatalf("%s: unmarshal: %v", label, err)
		}
		if _, present := obj["bot_homes"]; present {
			rt.Fatalf("%s: bot_homes key must be omitted when 0, got %s", label, raw)
		}
	} else {
		if all.BotHomes == nil {
			rt.Fatalf("%s: expected BotHomes with total %d, got nil", label, botOnly.Total)
		}
		wantBH := botOnly
		wantBH.Revision = ""
		wantBH.BotHomes = nil
		if !reflect.DeepEqual(*all.BotHomes, wantBH) {
			rt.Fatalf("%s: BotHomes mismatch:\ngot:  %+v\nwant: %+v", label, *all.BotHomes, wantBH)
		}
		raw, err := json.Marshal(all)
		if err != nil {
			rt.Fatalf("%s: marshal: %v", label, err)
		}
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			rt.Fatalf("%s: unmarshal: %v", label, err)
		}
		bhObj, ok := obj["bot_homes"].(map[string]any)
		if !ok {
			rt.Fatalf("%s: bot_homes missing or non-object in JSON: %s", label, raw)
		}
		if _, hasRev := bhObj["revision"]; hasRev {
			rt.Fatalf("%s: nested bot_homes must omit revision: %s", label, raw)
		}
		if _, hasNested := bhObj["bot_homes"]; hasNested {
			rt.Fatalf("%s: nested bot_homes must omit bot_homes: %s", label, raw)
		}
	}

	var bh Counts
	if all.BotHomes != nil {
		bh = *all.BotHomes
	}
	if nonBot.Total+bh.Total != all.Total {
		rt.Fatalf("%s: Total %d + %d != %d", label, nonBot.Total, bh.Total, all.Total)
	}
	if nonBot.BackgroundWaiting+bh.BackgroundWaiting != all.BackgroundWaiting {
		rt.Fatalf("%s: BackgroundWaiting %d + %d != %d", label, nonBot.BackgroundWaiting, bh.BackgroundWaiting, all.BackgroundWaiting)
	}
	if nonBot.JustFinished+bh.JustFinished != all.JustFinished {
		rt.Fatalf("%s: JustFinished %d + %d != %d", label, nonBot.JustFinished, bh.JustFinished, all.JustFinished)
	}
	if nonBot.BackgroundUnread+bh.BackgroundUnread != all.BackgroundUnread {
		rt.Fatalf("%s: BackgroundUnread %d + %d != %d", label, nonBot.BackgroundUnread, bh.BackgroundUnread, all.BackgroundUnread)
	}
	if nonBot.AgentIntroducedUnread+bh.AgentIntroducedUnread != all.AgentIntroducedUnread {
		rt.Fatalf("%s: AgentIntroducedUnread %d + %d != %d", label, nonBot.AgentIntroducedUnread, bh.AgentIntroducedUnread, all.AgentIntroducedUnread)
	}
	for name, pair := range map[string][3]map[string]int{
		"Machine":               {all.Machine, nonBot.Machine, bh.Machine},
		"ActiveAgentsByMachine": {all.ActiveAgentsByMachine, nonBot.ActiveAgentsByMachine, bh.ActiveAgentsByMachine},
		"Project":               {all.Project, nonBot.Project, bh.Project},
		"Group":                 {all.Group, nonBot.Group, bh.Group},
		"State":                 {all.State, nonBot.State, bh.State},
		"PaneSource":            {all.PaneSource, nonBot.PaneSource, bh.PaneSource},
		"Todo":                  {all.Todo, nonBot.Todo, bh.Todo},
	} {
		sum := addMaps(pair[1], pair[2])
		if !reflect.DeepEqual(sum, pair[0]) {
			rt.Fatalf("%s: %s %v + %v != %v", label, name, pair[1], pair[2], pair[0])
		}
	}
}

func TestRapidBotHomesCountsPartition(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 18).Draw(rt, "n")
		var allItems, nonBotItems, botItems []Item
		for i := range n {
			spec := drawRapidBotSpec(rt, i)
			it := spec.item()
			allItems = append(allItems, it)
			if spec.botHome {
				botItems = append(botItems, it)
			} else {
				nonBotItems = append(nonBotItems, it)
			}
		}

		var idxAll, idxNonBot, idxBot Index
		idxAll.Replace("batch", allItems)
		idxNonBot.Replace("batch", nonBotItems)
		idxBot.Replace("batch", botItems)

		// Unfiltered counts (maintained incrementally on Index.counts).
		cAll, err := idxAll.Counts(Options{})
		if err != nil {
			rt.Fatalf("unfiltered Counts(all): %v", err)
		}
		cNonBot, err := idxNonBot.Counts(Options{})
		if err != nil {
			rt.Fatalf("unfiltered Counts(nonBot): %v", err)
		}
		cBot, err := idxBot.Counts(Options{})
		if err != nil {
			rt.Fatalf("unfiltered Counts(bot): %v", err)
		}
		assertAdditivePartition(rt, "unfiltered", cAll, cNonBot, cBot)

		// Random filtered counts across states, machines, projects, groups, roots, origins, to-dos.
		for k := range 4 {
			opts := drawRapidBotFilter(rt)
			if opts.PaneSource != "" && opts.ExcludePaneSource == opts.PaneSource {
				opts.ExcludePaneSource = ""
			}
			fAll, err := idxAll.Counts(opts)
			if err != nil {
				rt.Fatalf("filtered[%d] Counts(all): %v", k, err)
			}
			fNonBot, err := idxNonBot.Counts(opts)
			if err != nil {
				rt.Fatalf("filtered[%d] Counts(nonBot): %v", k, err)
			}
			fBot, err := idxBot.Counts(opts)
			if err != nil {
				rt.Fatalf("filtered[%d] Counts(bot): %v", k, err)
			}
			assertAdditivePartition(rt, fmt.Sprintf("filtered[%d]", k), fAll, fNonBot, fBot)
		}

		// OwnCounts over a random machine subset.
		own := rapid.SampledFrom([][]string{{"m1"}, {"m2", "m3"}, {"m1", "m3"}, {}}).Draw(rt, "own")
		ownOpts := Options{Roots: rapid.Bool().Draw(rt, "own_roots")}
		oAll, err := OwnCounts(&idxAll, ownOpts, own)
		if err != nil {
			rt.Fatalf("OwnCounts(all): %v", err)
		}
		oNonBot, err := OwnCounts(&idxNonBot, ownOpts, own)
		if err != nil {
			rt.Fatalf("OwnCounts(nonBot): %v", err)
		}
		oBot, err := OwnCounts(&idxBot, ownOpts, own)
		if err != nil {
			rt.Fatalf("OwnCounts(bot): %v", err)
		}
		assertAdditivePartition(rt, "OwnCounts", oAll, oNonBot, oBot)

		// Frozen cursor retains its BotHomes counts after the index changes.
		if cAll.Total > 1 {
			page, err := idxAll.Query(Options{Limit: 1})
			if err != nil {
				rt.Fatalf("Query(limit=1): %v", err)
			}
			idxAll.RemoveSource("batch")
			frozen, err := idxAll.Counts(Options{Cursor: page.NextCursor})
			if err != nil {
				rt.Fatalf("Counts(cursor): %v", err)
			}
			assertAdditivePartition(rt, "frozen", frozen, cNonBot, cBot)
		}
	})
}

func TestRapidBotHomesIncrementalMutations(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var live Index
		bySource := map[string][]Item{}
		steps := rapid.IntRange(1, 10).Draw(rt, "steps")
		for step := range steps {
			source := rapid.SampledFrom([]string{"m1", "m2"}).Draw(rt, fmt.Sprintf("src_%d", step))
			count := rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("cnt_%d", step))
			items := make([]Item, 0, count)
			for i := range count {
				spec := drawRapidBotSpec(rt, i)
				spec.machine = source
				spec.id = ListID(source, fmt.Sprintf("s%d", i))
				items = append(items, spec.item())
			}
			live.Replace(source, items)
			bySource[source] = items

			var fresh Index
			for src, list := range bySource {
				fresh.Replace(src, list)
			}
			got, err := live.Counts(Options{})
			if err != nil {
				rt.Fatalf("step %d live.Counts: %v", step, err)
			}
			want, err := fresh.Counts(Options{})
			if err != nil {
				rt.Fatalf("step %d fresh.Counts: %v", step, err)
			}
			got.Revision, want.Revision = "", ""
			if !reflect.DeepEqual(got, want) {
				rt.Fatalf("step %d incremental counts diverged from fresh:\ngot:  %+v\nwant: %+v", step, got, want)
			}
		}
	})
}

func TestIndexedRowSetsBotHomeFromSession(t *testing.T) {
	makeSession := func(id, state string, bot *proto.BotRef) (proto.Session, json.RawMessage) {
		s := proto.Session{
			MachineID: "m1",
			SessionID: id,
			Title:     id,
			State:     state,
			Cwd:       "/repo/app",
			SpaceID:   "sp-1",
			UpdatedAt: rapidBaseTime,
		}
		if bot != nil {
			s.SetBot(bot)
		}
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return s, raw
	}

	homeSess, homeRaw := makeSession("bot-home", proto.StateWorking, &proto.BotRef{ID: "b1", Name: "Research bot", Home: true})
	sideSess, sideRaw := makeSession("bot-side", proto.StateWorking, &proto.BotRef{ID: "b1", Name: "Research bot", Home: false})
	plainSess, plainRaw := makeSession("work-1", proto.StateNeedsYou, nil)

	homeItem := IndexedRow("m1", ListID("m1", homeSess.SessionID), &homeSess, false, "", "", "", proto.SessionChildren{}, homeRaw, Item{})
	sideItem := IndexedRow("m1", ListID("m1", sideSess.SessionID), &sideSess, false, "", "", "", proto.SessionChildren{}, sideRaw, Item{})
	plainItem := IndexedRow("m1", ListID("m1", plainSess.SessionID), &plainSess, false, "", "", "", proto.SessionChildren{}, plainRaw, Item{})

	if !homeItem.botHome() {
		t.Fatal("bot Home Chat was not marked as BotHome")
	}
	if sideItem.botHome() || sideItem.Fold != nil {
		t.Fatalf("non-home bot chat should not be BotHome or allocate Fold: %+v", sideItem.Fold)
	}
	if plainItem.botHome() || plainItem.Fold != nil {
		t.Fatalf("ordinary session should not be BotHome or allocate Fold: %+v", plainItem.Fold)
	}

	var idx Index
	idx.Replace("m1", []Item{homeItem, sideItem, plainItem})
	c, err := idx.Counts(Options{Roots: true})
	if err != nil {
		t.Fatal(err)
	}
	if c.Total != 3 || c.BotHomes == nil || c.BotHomes.Total != 1 || c.BotHomes.State["working"] != 1 ||
		c.BotHomes.Machine["m1"] != 1 || c.BotHomes.Project["/repo/app"] != 1 || c.BotHomes.Group["sp-1"] != 1 {
		t.Fatalf("unexpected counts with bot home: %+v (botHomes=%+v)", c, c.BotHomes)
	}

	// Flipping home from true to false clears BotHomes back to nil.
	movedSess, movedRaw := makeSession("bot-home", proto.StateWorking, &proto.BotRef{ID: "b1", Name: "Research bot", Home: false})
	movedItem := IndexedRow("m1", ListID("m1", movedSess.SessionID), &movedSess, false, "", "", "", proto.SessionChildren{}, movedRaw, homeItem)
	idx.Replace("m1", []Item{movedItem, sideItem, plainItem})
	c2, err := idx.Counts(Options{Roots: true})
	if err != nil {
		t.Fatal(err)
	}
	if c2.Total != 3 || c2.BotHomes != nil {
		t.Fatalf("expected BotHomes=nil after home became false, got %+v", c2.BotHomes)
	}
}
