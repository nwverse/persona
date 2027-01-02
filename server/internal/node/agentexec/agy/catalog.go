package agy

import (
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// Discovered model effort metadata and model context windows are process-scope
// caches owned by the agy domain. The node root only supplies the runtime and
// launcher rows it can observe; the rules below decide which source wins.

type catalogEntry struct {
	efforts       []string
	defaultEffort string
}

type modelCatalogStore struct {
	mu   sync.Mutex
	byID map[string]catalogEntry
}

var modelCatalog = modelCatalogStore{byID: map[string]catalogEntry{}}

// Entry is one model's effort metadata. A hit may still advertise no efforts.
type Entry = entryDTO

type entryDTO struct {
	Efforts       []string
	DefaultEffort string
}

// RecordCatalog caches discovered `agy models` effort metadata. It reports
// whether anything changed.
func RecordCatalog(models []proto.AgentModel) bool {
	if len(models) == 0 {
		return false
	}
	modelCatalog.mu.Lock()
	defer modelCatalog.mu.Unlock()
	changed := false
	put := func(key string, entry catalogEntry) {
		key = strings.ToLower(strings.TrimSpace(key))
		if key == "" {
			return
		}
		prev, ok := modelCatalog.byID[key]
		if ok && prev.defaultEffort == entry.defaultEffort && slices.Equal(prev.efforts, entry.efforts) {
			return
		}
		modelCatalog.byID[key] = catalogEntry{
			efforts:       slices.Clone(entry.efforts),
			defaultEffort: entry.defaultEffort,
		}
		changed = true
	}
	for _, m := range models {
		entry := catalogEntry{efforts: m.Efforts, defaultEffort: m.DefaultEffort}
		put(m.ID, entry)
		if proto.IsOrchestratorModelID(m.ID) {
			continue
		}
		if base, _, ok := proto.SplitModelEffortSuffix(proto.TrimModelWindow(m.ID)); ok {
			if _, exists := modelCatalog.byID[strings.ToLower(base)]; !exists && len(m.Efforts) > 0 {
				put(base, catalogEntry{efforts: m.Efforts})
			}
		}
	}
	return changed
}

// LookupCatalog finds a model's effort metadata in a catalog row set. found is
// true even when the matched entry advertises no efforts.
func LookupCatalog(models []proto.AgentModel, model string, candidates []string) (Entry, bool) {
	for _, c := range candidates {
		target := strings.ToLower(proto.TrimModelWindow(strings.TrimSpace(c)))
		if target == "" {
			continue
		}
		for _, m := range models {
			id := strings.ToLower(strings.TrimSpace(m.ID))
			if id == target {
				return Entry{Efforts: slices.Clone(m.Efforts), DefaultEffort: m.DefaultEffort}, true
			}
		}
	}
	for _, c := range candidates {
		target := strings.ToLower(proto.TrimModelWindow(strings.TrimSpace(c)))
		if target == "" {
			continue
		}
		for _, m := range models {
			base, _, ok := proto.SplitModelEffortSuffix(proto.TrimModelWindow(m.ID))
			if ok && strings.EqualFold(base, target) {
				return Entry{Efforts: slices.Clone(m.Efforts)}, true
			}
		}
	}
	return Entry{}, false
}

// CatalogSource is one row set the node observed for a launcher or runtime.
type CatalogSource = catalogSourceDTO

type catalogSourceDTO struct {
	Models []proto.AgentModel
	OK     bool
	// Normalize reports that the source is the default launcher's local or
	// built-in runtime, whose pane model ids are normalized before lookup.
	Normalize bool
}

// CatalogRows are the external catalog results the node can observe. The agy
// rules own the lookup order and vendor filtering; the root only gathers rows.
type CatalogRows = catalogRowsDTO

type catalogRowsDTO struct {
	// Launcher is the fingerprint-cached row set of the selected launcher.
	Launcher CatalogSource
	// NamedRuntime is the runtime row set of the selected launcher.
	NamedRuntime CatalogSource
	// DefaultRuntime is the agy runtime row set used as the last runtime fallback.
	DefaultRuntime CatalogSource
}

// Models are the raw models of the first source that has any: an effort variant
// is resolved by the ids its own catalog lists.
func (r CatalogRows) Models() []proto.AgentModel {
	for _, source := range []CatalogSource{r.Launcher, r.NamedRuntime, r.DefaultRuntime} {
		if source.OK && len(source.Models) > 0 {
			return source.Models
		}
	}
	return nil
}

// CatalogFor looks up a model's effort metadata without blocking on CLI
// execution: launcher fingerprint cache, named runtime, the process-scope CLI
// cache, then the default runtime. A hit with no selectable tiers stops.
func CatalogFor(rows CatalogRows, model string) (Entry, bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return Entry{}, false
	}
	candidates := ModelCandidates(model)
	if rows.Launcher.OK && len(rows.Launcher.Models) > 0 {
		if entry, found := LookupCatalog(rows.Launcher.Models, model, candidates); found {
			return entry, true
		}
	}
	if rows.NamedRuntime.OK {
		models := rows.NamedRuntime.Models
		if rows.NamedRuntime.Normalize {
			models = NormalizePaneModels(models)
		}
		if entry, found := LookupCatalog(models, model, candidates); found {
			return entry, true
		}
	}
	modelCatalog.mu.Lock()
	var entry Entry
	var found bool
	for _, c := range candidates {
		key := strings.ToLower(proto.TrimModelWindow(strings.TrimSpace(c)))
		if key == "" {
			continue
		}
		if hit, ok := modelCatalog.byID[key]; ok {
			entry = Entry{Efforts: slices.Clone(hit.efforts), DefaultEffort: hit.defaultEffort}
			found = true
			break
		}
	}
	modelCatalog.mu.Unlock()
	if found {
		return entry, true
	}
	if rows.DefaultRuntime.OK {
		models := rows.DefaultRuntime.Models
		if rows.DefaultRuntime.Normalize {
			models = NormalizePaneModels(models)
		}
		if entry, found := LookupCatalog(models, model, candidates); found {
			return entry, true
		}
	}
	return Entry{}, false
}

