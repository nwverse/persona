package entrysources

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/outboundscan"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/proto"
)

const MemorySceneTimeout = 350 * time.Millisecond

type PrimaryMemoryReader interface {
	PrimaryMemoryConfigured() bool
	PrimaryMemorySceneReads(context.Context, extmgr.MemoryReadBounds, wire.MemoryEntriesParams) []extmgr.MemorySourceRead
	MemorySourcesGeneration() uint64
}

func MergeMemoryReads(reads []extmgr.MemorySourceRead) memoryapp.Merged {
	sources := make([]memoryapp.SourceRead, 0, len(reads))
	for _, r := range reads {
		sources = append(sources, memoryapp.ReadSource(r.Extension, r.Contribution, r.Dataset, r.Name, r.Pages, r.Drops, r.SceneMatched, r.Err != nil))
	}
	return memoryapp.MergeSources(sources)
}

// Search uses the primary's query matches as an isolated RecallPort snapshot.
// An unfiltered pool or an old generation cannot supply semantic matches.
func Search(ctx context.Context, reader PrimaryMemoryReader, port RecallPort, scene RecallScene, assembly memoryapp.Assembly, limit, maxBytes int, acceptSource func(string) bool) []assistantwire.KBSemanticMatch {
	if ctx.Err() != nil || !scene.valid() || limit <= 0 || maxBytes <= 2 || len(outboundscan.CredentialKinds(assembly.Query())) > 0 {
		return nil
	}
	generation := reader.MemorySourcesGeneration()
	reads := reader.PrimaryMemorySceneReads(ctx, extmgr.DefaultMemoryReadBounds(), assembly.Scene().Request(false))
	if ctx.Err() != nil || len(reads) != 1 || reads[0].Err != nil || !reads[0].SceneMatched || len(reads[0].Drops) > 0 ||
		generation != reader.MemorySourcesGeneration() {
		return nil
	}
	batch := MergeMemoryReads(reads)
	if !batch.Tagged() || len(batch.SemanticDrops()) > 0 {
		return nil
	}
	refs := map[proto.AssistantEntryID]string{}
	entries := make([]memoryapp.Entry, 0, len(batch.Entries()))
	for _, e := range batch.Entries() {
		if ref, ok := assembly.SearchSource(e, scene == RecallSceneWorker()); ok {
			refs[proto.AssistantEntryID(memoryapp.ExtensionEntryIDPrefix+e.ID())] = ref
			entries = append(entries, e)
		}
	}
	sources := NewRecallSources(nil, entries, batch.Tagged(), batch.Budget(), batch.Names()).WithExtensionGeneration(generation)
	result, err := Assemble(ctx, port, scene, assembly, proto.AssistantEntriesParams{}, true, &sources, nil)
	if err != nil || ctx.Err() != nil {
		return nil
	}
	sensitive := make(map[string]bool)
	for _, id := range result.SensitiveIDs() {
		sensitive[id] = true
	}
	var matches []assistantwire.KBSemanticMatch
	seen := make(map[string]bool)
	maxBytes-- // Leave room for the opening bracket. Each row pays for its separator or the closing bracket.
	for _, e := range slices.Backward(result.Entries()) {
		if ctx.Err() != nil {
			return nil
		}
		ref, eligible := refs[e.ID]
		if !eligible || e.MemoryExtension == "" || sensitive[string(e.ID)] || !acceptSource(ref) {
			continue
		}
		match := assistantwire.KBSemanticMatch{Engine: e.MemoryExtension}
		if scene == RecallSceneWorker() {
			match.Path = ref
		} else {
			if len(outboundscan.CredentialKinds(e.Text)) > 0 {
				continue
			}
			match.ID = e.ID
			match.Text = e.Text
		}
		key := strings.ToLower(strings.Join(strings.Fields(match.Text+match.Path), " "))
		if seen[key] {
			continue
		}
		encoded, err := json.Marshal(match)
		if err != nil || len(encoded)+1 > maxBytes {
			continue
		}
		maxBytes -= len(encoded) + 1
		seen[key] = true
		matches = append(matches, match)
		if len(matches) == limit {
			break
		}
	}
	if ctx.Err() != nil || generation != reader.MemorySourcesGeneration() {
		return nil
	}
	return matches
}
