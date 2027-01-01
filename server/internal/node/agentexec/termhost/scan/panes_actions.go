package scan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// What the terminal browser's and the sidebar's context menus change on a computer (docs/integrations/terminal.md "Node menus"):
// close a tab or a pane, split a pane, rename a tab, run an agent in a plain shell pane, and fetch / pull / push in a
// pane's directory. The hub lets only a full device call them. Every call names a pane, tab or workspace the host
// lists; none of them names a directory or a command, so a menu cannot be turned into a way to run anything.

// MaxLabel bounds a tab's new name.
const MaxLabel = 80

// ListedPane is the layout entry of a pane the host lists (a snapshot is taken when the one kept does not have it),
// with the kind of the host it is on.
func (n Browser) ListedPane(ctx context.Context, pane string) (host.Agent, error) {
	if _, err := n.ShellPane(ctx, pane); err != nil {
		return host.Agent{}, err
	}
	for _, l := range n.panes.View().Layouts() {
		for p := range l.Panes() {
			if p.PaneID == pane {
				return p, nil
			}
		}
	}
	return host.Agent{}, &rpc.Error{Code: "pane_gone", Message: fmt.Sprintf("pane %s is not running", pane)}
}

// HostOfKind is the host a tab or workspace id belongs to: the one of that kind, else the engine's.
func (n Browser) HostOfKind(kind string, defaultKind func() string) (host.Host, error) {
	if kind == "" {
		kind = defaultKind()
	}
	h := n.hosts.Get(kind)
	if h == nil {
		return nil, fmt.Errorf("no %s host on this machine", kind)
	}
	return h, nil
}

// listedTab checks that the host lists the tab (refreshing once when it does not: a tab opened a moment ago).
func (n Browser) listedTab(ctx context.Context, h host.Host, tab string) error {
	has := func() bool {
		l, ok := n.panes.View().LayoutOf(h.Kind())
		if ok {
			_, ok = l.Slot(tab)
		}
		return ok
	}
	if tab == "" {
		return errors.New("no tab")
	}
	if has() {
		return nil
	}
	if err := n.refreshHosts(ctx, h); err == nil && has() {
		return nil
	}
	return &rpc.Error{Code: "tab_gone", Message: fmt.Sprintf("tab %s is not running", tab)}
}

// CloseTab closes a tab with every pane in it.
func (n Browser) CloseTab(ctx context.Context, kind, tab string, defaultKind func() string) error {
	h, err := n.HostOfKind(kind, defaultKind)
	if err != nil {
		return err
	}
	c, ok := h.(host.SlotCloser)
	if !ok {
		return termhost.Unsupported(h)
	}
	if err := n.listedTab(ctx, h, tab); err != nil {
		return err
	}
	if err := c.CloseSlot(ctx, tab); err != nil {
		return HostFailure(ctx, "tab_close_failed", err)
	}
	_ = n.refreshHosts(ctx, h)
	return nil
}

// RenameTab renames a tab; a name is one trimmed line.
func (n Browser) RenameTab(ctx context.Context, kind, tab, label string, defaultKind func() string) error {
	label = strings.Join(strings.Fields(label), " ")
	if label == "" || utf8.RuneCountInString(label) > MaxLabel {
		data, _ := json.Marshal(map[string]int{"max": MaxLabel})
		return &rpc.Error{Code: "tab_name_invalid", Message: i18n.T(i18n.From(ctx), "rpc-errors.tab_name_invalid", i18n.Args{"max": MaxLabel}), Data: data}
	}
	h, err := n.HostOfKind(kind, defaultKind)
	if err != nil {
		return err
	}
	org, ok := h.(host.Organizer)
	if !ok {
		return termhost.Unsupported(h)
	}
	if err := n.listedTab(ctx, h, tab); err != nil {
		return err
	}
	if err := org.RenameSlot(ctx, tab, label); err != nil {
		return err
	}
	_ = n.refreshHosts(ctx, h)
	return nil
}

