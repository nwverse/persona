package curate

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func (c *Curator) faultInWrongLineages(specs []entry.LineageTombstone) error {
	ids := map[string]bool{}
	if err := c.St.S.StreamColdEntries(false, func(e *entry.Entry) error {
		if store.IsEntrySuppressedByTombstones(e, e.ID, specs) {
			ids[e.ID] = true
		}
		return nil
	}); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := c.St.FaultInBatch(ids)
	return err
}

func (c *Curator) retireWrongLineages(specs []entry.LineageTombstone, v entry.Verdict) error {
	if err := c.faultInWrongLineages(specs); err != nil {
		return err
	}
	s := c.St.S
	for _, ts := range specs {
		if ts.MarkedAt == "" {
			ts.MarkedAt = v.At
		}
		ts.MarkedBy, ts.Reason = v.By, v.Note
		s.RememberWrongLineage(ts)
	}
	for _, id := range sortedKeys(s.Entries) {
		e := s.Entries[id]
		if e == nil || (markedWrong(e) && e.Status == entry.Retired) || !store.IsCurrentLineageBlocked(e, id, specs) {
			continue
		}
		if wrong := store.WrongMembersKeepingParent(e, specs); len(wrong) > 0 {
			for _, mid := range wrong {
				if m := s.Entries[mid]; m != nil && m.Parent == id {
					c.detach(m, ActWrong)
				}
			}
			continue
		}
		e = c.mutateEntry(id)
		if e.MarkWrong(v) {
			c.commitFullAt(entry.EvUser, e, "", ActWrong+" by "+v.By, "", v.At)
		}
	}
	return nil
}

func (c *Curator) retireLegacyWrongLineages() error {
	var specs []entry.LineageTombstone
	for _, id := range sortedKeys(c.St.S.Entries) {
		if e := c.St.S.Entries[id]; e != nil && e.Status != entry.Retired && markedWrong(e) {
			spec := store.WrongLineageForEntry(e)
			if n := len(e.Verdicts); n > 0 {
				spec.MarkedAt = e.Verdicts[n-1].At
			}
			specs = append(specs, spec)
		}
	}
	if len(specs) == 0 {
		return nil
	}
	return c.retireWrongLineages(specs, entry.Verdict{Mark: ActWrong, At: c.stamp(), By: "assistant", Note: "matches an earlier correction"})
}

func (c *Curator) restoreWrongLineages(specs []entry.LineageTombstone, v entry.Verdict) error {
	s := c.St.S
	probe := *s
	var removed []entry.LineageTombstone
	targets := map[string]bool{}
	for _, ts := range specs {
		for _, id := range ts.EvidenceIDs {
			targets[id] = true
		}
		removed = append(removed, probe.ClearWrongLineages(ts)...)
	}
	if err := c.faultInWrongLineages(removed); err != nil {
		return err
	}
	s.WrongLineages = probe.WrongLineages
	day := ""
	if at, err := time.Parse(time.RFC3339Nano, v.At); err == nil {
		day = at.In(c.loc()).Format(time.DateOnly)
	}
	for _, id := range sortedKeys(s.Entries) {
		e := s.Entries[id]
		if e == nil || (!targets[id] && !store.IsEntrySuppressedByTombstones(e, id, removed)) {
			continue
		}
		e = c.mutateEntry(id)
		entry.SetOwnerRelease(e, v.At, day)
		if store.IsCurrentLineageBlocked(e, id, s.WrongLineages) {
			c.commitFullAt(entry.EvUser, e, "", ActRestore+" release recorded by "+v.By, "", v.At)
			continue
		}
		if r := s.LiveRestatement(e, id); r != nil {
			if err := c.Merge(id, r.ID, "restored wrong lineage merged into restatement", "restore"); err != nil {
				return err
			}
			continue
		}
		if e.RestoreWrong(v) {
			c.commitFullAt(entry.EvUser, e, "", ActRestore+" by "+v.By, "", v.At)
		}
	}
	return nil
}
