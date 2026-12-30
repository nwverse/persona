package weekly

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// The plan: one topic's edits to a call, sixty at most; then groups, parents, merges; a group's parent and a parent
// under a group of the round wait for that group's call; in the first round groups and parents are pending.
func TestKBOrganizeWeeklyPlan(t *testing.T) {
	run := &organizeRound{First: true, Topics: []string{"shed"}, Prints: map[string]string{"shed": "f1", "beds": "f2"},
		Limits: organizeWeeklyLimits{Ops: 200, Merges: 10}}
	var list []organizeWeeklyEntry
	for i := range 61 {
		list = append(list, organizeWeeklyEntry{Op: "move_points", Topic: "shed", IDs: []string{fmt.Sprintf("p%d", i+1)}, To: []string{"Hooks"}})
	}
	under := "garden"
	top := ""
	list = append(list,
		organizeWeeklyEntry{Op: "new_group", Slug: "garden", Name: "Garden"},
		organizeWeeklyEntry{Op: "new_group", Slug: "orchard", Name: "Orchard", Under: &under},
		organizeWeeklyEntry{Op: "attach", Topic: "beds", Under: &under},
		organizeWeeklyEntry{Op: "attach", Topic: "beds", Under: &top},
		organizeWeeklyEntry{Op: "new_group", Slug: "garden", Name: "Garden again"},
		organizeWeeklyEntry{Op: "attach", Topic: "shed"},
		organizeWeeklyEntry{Op: "delete_empty", Topic: "beds"},
	)
	calls, tally := organizeWeeklyPlan(list, run, false)
	kinds := make([]string, len(calls))
	for i, c := range calls {
		kinds[i] = fmt.Sprintf("%s:%s:%d:%v:%v", c.Kind, c.Topic, c.Entries, c.Pending, c.After)
	}
	want := []string{"edit:shed:60:false:false", "edit:shed:1:false:false", "group:garden:1:true:false", "group:orchard:1:true:true", "edit:beds:1:true:true"}
	if !slices.Equal(kinds, want) {
		t.Fatalf("calls %v, want %v", kinds, want)
	}
	if tally.Refused != 4 || tally.Reasons[organizeRefuseTwice] != 2 || tally.Reasons[organizeRefuseIncomplete] != 1 || tally.Reasons[organizeRefuseUnsupported] != 1 {
		t.Fatalf("tally %+v", tally)
	}
	if _, tally := organizeWeeklyPlan(list[61:64], run, true); tally.Reasons[organizeRefuseGrouping] != 3 {
		t.Fatalf("with a grouping waiting: %+v", tally)
	}
}

// The weekly pass reads topics through the store's readers and writes through the topic organizing interface alone:
// of the store it calls only readers; of the engine only Get, OrganizeTopic, ProposeTopicMerge, AllTopicBatches and the
// user's last edit; nothing that applies, puts, forgets, confirms, rejects or undoes. It writes as the pipeline.
func TestKBOrganizeWeeklyWritesOnlyThroughTheInterface(t *testing.T) {
	files := []string{"kb_organize_weekly.go", "kb_organize_weekly_input.go", "kb_organize_weekly_land.go"}
	storeReaders := map[string]bool{"Topics": true, "TopicPoints": true, "Topic": true}
	engineMethods := map[string]bool{"Get": true, "OrganizeTopic": true, "ProposeTopicMerge": true, "AllTopicBatches": true, "TopicEditedByUserAt": true}
	var storeCalls, engineCalls int
	all := ""
	for _, name := range files {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch x := sel.X.(type) {
			case *ast.SelectorExpr:
				if x.Sel.Name == "Store" {
					storeCalls++
					if !storeReaders[sel.Sel.Name] {
						t.Errorf("%s: the weekly pass calls Store.%s", fset.Position(call.Pos()), sel.Sel.Name)
					}
				}
			case *ast.Ident:
				if x.Name == "e" {
					engineCalls++
					if !engineMethods[sel.Sel.Name] {
						t.Errorf("%s: the weekly pass calls the engine's %s", fset.Position(call.Pos()), sel.Sel.Name)
					}
				}
			}
			return true
		})
		src, _ := os.ReadFile(name)
		all += string(src)
	}
	if storeCalls == 0 || engineCalls == 0 {
		t.Fatalf("the check saw %d store call(s) and %d engine call(s)", storeCalls, engineCalls)
	}
	if strings.Count(all, ".OrganizeTopic(") != 1 || strings.Count(all, ".ProposeTopicMerge(") != 1 || strings.Count(all, "kb.PipelineWriter, ") != 2 {
		t.Fatal("the interface is not called once each, as the pipeline")
	}
	for _, banned := range []string{"ConfirmTopicBatch", "RejectTopicBatch", "UndoTopicBatch", "ApplyUser", "ApplyExtension"} {
		if strings.Contains(all, banned) {
			t.Errorf("the weekly pass names %s", banned)
		}
	}
}

func TestKBOrganizeWeeklySchedule(t *testing.T) {
	zone, _ := time.LoadLocation("Asia/Shanghai")
	at := func(d, h, m int) time.Time { return time.Date(2026, 12, d, h, m, 0, 0, zone) }
	for name, tc := range map[string]struct {
		w    organizeWeekly
		now  time.Time
		want bool
	}{
		"saturday":           {organizeWeekly{}, at(12, 10, 0), false},
		"sunday before 3":    {organizeWeekly{}, at(13, 2, 59), false},
		"sunday at 3":        {organizeWeekly{}, at(13, 3, 0), true},
		"monday":             {organizeWeekly{}, at(14, 3, 0), false},
		"this sunday's done": {organizeWeekly{Week: "2026-12-13"}, at(13, 9, 0), false},
		"a week after":       {organizeWeekly{Week: "2026-12-06", Ended: at(6, 3, 40)}, at(13, 3, 41), true},
		"less than a week":   {organizeWeekly{Week: "2026-12-06", Ended: at(6, 3, 40)}, at(13, 3, 39), false},
		"a manual saturday":  {organizeWeekly{Ended: at(12, 10, 0)}, at(13, 3, 30), false},
	} {
		if _, due := organizeWeeklyDue(&tc.w, tc.now, tc.now); due != tc.want {
			t.Errorf("%s: due %v", name, due)
		}
	}
}
