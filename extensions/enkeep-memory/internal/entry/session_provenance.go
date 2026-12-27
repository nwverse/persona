package entry

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	SessionProvenanceRulesFilename = "session-provenance-rules.json"
	SessionProvenanceRulesEnv      = "ENKEEP_SESSION_PROVENANCE_RULES"
)

// Public platform-protocol structural regexes (zero personal names or ad-hoc ops path lists).
// ScheduledTitleRe merges the three existing main-branch title regexes verbatim without adding terms.
var (
	ScheduledTitleRe = regexp.MustCompile(`(?i)\bcron\b|\bscheduled(\s+(job|task|run|patrol|export))?\b|` +
		`(^|\b)(patrol|daily\s+digest|morning\s+brief|evening\s+brief|batch\s+export|auto[-\s]?sync)(\b|$)|` +
		`定时(任务|巡检|导出|拉取|同步|汇总|播报|推送)|每日(导出|巡检|拉取|同步|汇总|用量|简报)|自动同步`)
	scheduledPathRe  = regexp.MustCompile(`(?i)(?:^|/)spaces/task-|/cron/|/scheduled/`)
	worktreePathRe   = regexp.MustCompile(`(?i)(?:^|[/\\._-])task-todo[-_]|/\.worktrees(?:/|$)|/worktrees(?:/|$)|/\.herdr/worktrees(?:/|$)|/\.claude/worktrees(?:/|$)`)
	metaDevPathRe    = regexp.MustCompile(`(?i)(?:^|/)(?:enkeep-memory|persona-extensions)(?:/|$)`)
	dispatchTitleRe  = regexp.MustCompile(`(?i)^\[task\]|^\[to-do context handoff|persona task handoff|<persona-context|<jarvis-context|<cross-session-message|<task-notification|<persona-supervision`)
	personalFlowRe   = regexp.MustCompile(`(?i)/spaces/flow-|/spaces/wechat--container`)
	devRepoGenericRe = regexp.MustCompile(`(?i)/(?:repos|git|workspace)(?:/|$)`)
)

// SessionProvenanceRules holds optional local-only regex rules loaded from stateDir.
// Slot order: 0=schedPaths, 1=schedTitles, 2=worktreeOps, 3=dispatchTitles, 4=devRepos.
type SessionProvenanceRules struct {
	patterns [5][]*regexp.Regexp
}

