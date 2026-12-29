package travel

import (
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// Amounts are the exact decimal spelling of the stored numbers. Summing as
// decimals keeps 0.1 + 0.2 at 0.3 and does not assume a currency's precision.
type Spending struct {
	Unit      string     `json:"unit"`
	Budget    string     `json:"budget,omitempty"`
	Recorded  string     `json:"recorded"`
	Remaining string     `json:"remaining,omitempty"`
	Over      bool       `json:"over_budget"`
	Priced    int        `json:"priced"`
	Unpriced  int        `json:"unpriced"`
	ByKind    []Subtotal `json:"by_kind,omitempty"`
}

type Subtotal struct {
	Kind     string `json:"kind"`
	Recorded string `json:"recorded"`
	Priced   int    `json:"priced"`
	Unpriced int    `json:"unpriced"`
}

type amount struct {
	value big.Rat
	scale int
}

func decimal(e *kernel.Entity, key string) string {
	if v, ok := e.Values[key].(float64); ok {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return ""
}

func (a *amount) add(s string) {
	v, _ := new(big.Rat).SetString(s) // canonical finite decimal from decimal()
	_, fraction, _ := strings.Cut(s, ".")
	a.scale = max(a.scale, len(fraction))
	a.value.Add(&a.value, v)
}

func (a *amount) String() string {
	v := a.value.FloatString(a.scale)
	if a.scale > 0 {
		v = strings.TrimRight(strings.TrimRight(v, "0"), ".")
	}
	return v
}

func spending(trip *kernel.Entity, unit string, plans []Plan) Spending {
	out := Spending{Unit: unit, Budget: decimal(trip, "budget")}
	type group struct {
		Subtotal
		sum amount
	}
	groups := make(map[string]*group)
	var total amount
	for _, p := range plans {
		g := groups[p.Kind]
		if g == nil {
			g = &group{Subtotal: Subtotal{Kind: p.Kind}}
			groups[p.Kind] = g
		}
		if p.Cost == "" {
			out.Unpriced++
			g.Unpriced++
			continue
		}
		out.Priced++
		g.Priced++
		g.sum.add(p.Cost)
		total.add(p.Cost)
	}
	out.Recorded = total.String()
	if out.Budget != "" {
		var balance amount
		balance.add(out.Budget)
		balance.scale = max(total.scale, balance.scale)
		balance.value.Sub(&balance.value, &total.value)
		out.Remaining = balance.String()
		out.Over = balance.value.Sign() < 0
	}
	for _, g := range groups {
		g.Recorded = g.sum.String()
		out.ByKind = append(out.ByKind, g.Subtotal)
	}
	slices.SortFunc(out.ByKind, func(a, b Subtotal) int { return strings.Compare(a.Kind, b.Kind) })
	return out
}
