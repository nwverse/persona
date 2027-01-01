package startdefaults

// NamesDirections: some rule is for given directions. A policy without one reads the same however they are told apart.
func (p Policy) NamesDirections() bool {
	for _, r := range p.v.Rules {
		if len(r.When.Directions) > 0 {
			return true
		}
	}
	return false
}

// Stored is p as it is kept: each direction under the key fixed gives what the caller wrote (supervisionstore.Identities).
func (p Policy) Stored(fixed func(string) string) Policy {
	return p.withDirections(func(id string) (string, bool) { return fixed(id), true })
}

// Shown is a stored p as it is read, shown and applied: each direction by the conversation that leads it now. One shown
// refuses is left out, and a rule that named only such directions with it: without them it would fit every direction.
func (p Policy) Shown(shown func(string) (string, bool)) Policy { return p.withDirections(shown) }

func (p Policy) withDirections(as func(string) (string, bool)) Policy {
	rules := make([]rule, 0, len(p.v.Rules))
	for _, r := range p.v.Rules {
		var directions []string
		for _, id := range r.When.Directions {
			if id, ok := as(id); ok {
				directions = append(directions, id)
			}
		}
		if len(directions) == 0 && len(r.When.Directions) > 0 {
			continue
		}
		r.When.Directions = DistinctStrings(directions)
		rules = append(rules, r)
	}
	if len(rules) == 0 {
		return NoPolicy()
	}
	p.v.Rules = rules
	return p
}

// NamesDirections, Stored and Shown are the saved policy's (Policy).
func (s Settings) NamesDirections() bool {
	return s.v.StartDefaults != nil && s.v.StartDefaults.NamesDirections()
}

func (s Settings) Stored(fixed func(string) string) Settings {
	if s.NamesDirections() {
		p := s.v.StartDefaults.Stored(fixed)
		s.v.StartDefaults = &p
	}
	return s
}

func (s Settings) Shown(shown func(string) (string, bool)) Settings {
	if s.NamesDirections() {
		s.Save(s.v.StartDefaults.Shown(shown))
	}
	return s
}
