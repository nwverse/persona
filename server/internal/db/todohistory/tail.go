package todohistory

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

const (
	Reviews     = "review"
	Brief       = "brief"
	reviewLimit = 20
	reviewBytes = 256 << 10
	// The scope ledger is itself capped at 100. Leave room for the current
	// dispatch, clocks, completion and recent activity even at that boundary.
	briefLimit = 128
	briefBytes = 1 << 20
)

type event struct {
	At             string          `json:"at"`
	Kind           string          `json:"kind"`
	Verdict        string          `json:"verdict"`
	UserCheck      bool            `json:"user_check"`
	Todo           string          `json:"todo_id"`
	Round          string          `json:"round_id"`
	By             string          `json:"by"`
	Approval       json.RawMessage `json:"approval"`
	Note           string          `json:"note"`
	EstimateSource string          `json:"estimate_source"`
	Expect         int             `json:"expect_minutes"`
	AgentWait      *struct {
		Wake time.Time `json:"wake_sent_at"`
	} `json:"agent_wait"`
}

type selection struct {
	entries []json.RawMessage
	events  []event
	keep    []bool
}

func decode(raw []byte) ([]json.RawMessage, error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	return items, nil
}

// Select returns a mask in input order. Both writers use the same serialized
// byte budget. Copying the selected values preserves process-local identities.
func Select(kind string, raw []byte) ([]bool, error) {
	p, err := selectEvents(kind, raw)
	return p.keep, err
}

func selectEvents(kind string, raw []byte) (selection, error) {
	entries, err := decode(raw)
	if err != nil {
		return selection{}, err
	}
	n := len(entries)
	s := selection{entries, make([]event, n), make([]bool, n)}
	limit, budget := reviewLimit, reviewBytes
	if kind == Brief {
		limit, budget = briefLimit, briefBytes
	} else if kind != Reviews {
		return selection{}, errors.New("unknown history kind")
	}
	// One opening bracket plus a comma or closing bracket for each item.
	budget--
	for i, item := range entries {
		if len(item) == 0 || item[0] != '{' || json.Unmarshal(item, &s.events[i]) != nil {
			return selection{}, errors.New("invalid history event")
		}
		// Normalize insignificant jsonb whitespace and HTML escaping for both
		// freshly marshaled input and a previous PostgreSQL read.
		s.entries[i], err = json.Marshal(item)
		if err != nil {
			return selection{}, err
		}
	}
	seen := map[string]bool{}
	pin := func(i int) {
		if i >= 0 && !s.keep[i] {
			s.keep[i] = true
			limit--
			budget -= len(s.entries[i]) + 1
		}
	}
	latest := func(i int, key string) {
		if !seen[key] {
			pin(i)
			seen[key] = true
		}
	}
	pin(n - 1)
	currentCycle := true
	for i := n - 1; i >= 0; i-- {
		e := s.events[i]
		if kind == Reviews {
			// An outcome can still be awaiting delivery below a newer review.
			if e.AgentWait != nil && e.AgentWait.Wake.IsZero() {
				pin(i)
			}
			if currentCycle && e.Verdict == "rework" && e.By == "reviewer" {
				pin(i)
			}
			if e.Verdict == "accepted" && !e.UserCheck || e.Verdict == "cancelled" {
				currentCycle = false
			}
			if e.Verdict == "rework" || e.Verdict == "accepted" && !e.UserCheck || e.Verdict == "cancelled" {
				latest(i, "verdict")
			}
			if strings.HasPrefix(e.Note, "outward-promise:") && i == n-1 {
				pin(i - 1)
			}
			continue
		}
		if e.By != "" || len(e.Approval) > 0 {
			pin(i)
		}
		switch e.Kind {
		case "scope", "estimate":
			// These own approval provenance, effective criteria, revisions and
			// the cumulative 40/100 limit, including continuation rollback.
			pin(i)
		case "dispatch":
			latest(i, "dispatch")
			if e.Expect > 0 {
				latest(i, "minutes")
			}
			if e.EstimateSource != "" {
				latest(i, "source")
			}
		case "completion", "estimate_due", "overdue":
			latest(i, e.Kind)
		}
	}
	if limit < 0 || budget < 0 {
		return selection{}, errors.New("live task history exceeds retention budget")
	}
	for i := n - 1; i >= 0 && limit > 0; i-- {
		if !s.keep[i] {
			if len(s.entries[i])+1 > budget {
				break
			}
			pin(i)
		}
	}
	return s, nil
}
