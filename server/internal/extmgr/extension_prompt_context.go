package extmgr

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/extpath"
)

// Extension context for prompts the manager builds itself (project_context, direction_context, inbox_context).
// Read whenever the prompt is built, cut at a line end past its limit rather than refused.

const (
	projectContextMost   = extpath.ProjectContextMost
	directionContextMost = extpath.DirectionContextMost
	inboxContextMost     = extpath.InboxContextMost
	neverQuoteMost       = 64 << 10
	contextReadMost      = 256 << 10
	neverQuoteShortest   = 6
)

func readContextText(dir, rel string, most int) (string, bool, int, error) {
	raw, err := readDataFile(dir, rel, contextReadMost)
	if err != nil {
		return "", false, len(raw), err
	}
	text, err := cleanDataText(raw)
	if err != nil {
		return "", false, len(raw), err
	}
	text, cut := extpath.ClipLines(text, most)
	return text, cut, len(raw), nil
}

func (ps *extensions) dirPromptContext(kind, label string, keys []string, limit int, match func(string) bool, setKey func(*assistantwire.ExtensionContextBlock, string)) []assistantwire.ExtensionContextBlock {
	out := []assistantwire.ExtensionContextBlock{}
	if ps == nil {
		return out
	}
	for _, p := range ps.reg.List() {
		if !p.Record.Enabled || p.Problem != "" || extension.DeclaresMemorySources(p) || !ps.h.claimedModuleContributes(p.Record.ID) {
			continue
		}
		dir := ps.reg.DataDir(p.Record.ID)
		for _, it := range p.Manifest.DataPrompts(kind) {
			for _, key := range keys {
				if !match(key) {
					continue
				}
				text, _, _, err := readContextText(dir, path.Join(it.Dir, key+".md"), limit)
				if err != nil {
					ps.dataLog(dataKey(p.Record.ID, it.ID+"/"+key), fmt.Sprintf("plugin %s: %s context %s: not used, %v", p.Record.ID, label, key, err))
					continue
				}
				if text != "" {
					blk := assistantwire.ExtensionContextBlock{Extension: p.Record.ID, Name: p.Full.Name, Text: text}
					setKey(&blk, key)
					out = append(out, blk)
				}
			}
		}
	}
	return out
}

func (ps *extensions) projectContext(slugs []string) []assistantwire.ExtensionContextBlock {
	return ps.dirPromptContext(extension.PromptProjectContext, "project", slugs, projectContextMost, extpath.ValidProjectSlug,
		func(b *assistantwire.ExtensionContextBlock, key string) { b.Project = key })
}

func (ps *extensions) directionContext(ids []string) []assistantwire.ExtensionContextBlock {
	return ps.dirPromptContext(extension.PromptDirectionContext, "direction", ids, directionContextMost, extpath.ValidDirectionContextID,
		func(b *assistantwire.ExtensionContextBlock, key string) { b.Direction = key })
}

func (ps *extensions) inboxContext() assistantwire.ExtensionContextResult {
	out := assistantwire.ExtensionContextResult{Blocks: []assistantwire.ExtensionContextBlock{}}
	if ps == nil {
		return out
	}
	seen := map[string]bool{}
	for _, p := range ps.reg.List() {
		if !p.Record.Enabled || p.Problem != "" || !ps.h.claimedModuleContributes(p.Record.ID) {
			continue
		}
		dir := ps.reg.DataDir(p.Record.ID)
		memory := extension.DeclaresMemorySources(p)
		for _, it := range p.Manifest.DataPrompts(extension.PromptInboxContext) {
			text, _, _, err := readContextText(dir, it.File, inboxContextMost)
			if err != nil {
				ps.dataLog(dataKey(p.Record.ID, it.ID), fmt.Sprintf("plugin %s: inbox context %s: not used, %v", p.Record.ID, it.File, err))
			} else if text != "" && !memory {
				out.Blocks = append(out.Blocks, assistantwire.ExtensionContextBlock{Extension: p.Record.ID, Name: p.Full.Name, Text: text})
			}
			if it.NeverQuote == "" {
				continue
			}
			lines, _, _, err := readNeverQuote(dir, it.NeverQuote)
			if err != nil {
				ps.dataLog(dataKey(p.Record.ID, it.ID+"/never_quote"), fmt.Sprintf("plugin %s: never_quote %s: not used, %v", p.Record.ID, it.NeverQuote, err))
			}
			for _, l := range lines {
				if !seen[l] {
					seen[l] = true
					out.NeverQuote = append(out.NeverQuote, l)
				}
			}
		}
	}
	return out
}

