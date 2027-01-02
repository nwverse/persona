package cursor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/catalogsupport"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	cursorACPContextProbeTimeout        = 25 * time.Second
	cursorACPContextProbeInitTimeout    = 5 * time.Second
	cursorACPContextProbeSessionTimeout = 8 * time.Second
	cursorACPContextProbeOptionTimeout  = 3 * time.Second
)

// probeCursorACPContexts discovers per-model ACP context window tiers (e.g. 300k/1m).
// Overridden in unit tests when testing Catalog.Models directly.
var probeCursorACPContexts = defaultProbeCursorACPContexts

// probeCursorACPTrustedDirs returns candidate already-trusted workspace directories to retry
// when `session/new` rejects an untrusted random temp dir with Workspace Trust Required.
// Overridden in unit tests.
var probeCursorACPTrustedDirs = defaultCursorACPProbeTrustedDirs

// Catalog is the Cursor CLI's model source: what `cursor-agent models` prints, with only the efforts it lists.
type Catalog struct{ shell agentexec.LauncherShell }

var _ agentexec.ModelCatalog = Catalog{}

// NewCatalog is the source of one node.
func NewCatalog(shell agentexec.LauncherShell) Catalog { return Catalog{shell: shell} }

func (c Catalog) Models(ctx context.Context, ask agentexec.CatalogAsk) (agentexec.CatalogAnswer, error) {
	dir, err := os.MkdirTemp("", "persona-models-")
	if err != nil {
		return agentexec.CatalogAnswer{}, err
	}
	defer os.RemoveAll(dir)
	script := c.shell.Launcher(ask.Launcher)
	if runtime.GOOS != "windows" {
		if ask.Launcher == string(agentexec.FamilyCursor) {
			script = "cursor-agent" // not the Cursor editor's "cursor" CLI on PATH
		}
		script = `builtin printf '\036'; NO_COLOR=1 ` + script + ` models`
	}
	cmd, err := c.shell.Command(ctx, agentexec.CatalogCommand{Script: script, Dir: dir})
	if err != nil {
		return agentexec.CatalogAnswer{}, err
	}
	out, err := catalogsupport.Framed(ctx, ask.Launcher, cmd, c.shell.ErrorDetail)
	if err != nil {
		return agentexec.CatalogAnswer{}, err
	}
	models, err := modelList(out)
	if err != nil {
		return agentexec.CatalogAnswer{}, err
	}
	if contexts := probeCursorACPContexts(ctx, dir, models); len(contexts) > 0 {
		rememberCursorACPContexts(contexts)
		models = applyCursorACPContexts(models, contexts)
	}
	return agentexec.CatalogAnswer{Models: proto.LauncherModels{Agent: string(agentexec.FamilyCursor), Models: models, EffortRule: proto.EffortRuleListed}}, nil
}

func defaultProbeCursorACPContexts(ctx context.Context, dir string, models []proto.AgentModel) map[string]cursorACPModelContext {
	if len(models) == 0 || ctx.Err() != nil {
		return nil
	}
	probeTimeout := cursorACPContextProbeTimeout
	if dl, ok := ctx.Deadline(); ok {
		rem := time.Until(dl) - 2*time.Second
		if rem <= time.Second {
			return nil
		}
		if rem < probeTimeout {
			probeTimeout = rem
		}
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	initCtx, initCancel := context.WithTimeout(probeCtx, cursorACPContextProbeInitTimeout)
	proc, _, err := startCursorACPProcWithTransport(
		initCtx,
		"catalog-probe",
		func(procCtx context.Context) (cursorACPTransport, error) {
			return openCursorACPProbeTransport(procCtx, dir)
		},
		nil,
		nil,
		nil,
	)
	initCancel()
	if err != nil {
		return nil
	}
	defer proc.Close()

	newRes, err := openCursorACPProbeSession(probeCtx, proc, dir)
	if err != nil || strings.TrimSpace(newRes.SessionID) == "" {
		return nil
	}

	modelOpt, ok := findACPModelConfigOption(newRes.ConfigOptions)
	if !ok || len(modelOpt.Options) == 0 {
		return nil
	}

	wanted := make(map[string]bool, len(models)*2)
	for _, m := range models {
		id := strings.ToLower(strings.TrimSpace(proto.TrimModelWindow(m.ID)))
		if id == "" {
			continue
		}
		wanted[id] = true
		if base, cut := strings.CutSuffix(id, "-fast"); cut && base != "" {
			wanted[base] = true
		}
	}

	results := make(map[string]cursorACPModelContext)
	recordContext := func(modelID string, opts []acpConfigOption) {
		key := strings.ToLower(strings.TrimSpace(modelID))
		if key == "" {
			return
		}
		if ctxOpt, found := findACPContextConfigOption(opts); found {
			if mc, valid := parseACPModelContext(ctxOpt); valid {
				if thoughtOpt, ok := findACPThoughtConfigOption(opts); ok {
					mc.ThoughtConfigID = strings.TrimSpace(thoughtOpt.ID)
					mc.ThoughtDefault = strings.TrimSpace(thoughtOpt.CurrentValue)
					if len(thoughtOpt.Options) > 0 {
						mc.ThoughtValues = make([]string, 0, len(thoughtOpt.Options))
						for _, tv := range thoughtOpt.Options {
							if v := strings.TrimSpace(tv.Value); v != "" {
								mc.ThoughtValues = append(mc.ThoughtValues, v)
							}
						}
					}
				}
				if _, ok := findACPFastConfigOption(opts); ok {
					mc.HasFastOption = true
				}
				results[key] = mc
			}
		}
	}

	initialModel := strings.ToLower(strings.TrimSpace(modelOpt.CurrentValue))
	if initialModel != "" && wanted[initialModel] {
		recordContext(initialModel, newRes.ConfigOptions)
	}

	for _, opt := range modelOpt.Options {
		val := strings.TrimSpace(opt.Value)
		key := strings.ToLower(val)
		if key == "" || !wanted[key] || key == initialModel {
			continue
		}
		if probeCtx.Err() != nil {
			break
		}
		optCtx, optCancel := context.WithTimeout(probeCtx, cursorACPContextProbeOptionTimeout)
		var res struct {
			ConfigOptions []acpConfigOption `json:"configOptions"`
		}
		err := proc.Call(optCtx, "session/set_config_option", agentjson.Object{
			"sessionId": newRes.SessionID,
			"configId":  modelOpt.ID,
			"value":     val,
		}, &res)
		optCancel()
		if err != nil {
			if probeCtx.Err() != nil {
				break
			}
			continue
		}
		recordContext(val, res.ConfigOptions)
	}
	if len(results) > 0 {
		rememberCursorACPContexts(results)
	}
	return results
}

func openCursorACPProbeSession(probeCtx context.Context, proc *cursorACPProc, primaryDir string) (acpSessionNewResult, error) {
	tryNew := func(cwd string) (acpSessionNewResult, error) {
		var res acpSessionNewResult
		sessCtx, sessCancel := context.WithTimeout(probeCtx, cursorACPContextProbeSessionTimeout)
		err := proc.Call(sessCtx, "session/new", agentjson.Object{
			"cwd":        cwd,
			"mcpServers": []any{},
		}, &res)
		sessCancel()
		return res, err
	}

	res, err := tryNew(primaryDir)
	if err == nil && strings.TrimSpace(res.SessionID) != "" {
		return res, nil
	}
	if !isACPWorkspaceTrustError(err) {
		return res, err
	}

	seen := map[string]bool{}
	markSeen := func(p string) bool {
		clean := filepath.Clean(strings.TrimSpace(p))
		if clean == "" || seen[clean] {
			return false
		}
		realPath := ""
		if resolved, evalErr := filepath.EvalSymlinks(clean); evalErr == nil && resolved != "" {
			if seen[resolved] {
				return false
			}
			realPath = resolved
		}
		seen[clean] = true
		if realPath != "" {
			seen[realPath] = true
		}
		return true
	}
	markSeen(primaryDir)

	for _, cand := range probeCursorACPTrustedDirs(primaryDir) {
		if probeCtx.Err() != nil {
			return acpSessionNewResult{}, probeCtx.Err()
		}
		if !markSeen(cand) {
			continue
		}
		st, statErr := os.Stat(cand)
		if statErr != nil || !st.IsDir() {
			continue
		}
		res, err = tryNew(cand)
		if err == nil && strings.TrimSpace(res.SessionID) != "" {
			return res, nil
		}
		if !isACPWorkspaceTrustError(err) {
			return res, err
		}
	}
	return res, err
}

func isACPWorkspaceTrustError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "workspace trust")
}

