package sessionlist

import (
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// OwnCounts are the counts of opts over the machines own only (each machine's, added up). The hub's extension-token
// scope uses it to aggregate exactly the machines a manager's token may see.
func OwnCounts(index *Index, opts Options, own []string) (Counts, error) {
	out := emptyCounts("", opts.Roots)
	for _, mid := range own {
		o := opts
		if o.Under != "" && o.UnderMachine == "" && o.CrossMachineHierarchy {
			o.UnderMachine = o.Machine
		}
		o.Machine, o.Cursor = mid, "" // current membership (a cursor's frozen view is of every machine)
		c, err := index.Counts(o)
		if err != nil {
			return Counts{}, err
		}
		mergeCountsFields(&out, &c)
		out.Revision = c.Revision
		if c.BotHomes != nil && c.BotHomes.Total > 0 {
			if out.BotHomes == nil {
				bh := emptyCounts("", opts.Roots)
				out.BotHomes = &bh
			}
			mergeCountsFields(out.BotHomes, c.BotHomes)
		}
	}
	if out.Revision == "" {
		out.Revision = index.Revision()
	}
	return out, nil
}

func mergeCountsFields(dst, src *Counts) {
	dst.Total += src.Total
	dst.BackgroundWaiting += src.BackgroundWaiting
	dst.JustFinished += src.JustFinished
	dst.BackgroundUnread += src.BackgroundUnread
	dst.AgentIntroducedUnread += src.AgentIntroducedUnread
	dst.HeldNeeds += src.HeldNeeds
	dst.SupervisorHeld += src.SupervisorHeld
	for d, s := range map[*map[string]int]map[string]int{
		&dst.Machine:               src.Machine,
		&dst.ActiveAgentsByMachine: src.ActiveAgentsByMachine,
		&dst.Project:               src.Project,
		&dst.Group:                 src.Group,
		&dst.State:                 src.State,
		&dst.PaneSource:            src.PaneSource,
		&dst.Todo:                  src.Todo,
	} {
		for k, n := range s {
			(*d)[k] += n
		}
	}
}

// OwnPage is page without the sessions, additions, and removals of machines not in own; its total is own's.
func OwnPage(index *Index, opts Options, own []string, page Page) (Page, error) {
	keep := func(mid string) bool { return slices.Contains(own, mid) }
	keepID := func(id string) bool {
		var k [2]string
		return json.Unmarshal([]byte(id), &k) == nil && keep(k[0])
	}
	page.Sessions = slices.DeleteFunc(page.Sessions, func(v any) bool {
		if row, ok := v.(proto.Session); ok {
			return !keep(row.MachineID)
		}
		mid, ok := RowMachineID(v)
		return !ok || !keep(mid)
	})
	page.Remove = slices.DeleteFunc(page.Remove, func(id string) bool { return !keepID(id) })
	page.Added = slices.DeleteFunc(page.Added, func(id string) bool { return !keepID(id) })
	countOpts := opts
	if countOpts.Under != "" && countOpts.UnderMachine == "" && countOpts.CrossMachineHierarchy {
		countOpts.UnderMachine = countOpts.Machine
	}
	countOpts.Cursor = ""
	counts, err := OwnCounts(index, countOpts, own)
	if err != nil {
		return Page{}, err
	}
	page.Total = counts.Total
	return page, nil
}

// SupervisorHeldCard reports whether a card is one its task's supervisor holds (ask route): marked delegating and
// not a question (only a question is ever delegated to the assistant's own decision, which stays counted).
func SupervisorHeldCard(ix proto.Interaction) bool {
	return ix.Delegating && ix.Kind != proto.IxQuestion
}