func readNeverQuote(dir, rel string) ([]string, bool, int, error) {
	text, cut, size, err := readContextText(dir, rel, neverQuoteMost)
	if err != nil {
		return nil, false, size, err
	}
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l != "" && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out, cut, size, nil
}

func (ps *extensions) contextViews(p *extension.Extension) []AssistantDataView {
	var out []AssistantDataView
	dir := ps.reg.DataDir(p.Record.ID)
	dirView := func(it extension.PromptItem, kind string, limit int, match func(string) bool) AssistantDataView {
		v := AssistantDataView{Contribution: it.ID, Kind: kind, Path: it.Dir, Limit: limit, State: dataStateNone}
		var digests, cut []string
		err := withDataRoot(dir, func(fsys fs.FS) error {
			var scanErr error
			v.Bytes, v.Files, digests, cut, scanErr = extpath.ScanDirContext(fsys, it.Dir, limit, match,
				func(file string, lim int) (string, bool, int, error) { return readContextText(dir, file, lim) }, textDigest)
			if scanErr != nil && !errors.As(scanErr, new(*dataFileError)) {
				return &dataFileError{dataNotRegular, scanErr}
			}
			return scanErr
		})
		if err != nil {
			v.Reason, v.Detail = dataErrorCode(err), err.Error()
		}
		if len(v.Files) > 0 {
			v.State, v.Hash = dataStateAdopted, textDigest(strings.Join(digests, "\n"))
		}
		if len(cut) > 0 {
			v.Truncated, v.Detail = true, joinDetail(v.Detail, "cut at the limit: "+strings.Join(cut, ", "))
		}
		return v
	}
	for _, it := range p.Manifest.DataPrompts(extension.PromptProjectContext) {
		out = append(out, dirView(it, extension.PromptProjectContext, projectContextMost, extpath.ValidProjectSlug))
	}
	for _, it := range p.Manifest.DataPrompts(extension.PromptDirectionContext) {
		out = append(out, dirView(it, extension.PromptDirectionContext, directionContextMost, extpath.ValidDirectionContextID))
	}
	for _, it := range p.Manifest.DataPrompts(extension.PromptInboxContext) {
		v := AssistantDataView{Contribution: it.ID, Kind: extension.PromptInboxContext, Path: it.File, Limit: inboxContextMost, State: dataStateNone}
		text, truncated, size, err := readContextText(dir, it.File, inboxContextMost)
		v.Bytes = size
		switch {
		case err != nil:
			v.Reason, v.Detail = dataErrorCode(err), err.Error()
		case text != "":
			v.State, v.Hash, v.Truncated = dataStateAdopted, textDigest(text), truncated
			if truncated {
				v.Detail = "cut at the limit"
			}
		}
		if it.NeverQuote != "" {
			lines, truncated, _, err := readNeverQuote(dir, it.NeverQuote)
			v.NeverQuote = len(lines)
			if err != nil {
				v.Detail = joinDetail(v.Detail, "never_quote: "+err.Error())
			} else if truncated {
				v.Truncated, v.Detail = true, joinDetail(v.Detail, "never_quote cut at the limit")
			}
		}
		out = append(out, v)
	}
	return out
}

func withDataRoot(dir string, f func(fs.FS) error) error {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return &dataFileError{dataUnreadable, err}
	}
	defer root.Close()
	return f(root.FS())
}

func joinDetail(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}