// defaultCursorACPProbeTrustedDirs returns candidate already-trusted directories for read-only
// ACP catalog probing when an ephemeral temp dir triggers Workspace Trust Required (e.g. macOS
// /var/folders/...). It never writes or modifies Cursor's trust metadata and never reads user
// chat transcripts or private sessions.
func defaultCursorACPProbeTrustedDirs(_ string) []string {
	var out []string
	home := strings.TrimSpace(userHome())
	if home != "" {
		out = append(out, home)
	}
	if runtime.GOOS != "windows" {
		out = append(out, "/tmp")
	}
	if tmp := strings.TrimSpace(os.TempDir()); tmp != "" {
		out = append(out, tmp)
	}
	if root := cursorUsageRoot(home); root != "" {
		matches, _ := filepath.Glob(filepath.Join(root, "projects", "*", ".workspace-trusted"))
		const maxTrustedScan = 8
		added := 0
		for _, path := range matches {
			if added >= maxTrustedScan {
				break
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var doc struct {
				WorkspacePath string `json:"workspacePath"`
			}
			if json.Unmarshal(raw, &doc) == nil {
				if p := strings.TrimSpace(doc.WorkspacePath); p != "" {
					out = append(out, p)
					added++
				}
			}
		}
	}
	return out
}

func findACPModelConfigOption(opts []acpConfigOption) (acpConfigOption, bool) {
	for _, opt := range opts {
		cat := strings.ToLower(strings.TrimSpace(opt.Category))
		id := strings.ToLower(strings.TrimSpace(opt.ID))
		if cat == "model" || id == "model" {
			return opt, true
		}
	}
	return acpConfigOption{}, false
}

func findACPContextConfigOption(opts []acpConfigOption) (acpConfigOption, bool) {
	for _, opt := range opts {
		if strings.EqualFold(strings.TrimSpace(opt.ID), "context") {
			return opt, true
		}
	}
	return acpConfigOption{}, false
}

func isACPThoughtConfigOption(opt acpConfigOption) bool {
	cat := strings.ToLower(strings.TrimSpace(opt.Category))
	id := strings.ToLower(strings.TrimSpace(opt.ID))
	return cat == "thought_level" || id == "reasoning_effort" || id == "reasoning" || id == "thinking" || id == "effort" || id == "thought_level"
}

func findACPThoughtConfigOption(opts []acpConfigOption) (acpConfigOption, bool) {
	for _, opt := range opts {
		if isACPThoughtConfigOption(opt) {
			return opt, true
		}
	}
	return acpConfigOption{}, false
}

func findACPFastConfigOption(opts []acpConfigOption) (acpConfigOption, bool) {
	for _, opt := range opts {
		if strings.EqualFold(strings.TrimSpace(opt.ID), "fast") {
			return opt, true
		}
	}
	return acpConfigOption{}, false
}
