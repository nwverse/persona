package tools

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

type Preparation struct {
	workspace         string
	connectors        []string
	workGuide         bool
	workGuideFeatures nodeproto.WorkGuideFeatures
	settingsSkill     bool
	clis              map[string]string // command name → connector id
	// trackKind is the kind of the directory's track as the manager last said it (assistant.prepare track_kind):
	// its processes' PERSONA_TRACK_KIND; "" from a manager that does not say it.
	trackKind string
	// categories is the comma-separated default information categories of the directory's track as the manager last
	// said them (assistant.prepare categories): its processes' PERSONA_CATEGORIES when categoriesKnown is true.
	categories      string
	categoriesKnown bool
	// guidedReference is set only when slim guided instructions are active; supervisionReference always holds the latest main reference.
	guidedReference, supervisionReference string
	// direct: the manager's direct prompt profile for this directory (assistant.prepare prompt_profile, direct_prompt.go).
	direct bool
}

// PrepareDir gives prepare and running sessions the same key, including symlinked data directories.
func PrepareDir(cwd string) string {
	if cwd == "" {
		return ""
	}
	return localpath.ResolveExisting(filepath.Clean(cwd), filepath.EvalSymlinks)
}

// Preparations publishes one complete directory snapshot at a time. Callers
// never receive the connector slice or the command map stored under the lock.
type Preparations struct {
	mu       sync.RWMutex
	skillsMu sync.Mutex
	dirs     map[string]Preparation
}

func NewPreparation(skills assistantskills.Selection, clis map[string]string) Preparation {
	return Preparation{connectors: slices.Clone(skills.Connectors), workGuide: skills.WorkGuide, workGuideFeatures: skills.WorkGuideFeatures, settingsSkill: skills.SettingsSkill, clis: maps.Clone(clis)}
}

func (p Preparation) WithPrompt(space bool, profile, reference string) Preparation {
	p.guidedReference, p.supervisionReference = nodekit.GuidedReferenceFor(space, profile, reference)
	p.direct = !space && profile == nodekit.PromptProfileDirect
	return p
}

func (p Preparation) WithTrack(kind string, categories *[]string) Preparation {
	p.trackKind = kind
	if categories != nil {
		p.categories, p.categoriesKnown = nodeassistant.CategoriesValue(*categories)
	}
	return p
}

func (p *Preparations) Store(cwd string, next Preparation) {
	key := PrepareDir(cwd)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dirs == nil {
		p.dirs = make(map[string]Preparation)
	}
	p.dirs[key] = next
}

func (p *Preparations) lookup(cwd string) (Preparation, bool) {
	key := PrepareDir(cwd)
	p.mu.RLock()
	defer p.mu.RUnlock()
	v, ok := p.dirs[key]
	return v, ok
}

func (p *Preparations) Prepared(cwd string) bool { _, ok := p.lookup(cwd); return ok }

// DefaultDir keeps discovery for a sole non-default assistant when older callers omit cwd.
func (p *Preparations) DefaultDir(cwd string) string {
	key := PrepareDir(cwd)
	p.mu.RLock()
	defer p.mu.RUnlock()
	if _, prepared := p.dirs[key]; !prepared && len(p.dirs) == 1 {
		for dir := range p.dirs {
			return dir
		}
	}
	return cwd
}

func (p *Preparations) OpeningReferences(cwd string) (direct bool, guided, supervision string) {
	if cwd == "" {
		return false, "", ""
	}
	v, _ := p.lookup(cwd)
	return v.direct, v.guidedReference, v.supervisionReference
}

func (p *Preparations) Direct(cwd string) bool {
	direct, _, _ := p.OpeningReferences(cwd)
	return direct
}

func (p *Preparations) TrackKind(cwd string) string { v, _ := p.lookup(cwd); return v.trackKind }
func (p *Preparations) Categories(cwd string) agentexec.CategoriesState {
	v, _ := p.lookup(cwd)
	return agentexec.CategoriesState{Value: v.categories, Known: v.categoriesKnown}
}