// PaneDir is the directory a pane works in: its foreground program's, else the pane's own.
func PaneDir(p host.Agent) string {
	if p.ForegroundCwd != "" {
		return p.ForegroundCwd
	}
	return p.Cwd
}

// SplitPane splits a pane in the direction ("right": side by side, "down": stacked); the new shell starts in the
// pane's own directory and takes no focus.
func (n Browser) SplitPane(ctx context.Context, pane, direction string) (proto.PaneSplitResult, error) {
	if direction != "right" && direction != "down" {
		return proto.PaneSplitResult{}, errors.New("direction must be right or down")
	}
	p, err := n.ListedPane(ctx, pane)
	if err != nil {
		return proto.PaneSplitResult{}, err
	}
	sp, ref, err := PaneCap[host.Splitter](n.hosts, pane)
	if err != nil {
		return proto.PaneSplitResult{}, err
	}
	created, err := sp.Split(ctx, ref, direction, PaneDir(p))
	if err != nil {
		return proto.PaneSplitResult{}, HostFailure(ctx, "pane_split_failed", err)
	}
	id := created.String()
	_ = n.refreshHosts(ctx) // the new pane is in the layout the terminal call checks
	return proto.PaneSplitResult{Pane: id, Terminal: PanePrefix + id}, nil
}

// ── git in a pane's or workspace's directory ─────────────

const (
	GitOpTimeout = 60 * time.Second
)

// GitDirOf is the directory a git menu item works in: a pane's, or a workspace's own.
func (n Browser) GitDirOf(ctx context.Context, pane, workspace, kind string, defaultKind func() string) (string, error) {
	if pane != "" {
		p, err := n.ListedPane(ctx, pane)
		if err != nil {
			return "", err
		}
		return PaneDir(p), nil
	}
	if workspace == "" {
		return "", errors.New("pane or workspace is required")
	}
	h, err := n.HostOfKind(kind, defaultKind)
	if err != nil {
		return "", err
	}
	space, ok := n.SpaceOf(h.Kind(), workspace)
	if !ok {
		_ = n.refreshHosts(ctx, h)
		space, ok = n.SpaceOf(h.Kind(), workspace)
	}
	if !ok {
		return "", fmt.Errorf("workspace %s is not running", workspace)
	}
	return space.Cwd, nil
}

