package assist

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/answerlang"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// FilingModel is the current authorization and model connection for a folder
// batch or a merged title. Every request checks visibility before rendering.
type FilingModel interface {
	FreshConfig(context.Context) (assistantwire.InboxConfig, error)
	Quarantine(context.Context, *assistantwire.InboxVisibilityConfig)
	MayRead(context.Context, string) (bool, error)
	Hello(context.Context) assistantwire.Hello
	Ask(context.Context, string, string, string, any) error
	Disabled(context.Context, string) bool
	Logf(string, ...any)
}

const (
	folderBatch    = 20
	folderPerPass  = 60
	filingPurpose  = "inbox.triage"
	folderShown    = 80
	folderExamples = 12
	folderWait     = 90 * time.Second
	mergeTitleWait = 60 * time.Second
)

// FileFolders asks the model where the listed items without a folder go, newest first and open ones before done
// ones, folderBatch at a time, at most folderPerPass a pass. It stops at the first call that fails (the next pass
// asks again). The organizer serializes passes.
func FileFolders(ctx context.Context, b *ledger.Book, model FilingModel) {
	if !b.PathConfigSnapshot().Enabled() {
		return
	}
	todo := b.Unplaced(folderPerPass)
	for len(todo) > 0 && ctx.Err() == nil {
		n := min(folderBatch, len(todo))
		if err := FileBatch(ctx, b, model, todo[:n]); err != nil {
			model.Logf("inbox: folders: %v", err)
			return
		}
		todo = todo[n:]
	}
}

// FileBatch asks the model about one batch and files what it answered; an item it gave no usable folder is marked
// as asked (FolderOf) so the same content is not asked about again.
func FileBatch(ctx context.Context, b *ledger.Book, model FilingModel, batch []string) error {
	fullCfg, err := model.FreshConfig(ctx)
	if err != nil {
		return err
	}
	model.Quarantine(ctx, fullCfg.Visibility)

	cfg := b.PathConfigSnapshot()
	q := b.AskPaths(batch, fullCfg.Visibility, folderExamples)
	in := prompts.InboxFoldersInput{Folders: folderLinesOf(q.Paths())}
	for _, it := range q.Placed() {
		in.Examples = append(in.Examples, prompts.InboxFolderExample{Title: textfmt.Clip(textfmt.OneLine(it.Title), 60), Sender: textfmt.OneLine(it.Sender), Folder: it.Folder})
	}
	for _, it := range q.Items() {
		in.Items = append(in.Items, folderItemOf(b, it, 300))
	}
	if len(in.Items) == 0 {
		return nil
	}
	hello := model.Hello(ctx)
	in.Language = answerlang.Of(hello.Locale)
	system := prompts.RenderInboxFolders(prompts.InboxFolders{Owner: hello.Owner, FolderRules: cfg.Rules(),
		Rules: fullCfg.Rules, Language: answerlang.Of(hello.Locale), MaxDepth: 4})
	var out struct {
		Folders map[string]string `json:"folders"`
	}
	cctx, cancel := context.WithTimeout(ctx, folderWait)
	err = model.Ask(cctx, filingPurpose, system, prompts.RenderInboxFoldersInput(in), &out)
	cancel()
	if err != nil {
		return err
	}
	q.Answer(ctx, out.Folders, "its folder")
	return nil
}

func folderLinesOf(all []ledger.PathStat) []prompts.InboxFolderUse {
	if len(all) > folderShown {
		all = all[:folderShown]
	}
	out := make([]prompts.InboxFolderUse, len(all))
	for i, f := range all {
		out[i] = prompts.InboxFolderUse{Path: f.Path(), Count: f.Count()}
	}
	return out
}

// folderItemOf is an item as a model reads it, with preview characters of its preview.
func folderItemOf(b *ledger.Book, it record.InboxItem, preview int) prompts.InboxFolderItem {
	return prompts.InboxFolderItem{ID: it.ID, Kind: it.Kind, Source: b.SourceName(it.Source), Title: textfmt.OneLine(it.Title),
		Sender: textfmt.OneLine(it.Sender), Summary: textfmt.OneLine(it.Summary), Preview: textfmt.Clip(textfmt.OneLine(it.Preview), preview)}
}

// RewriteMergedTitle asks the model for the merged row's title and writes it when the row is still the same merge.
func RewriteMergedTitle(ctx context.Context, b *ledger.Book, model FilingModel, id string) {

	row := b.MergedRow(id)
	if row == nil {
		return
	}
	if allowed, err := model.MayRead(ctx, id); err != nil || !allowed {
		return
	}
	in := prompts.InboxMergeTitleInput{}
	for _, it := range row.Rows() {
		in.Items = append(in.Items, folderItemOf(b, it, 200))
	}
	if len(in.Items) == 0 {
		return
	}
	hello := model.Hello(ctx)
	in.Language = answerlang.Of(hello.Locale)
	system := prompts.RenderInboxMergeTitle(prompts.InboxMergeTitle{Owner: hello.Owner, Language: answerlang.Of(hello.Locale)})
	var out struct {
		Title string `json:"title"`
	}
	cctx, cancel := context.WithTimeout(ctx, mergeTitleWait)
	err := model.Ask(cctx, assistantwire.PurposeInboxTriageTitle, system, prompts.RenderInboxMergeTitleInput(in), &out)
	cancel()
	title := textfmt.Clip(textfmt.OneLine(strings.TrimSpace(out.Title)), 40)
	if err != nil || title == "" {
		if err != nil && !model.Disabled(ctx, assistantwire.PurposeInboxTriageTitle) { // switched off: nothing went wrong
			model.Logf("inbox: merge title %s: %v", id, err)
		}
		return
	}
	row.Retitle(ctx, title)
}