// MayCall admits schedule tools or tools of a connector signed in as of the last assistant.prepare.
// cliCall verifies the assistant process before consulting it.
func (n *Preparations) MayCall(cwd, tool string) bool {
	if tool == "schedule_routine" || tool == "schedule_followup" {
		return true
	}
	v, _ := n.lookup(cwd)
	return slices.ContainsFunc(v.connectors, func(id string) bool { return strings.HasPrefix(tool, id+"_") })
}

func (n *Preparations) Selection(cwd string) assistantskills.Selection {
	state, prepared := n.lookup(cwd)
	if !prepared {
		// A resumed process may precede the first prepare after a node restart.
		// Only Persona's own installation stamp can carry the guide across it.
		state.workGuide = assistantskills.WorkGuideInstalled(filepath.Join(cwd, ".claude", "skills"))
	}
	return assistantskills.Selection{Connectors: slices.Clone(state.connectors), WorkGuide: state.workGuide,
		WorkGuideFeatures: state.workGuideFeatures, SettingsSkill: state.settingsSkill}
}

// SyncRuntime refreshes one runtime's native skills when an Assistant starts.
func (n *Preparations) SyncRuntime(cwd, dir string, logger *log.Logger) {
	n.skillsMu.Lock()
	defer n.skillsMu.Unlock()
	if err := assistantskills.Sync(dir, assistantskills.UserDir(), n.Selection(cwd), logger.Printf); err != nil {
		logger.Printf("assistant: skills: %v", err)
	}
}

// RestoreInstructions checks guide readiness and repairs the fallback while
// other preparations and runtime refreshes cannot change the files.
func (n *Preparations) RestoreInstructions(cwd string, logger *log.Logger) {
	n.skillsMu.Lock()
	defer n.skillsMu.Unlock()
	nodeassistant.RestoreInstructionFallback(cwd, logger.Printf)
}

// Sync provisions native skills and connector commands during prepare. Both runtimes need the
// always-available views guide before the node selects compact instructions; the optional work guide follows selection.
func (n *Preparations) Sync(cwd, dir, home, bin string, logger *log.Logger) error {
	n.skillsMu.Lock()
	defer n.skillsMu.Unlock()
	return n.syncLocked(cwd, dir, home, bin, logger)
}

func (n *Preparations) syncLocked(cwd, dir, home, bin string, logger *log.Logger) error {
	selection := n.Selection(cwd)
	dirs := []string{filepath.Join(cwd, ".claude", "skills"), filepath.Join(cwd, ".agents", "skills")}
	var syncErr error
	for _, d := range dirs {
		if err := assistantskills.Sync(d, assistantskills.UserDir(), selection, logger.Printf); err != nil {
			syncErr = errors.Join(syncErr, err)
		}
	}
	nodeassistant.WriteCLIs(AssistantBin(dir, home, cwd), bin, n.ConnectorCLIs(cwd))
	return syncErr
}

// ConnectorCLIs are this directory's signed-in connectors' command lines as of its last assistant.prepare.
func (n *Preparations) ConnectorCLIs(cwd string) map[string]string {
	state, _ := n.lookup(cwd)
	return maps.Clone(state.clis)
}

// AssistantBin keeps the default assistant's existing PATH; every other directory gets its own wrappers so preparing
// one manager cannot remove another's commands or change which connector a shared command name calls.
func AssistantBin(dir, home, cwd string) string {
	key := PrepareDir(cwd)
	if key == PrepareDir(assistantguest.AssistantDirOf(dir, home, ".persona/assistant")) {
		return filepath.Join(dir, "assistant-bin")
	}
	return filepath.Join(dir, "assistant-bins", fmt.Sprintf("%x", sha256.Sum256([]byte(key))))
}