// GitRun is gitTimed that keeps what git printed on stderr too (push and fetch report there).
func GitRun(ctx context.Context, dir string, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := localws.GitCmd(ctx, dir, args...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := strings.TrimSpace(out.String())
	if err != nil {
		if ctx.Err() != nil {
			return text, fmt.Errorf("git timed out or was canceled: %w", ctx.Err())
		}
		if text == "" {
			text = err.Error()
		}
		return text, fmt.Errorf("git %s: %s", args[0], clip(text))
	}
	return text, nil
}

func clip(s string) string { return localws.ClipGitOutput(s) }

// The refusals of panes.git and git.pull (#1888). The hub says each in the client's language (apierr rpcFailureKeys,
// i18n rpc-errors) and keeps the node's words, git's included, as the detail; the *_failed ones are said with git's own
// words, which name the reason.
const (
	GitOpNoDirectory    = "no_directory"
	GitOpNotRepo        = "not_a_repository"
	GitOpDetached       = "detached_head"
	GitOpNoUpstream     = "no_upstream"
	GitOpUncommitted    = "uncommitted_changes"
	GitOpNotFastForward = "not_fast_forward"
	GitOpPushRejected   = "push_rejected"
	GitOpPullFailed     = "pull_failed"
	GitOpPushFailed     = "push_failed"
	GitOpFetchFailed    = "fetch_failed"
)

// Repository provides the branch facts and fast-forward operation owned by the workspace.
type Repository interface {
	Branch(context.Context, string) (Branch, error)
	Pull(context.Context, string) (bool, error)
}

type Branch struct {
	repo, gone           bool
	root, name, upstream string
	ahead                int
}

func NewBranch(repo bool, root, name, upstream string, ahead int, gone bool) Branch {
	return Branch{repo: repo, root: root, name: name, upstream: upstream, ahead: ahead, gone: gone}
}

// GitOp runs fetch, pull or push in dir. It never forces anything: a pull only fast-forwards and refuses a dirty
// tree (gitPull), a push sends the branch to its own upstream branch by an explicit refspec with no "+" (a
// configured forcing refspec does not apply), a fetch only updates remote-tracking refs. Not a repository: refused.
// What came of it is an outcome the clients say in their language, with an English message for older ones.
func GitOp(ctx context.Context, service Repository, dir, op string) (proto.PaneGitResult, error) {
	res := proto.PaneGitResult{Op: op}
	if strings.TrimSpace(dir) == "" {
		return res, sessionexec.Refusal(GitOpNoDirectory, "the folder of this pane is not known", nil)
	}
	ctx, cancel := context.WithTimeout(ctx, GitOpTimeout+15*time.Second)
	defer cancel()
	st, err := service.Branch(ctx, dir)
	if err != nil {
		return res, err
	}
	if !st.repo {
		return res, sessionexec.Refusal(GitOpNotRepo, "the folder is not in a Git repository", nil)
	}
	switch op {
	case "fetch":
		out, err := GitRun(ctx, st.root, GitOpTimeout, "fetch", "--no-recurse-submodules")
		if err != nil {
			return res, sessionexec.Refusal(GitOpFetchFailed, err.Error(), nil)
		}
		res.Outcome, res.Message, res.Output = proto.GitOutcomeFetched, "Fetched", clip(out)
	case "pull":
		updated, err := service.Pull(ctx, st.root)
		if err != nil {
			return res, err
		}
		res.Outcome, res.Message = proto.GitOutcomeUpToDate, "Already up to date"
		if updated {
			res.Outcome, res.Message = proto.GitOutcomePulled, "Pulled the latest commits"
		}
	case "push":
		if st.name == "" {
			return res, sessionexec.Refusal(GitOpDetached, "HEAD is detached: switch to a branch first", nil)
		}
		if st.upstream == "" {
			return res, sessionexec.Refusal(GitOpNoUpstream, st.name+" has no upstream branch", nil)
		}
		// a deleted upstream counts nothing ahead: the push below publishes the branch there again
		if st.ahead == 0 && !st.gone {
			res.Outcome, res.Message = proto.GitOutcomeNothingToPush, "No commits to push"
			return res, nil
		}
		remote, err := GitRun(ctx, st.root, 10*time.Second, "config", "--get", "branch."+st.name+".remote")
		if err != nil || remote == "" || strings.HasPrefix(remote, "-") {
			return res, sessionexec.Refusal(GitOpNoUpstream, "the remote of "+st.name+"'s upstream is not configured", nil)
		}
		merge, err := GitRun(ctx, st.root, 10*time.Second, "config", "--get", "branch."+st.name+".merge")
		if err != nil || !strings.HasPrefix(merge, "refs/heads/") {
			return res, sessionexec.Refusal(GitOpNoUpstream, "the upstream branch of "+st.name+" is not configured", nil)
		}
		out, err := GitRun(ctx, st.root, GitOpTimeout, "push", remote, "refs/heads/"+st.name+":"+merge)
		if err != nil {
			code := GitOpPushFailed
			if low := strings.ToLower(err.Error()); strings.Contains(low, "[rejected]") || strings.Contains(low, "non-fast-forward") ||
				strings.Contains(low, "fetch first") {
				code = GitOpPushRejected
			}
			return res, sessionexec.Refusal(code, err.Error()+" (nothing was forced)", nil)
		}
		res.Outcome, res.Message, res.Output = proto.GitOutcomePushed, "Pushed", clip(out)
	default:
		return res, errors.New("op must be fetch, pull or push")
	}
	return res, nil
}
