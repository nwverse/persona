package node

import "github.com/nwverse/persona/server/internal/agentexec/codex/codexlivetools"

// The Codex live rollout reader, its record/item shapes and title folding live in
// agentexec/codex/codexlivetools (node-free). This file keeps the historical
// node names as aliases/shims so the watch wiring and white-box tests compile
// unchanged (#33387, Wave 4 Track 4-Codex).

type codexLiveToolReader = codexlivetools.Reader

type codexLiveRecord = codexlivetools.Record

// codexLiveItem is a defined wrapper rather than a plain alias: the node
// fold-display white-box test calls the lowercase liveName seam, which stays a
// node-side shim over the leaf's exported Item.LiveName.
type codexLiveItem codexlivetools.Item

func (i codexLiveItem) liveName() string { return codexlivetools.Item(i).LiveName() }
