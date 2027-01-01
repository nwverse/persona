package startdefaults

// DirectionKeys returns the distinct direction keys named by the policy, in first-seen order.
func (p Policy) DirectionKeys() []string {
	var keys []string
	for i := range p.v.Rules {
		for _, key := range p.v.Rules[i].When.Directions {
			if key != "" {
				keys = append(keys, key)
			}
		}
	}
	return DistinctStrings(keys)
}

// ConvertDirectionKeys maps a saved policy's direction keys to stable ids and then renders that saved policy through
// lead. The root reads one Identities snapshot and passes its Fixed and Shown methods.
func ConvertDirectionKeys(p Policy, fixed func(string) string, lead func(string) (string, bool)) (Policy, Policy) {
	saved := p.RewriteDirectionKeys(fixed)
	return saved, saved.DisplayDirectionKeys(lead)
}

// RewriteDirectionKeys maps every rule's direction match values to stable ids via resolve. Non-direction values
// (projects are matched separately; ordinary conversation ids are not directions) are returned unchanged by the
// caller's KeyOrRaw resolver.
func (p Policy) RewriteDirectionKeys(fixed func(string) string) Policy {
	cp := p.v
	cp.Rules = append([]rule(nil), p.v.Rules...)
	for i := range cp.Rules {
		if len(cp.Rules[i].When.Directions) == 0 {
			continue
		}
		dirs := make([]string, len(cp.Rules[i].When.Directions))
		for j, key := range cp.Rules[i].When.Directions {
			final := fixed(key)
			if final == "" {
				final = key
			}
			dirs[j] = final
		}
		cp.Rules[i].When.Directions = DistinctStrings(dirs)
	}
	return Policy{v: cp}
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
