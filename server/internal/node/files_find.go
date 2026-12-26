package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/machineops/local/filescan"
)

// fs.find: every file under a directory, as paths relative to it, for the web client's ⌘K file search (docs/web/web.md
// "Command palette"). The listing engine lives in machineops/local/filescan and the bounded single-flight cache lives
// in machineops/local.FindCache; this file keeps the node path resolution, guard, cache handle and RPC shape.

// FindResult is the list fs.find returns on the wire.
type FindResult struct {
	Cwd       string   `json:"cwd"`
	Files     []string `json:"files"`
	Truncated bool     `json:"truncated"`
	Source    string   `json:"source"` // "git" or "walk"
}

var finds = filelocal.NewFindCache()

func (n *Node) findFiles(ctx context.Context, dir string, limit int) (*FindResult, error) {
	if limit <= 0 || limit > filescan.MaxFiles {
		limit = filescan.MaxFiles
	}
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("empty path")
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		dir = filepath.Join(n.home, strings.TrimPrefix(dir, "~"))
	}
	asked := filepath.Clean(dir)
	real, err := n.realPath(absPath(asked))
	if err != nil {
		return nil, readMissing(explainDenied(asked, n.home, err))
	}
	st, err := os.Stat(real)
	if err != nil {
		return nil, readMissing(explainDenied(asked, n.home, err))
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("not a directory: %s", asked)
	}

	key := filelocal.FindKey(real, limit)
	e, owner := finds.Get(key, time.Now())
	if owner {
		go func() {
			// Not tied to the first caller's request: others may be waiting on this list.
			lctx, cancel := context.WithTimeout(context.Background(), filescan.GitBudget+filescan.WalkBudget)
			defer cancel()
			r := filescan.NewScanner(n.home, n.offLimitsResolved).List(lctx, real, limit)
			res := &FindResult{Files: r.Files(), Truncated: r.Truncated(), Source: r.Source()}
			finds.Finish(key, e, res, nil, time.Now())
		}()
	}
	if err := e.Wait(ctx); err != nil {
		return nil, err
	}
	if e.Err != nil {
		return nil, e.Err
	}
	cached := e.Res.(*FindResult)
	out := *cached
	out.Cwd = asked
	out.Files = slices.Clone(cached.Files) // the list is shared with later callers
	return &out, nil
}