func (r *SessionProvenanceRules) match(slot int, s string) bool {
	if r == nil {
		return false
	}
	for _, re := range r.patterns[slot] {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

// ParseSessionProvenanceRules parses local session-provenance-rules.json; returns (nil, reason) on error.
func ParseSessionProvenanceRules(raw []byte) (*SessionProvenanceRules, string) {
	if len(raw) == 0 || len(raw) > 256<<10 {
		return nil, "invalid_size"
	}
	var f struct {
		Version                 int      `json:"version"`
		ScheduledPathPatterns   []string `json:"scheduled_path_patterns"`
		ScheduledTitlePatterns  []string `json:"scheduled_title_patterns"`
		WorktreeOpsPathPatterns []string `json:"worktree_ops_path_patterns"`
		DispatchTitlePatterns   []string `json:"dispatch_title_patterns"`
		DevRepoPathPatterns     []string `json:"dev_repo_path_patterns"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&f); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		return nil, "invalid_json"
	}
	if f.Version != 1 {
		return nil, "unsupported_version"
	}
	r := &SessionProvenanceRules{}
	for i, pats := range [][]string{f.ScheduledPathPatterns, f.ScheduledTitlePatterns, f.WorktreeOpsPathPatterns, f.DispatchTitlePatterns, f.DevRepoPathPatterns} {
		for _, p := range pats {
			if p = strings.TrimSpace(p); p != "" {
				re, err := regexp.Compile("(?i)" + p)
				if err != nil {
					return nil, "invalid_pattern"
				}
				r.patterns[i] = append(r.patterns[i], re)
			}
		}
	}
	return r, ""
}

// SessionProvenanceRulesLoader hot-reloads session-provenance-rules.json on mtime/size changes (fail-closed).
type SessionProvenanceRulesLoader struct {
	stateDir, explicit, path string
	logf                     func(string, ...any)
	mu                       sync.Mutex
	mtime                    time.Time
	size                     int64 // -2: unchecked, -1: missing/unreadable
	rules                    *SessionProvenanceRules
}

func NewSessionProvenanceRulesLoader(stateDir string, logf func(string, ...any)) *SessionProvenanceRulesLoader {
	return &SessionProvenanceRulesLoader{stateDir: stateDir, logf: logf, size: -2}
}

// LoadSessionProvenanceRules loads local rules once (explicit > env > <stateDir>/session-provenance-rules.json).
func LoadSessionProvenanceRules(stateDir, explicit string, logf func(string, ...any)) *SessionProvenanceRules {
	return (&SessionProvenanceRulesLoader{stateDir: stateDir, explicit: explicit, logf: logf, size: -2}).Current()
}

func (l *SessionProvenanceRulesLoader) Current() *SessionProvenanceRules {
	if l == nil {
		return nil
	}
	p := strings.TrimSpace(l.explicit)
	if p == "" {
		p = strings.TrimSpace(os.Getenv(SessionProvenanceRulesEnv))
	}
	if p == "" && strings.TrimSpace(l.stateDir) != "" {
		p = filepath.Join(strings.TrimSpace(l.stateDir), SessionProvenanceRulesFilename)
	}
	if p == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	fi, err := os.Stat(p)
	if err == nil && l.size >= 0 && l.path == p && fi.ModTime().Equal(l.mtime) && fi.Size() == l.size {
		return l.rules
	}
	var raw []byte
	if err == nil {
		raw, err = os.ReadFile(p)
	}
	if err != nil {
		if l.size != -1 || l.path != p {
			l.size, l.path, l.rules = -1, p, nil
			if l.logf != nil {
				l.logf("session provenance rules unavailable (%s): %v; fail-closed", filepath.Base(p), err)
			}
		}
		return nil
	}
	l.path, l.mtime, l.size = p, fi.ModTime(), fi.Size()
	r, reason := ParseSessionProvenanceRules(raw)
	if reason != "" && l.logf != nil {
		l.logf("session provenance rules invalid (%s): %s; fail-closed", filepath.Base(p), reason)
	}
	l.rules = r
	return r
}

// SessionStructuralInput carries metadata for the single structural session classifier.
type SessionStructuralInput struct {
	SessionID, Title, Project, Cwd, FirstMsgOrigin, FirstMsgRelay string
	ByPersona                                                     bool
}

// ClassifySessionStructural is the single structural classifier shared by backfill, live collection, and migration.
func ClassifySessionStructural(in SessionStructuralInput, rules *SessionProvenanceRules) (SessionClass, string) {
	both := strings.TrimSpace(strings.ReplaceAll(strings.TrimSpace(in.Project), "\\", "/") + " " + strings.ReplaceAll(strings.TrimSpace(in.Cwd), "\\", "/"))
	title := strings.TrimSpace(in.Title)
	orig, rel := strings.ToLower(strings.TrimSpace(in.FirstMsgOrigin)), strings.ToLower(strings.TrimSpace(in.FirstMsgRelay))
	switch {
	case in.ByPersona:
		return SessionDispatchedTask, "by_persona"
	case orig == "notice":
		return SessionDispatchedTask, "first_msg_notice"
	case rel == "persona_strong" || rel == "persona":
		return SessionDispatchedTask, "first_msg_relay_strong"
	case both != "" && (scheduledPathRe.MatchString(both) || rules.match(0, both)):
		return SessionScheduled, "scheduled_path"
	case title != "" && (ScheduledTitleRe.MatchString(title) || rules.match(1, title)):
		return SessionScheduled, "scheduled_title"
	case both != "" && (worktreePathRe.MatchString(both) || rules.match(2, both)):
		if metaDevPathRe.MatchString(both) {
			return SessionMetaDev, "worktree_meta_dev"
		}
		return SessionDispatchedTask, "worktree_ops_path"
	case title != "" && (dispatchTitleRe.MatchString(title) || rules.match(3, title)):
		return SessionDispatchedTask, "dispatch_title"
	case both != "" && personalFlowRe.MatchString(both) && strings.Contains(strings.ToLower(in.SessionID), "enkeep.ses_"):
		return SessionDirectHuman, "legacy_personal_flow_space"
	case both != "" && (devRepoGenericRe.MatchString(both) || rules.match(4, both)):
		return SessionCodingAgent, "dev_repo_path"
	default:
		return "", "revoked_unverified_legacy"
	}
}

// IsManagedSession reports whether a session is structurally managed/automated.
func IsManagedSession(in SessionStructuralInput, rules *SessionProvenanceRules) bool {
	cls, _ := ClassifySessionStructural(in, rules)
	return in.ByPersona || cls == SessionDispatchedTask || cls == SessionScheduled || cls == SessionMetaDev
}
