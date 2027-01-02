package registry

import (
	"encoding/json"
	"slices"
	"sort"
)

const keptTailcatAddress = "(kept by its manager)"

// KnownEntry is machine mid's configured entry, else what its keeper last
// reported (secrets omitted), else nil when the hub has no record of it.
func (s *service[M, C]) KnownEntry(mid string) *Entry {
	if mc := s.ConfigEntry(mid); mc != nil {
		return mc
	}
	o := s.KeptOwner(mid)
	if o == "" {
		return nil
	}
	mc := Entry{ID: mid, Name: mid}
	if e, ok := s.ReportedEntryOf(o, mid); ok {
		_ = json.Unmarshal(e.Cfg, &mc)
		mc.ID = mid
		if e.Tailcat {
			mc.TailcatAddr = keptTailcatAddress
		}
	}
	return &mc
}

// KnownEntries are configured machines and those their managers keep, by id.
func (s *service[M, C]) KnownEntries() []Entry {
	out := s.ConfigEntries()
	ids := s.KeptIDs()
	sort.Strings(ids)
	for _, mid := range ids {
		if slices.ContainsFunc(out, func(mc Entry) bool { return mc.ID == mid }) {
			continue
		}
		if mc := s.KnownEntry(mid); mc != nil {
			out = append(out, *mc)
		}
	}
	return out
}

// MissingEntry is the first known entry without a machine.
func (s *service[M, C]) MissingEntry() (id string, missing bool) {
	for _, entry := range s.KnownEntries() {
		if s.MachineByID(entry.ID) == zeroMachine[M]() {
			return entry.ID, true
		}
	}
	return "", false
}
