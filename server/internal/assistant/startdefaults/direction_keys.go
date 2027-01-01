package startdefaults

// RewriteDirectionKeys maps every rule's direction match values to stable ids via resolve. Non-direction values
// (projects are matched separately; ordinary conversation ids are not directions) are returned unchanged by the
// caller's KeyOrRaw resolver. A mapping error aborts the save.
func (p Policy) RewriteDirectionKeys(resolve func(string) (string, error)) (Policy, error) {
	cp := p.v
	cp.Rules = append([]rule(nil), p.v.Rules...)
	for i := range cp.Rules {
		if len(cp.Rules[i].When.Directions) == 0 {
			continue
		}
		dirs := make([]string, len(cp.Rules[i].When.Directions))
		for j, key := range cp.Rules[i].When.Directions {
			final, err := resolve(key)
			if err != nil {
				return Policy{}, err
			}
			if final == "" {
				final = key
			}
			dirs[j] = final
		}
		cp.Rules[i].When.Directions = DistinctStrings(dirs)
	}
	return Policy{v: cp}, nil
}

// DisplayDirectionKeys renders stored stable ids as current lead conversations via lead; unresolved ids are kept.
func (p Policy) DisplayDirectionKeys(lead func(string) (string, bool)) Policy {
	cp := p.v
	cp.Rules = append([]rule(nil), p.v.Rules...)
	for i := range cp.Rules {
		if len(cp.Rules[i].When.Directions) == 0 {
			continue
		}
		dirs := make([]string, len(cp.Rules[i].When.Directions))
		for j, key := range cp.Rules[i].When.Directions {
			if conversation, ok := lead(key); ok && conversation != "" {
				key = conversation
			}
			dirs[j] = key
		}
		cp.Rules[i].When.Directions = DistinctStrings(dirs)
	}
	return Policy{v: cp}
}