var modelWindows = struct {
	mu   sync.Mutex
	byID map[string]int
}{byID: map[string]int{}}

// RecordModelWindows merges explicit context windows reported by `agy models`.
func RecordModelWindows(windows map[string]int) bool {
	if len(windows) == 0 {
		return false
	}
	modelWindows.mu.Lock()
	defer modelWindows.mu.Unlock()
	changed := false
	for id, w := range windows {
		key := strings.ToLower(strings.TrimSpace(id))
		if key != "" && w > 0 && modelWindows.byID[key] != w {
			modelWindows.byID[key] = w
			changed = true
		}
	}
	return changed
}

// ModelCandidates lists a model and its effort-suffixed base, de-duplicated.
func ModelCandidates(models ...string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(m string) {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			return
		}
		seen[m] = true
		out = append(out, m)
	}
	for _, m := range models {
		add(m)
		if stripped, _, ok := proto.SplitModelEffortSuffix(proto.TrimModelWindow(m)); ok {
			add(stripped)
		}
	}
	return out
}

// LookupModelWindow returns the recorded context window for model, trying
// candidates and path-style prefixes.
func LookupModelWindow(model string) int {
	modelWindows.mu.Lock()
	defer modelWindows.mu.Unlock()
	return lookupWindowMap(modelWindows.byID, model)
}

func lookupWindowMap(windows map[string]int, model string) int {
	if len(windows) == 0 {
		return 0
	}
	for _, c := range ModelCandidates(model) {
		key := strings.ToLower(proto.TrimModelWindow(strings.TrimSpace(c)))
		if key == "" || isBracketedModel(key) {
			continue
		}
		if w := windows[key]; w > 0 {
			return w
		}
		for i := 0; i < len(key); i++ {
			if key[i] == '/' && i+1 < len(key) {
				if w := windows[key[i+1:]]; w > 0 {
					return w
				}
			}
		}
	}
	return 0
}

func isBracketedModel(id string) bool {
	return strings.HasPrefix(id, "<") && strings.HasSuffix(id, ">")
}
