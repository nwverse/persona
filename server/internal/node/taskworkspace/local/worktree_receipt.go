package local

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// WorktreeCreateParams is worktree.create's request (worktree.go): Composer asks for the composer's variant, AutoName for
// a host-generated branch and path, ParentWorkspaceID is independent of the Git source.
type WorktreeCreateParams struct {
	Composer          bool   `json:"composer"`
	Kind              string `json:"kind"`
	WorkspaceID       string `json:"workspace_id"`
	Cwd               string `json:"cwd"`
	Branch            string `json:"branch"`
	Path              string `json:"path"`
	ParentWorkspaceID string `json:"parent_workspace_id"`
	AutoName          bool   `json:"auto_name"`
	// ForAgent: the assistant makes this worktree for an Agent it starts there, so its first shell is Persona's
	// (finished_close.go, #10624). The user's "New worktree…" never sends it.
	ForAgent bool `json:"for_agent"`
	// OpenWorkspace defaults to true. A grouped herdr or Orca task sets false for a checkout whose Agent tab opens in the
	// task's shared workspace instead (#4786).
	OpenWorkspace *bool `json:"open_workspace,omitempty"`
	// WorkspaceKey identifies a fixed-path checkout, independently of the worker launch.
	WorkspaceKey string `json:"workspace_key,omitempty"`
}

// ValidateWorkspaceKey runs before dispatch to the composer or automatic
// naming path. Only the fixed-path Agent operation supports a durable key.
func (in WorktreeCreateParams) ValidateWorkspaceKey() error {
	if in.WorkspaceKey != "" && (!in.ForAgent || in.Composer || in.AutoName || in.WorkspaceID != "" ||
		in.Cwd == "" || in.ParentWorkspaceID != "" || !filepath.IsAbs(in.Path) || filepath.Clean(in.Path) != in.Path) {
		return errors.New("invalid fixed worktree request")
	}
	return nil
}

type checkoutReceipt struct {
	Request, Source, Common, Destination, InitialHead string
	Reserved, Checkout, GitDir                        string
	Result                                            proto.WorktreeCreateResult
}

// CreateWorktreeOnce serializes explicit Agent checkouts across processes. Only
// a matching node journal can authorize reuse of a nonempty destination.
func (n *Service) CreateWorktreeOnce(ctx context.Context, in WorktreeCreateParams, reserve bool, create func() (proto.WorktreeCreateResult, error)) (proto.WorktreeCreateResult, error) {
	if in.WorkspaceKey == "" {
		return create()
	}
	var empty proto.WorktreeCreateResult
	if err := in.ValidateWorkspaceKey(); err != nil {
		return empty, err
	}
	root, err := n.ControlDir("task-workspaces")
	if err != nil {
		return empty, err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return empty, err
	}
	key := filepath.Join(root, "checkout-"+taskworkspace.Hash(in.WorkspaceKey))
	dest := realPath(in.Path)
	for _, name := range []string{key, filepath.Join(root, "root-"+taskworkspace.Hash(dest))} {
		if err := managedworkspace.NoLinks(name + ".lock"); err != nil {
			return empty, err
		}
		release, err := link.LockFile(name+".lock", true)
		if err != nil {
			return empty, err
		}
		defer release()
	}
	file := key + ".json"
	if err := managedworkspace.NoLinks(file); err != nil {
		return empty, err
	}
	source, err := RepoAt(ctx, proto.ExpandHome(in.Cwd, n.home))
	if err != nil {
		return empty, err
	}
	common, err := managedworkspace.ReadGit(ctx, source.root, "rev-parse", "--git-common-dir")
	if err != nil {
		return empty, err
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(source.root, common)
	}
	common = realPath(common)
	origin, err := FileID(common)
	if err != nil {
		return empty, err
	}
	var receipt checkoutReceipt
	raw, err := os.ReadFile(file)
	switch {
	case err == nil:
		if json.Unmarshal(raw, &receipt) != nil || receipt.Request != taskworkspace.Hash(in) || receipt.Source != source.root || receipt.Common != origin || receipt.Destination != dest {
			return empty, pathTakenError(ctx, in.Path)
		}
		if receipt.Reserved != "" {
			if id, err := FileID(in.Path); err != nil || id != receipt.Reserved {
				return empty, pathTakenError(ctx, in.Path)
			}
		}
		if receipt.Result.Path != "" || managedworkspace.CheckRegistration(ctx, dest, common, false) == "" {
			return receipt.confirm(ctx, file, in, common)
		}
		if _, err := n.CheckoutPath(ctx, source.root, in.Path); err != nil {
			return empty, err
		}
	case errors.Is(err, os.ErrNotExist):
		// A failed first check must never leave an intent that can adopt
		// someone else's existing checkout on the next request.
		if _, err := n.CheckoutPath(ctx, source.root, in.Path); err != nil {
			return empty, err
		}
		if err := CheckBranch(ctx, source.root, in.Branch); err != nil {
			return empty, err
		}
		head, err := managedworkspace.RefTip(ctx, common, "refs/heads/"+in.Branch)
		if err != nil {
			return empty, err
		}
		if head == "" {
			head, err = managedworkspace.ReadGit(ctx, source.root, "rev-parse", "HEAD")
			if err != nil {
				return empty, err
			}
		}
		receipt = checkoutReceipt{Request: taskworkspace.Hash(in), Source: source.root, Common: origin, Destination: dest, InitialHead: head}
		// Git accepts an empty directory, so pin its identity before add.
		// Native engines can require a missing path. Never pre-create for them.
		if reserve {
			if err := os.MkdirAll(in.Path, 0700); err != nil {
				return empty, err
			}
			receipt.Reserved, err = FileID(in.Path)
			if err != nil {
				return empty, err
			}
		}
		if err := WriteReceipt(file, receipt); err != nil {
			return empty, err
		}
	default:
		return empty, err
	}
	result, err := create()
	if err != nil {
		return empty, err
	}
	if result.Path == "" || realPath(result.Path) != dest || result.Branch != in.Branch {
		return empty, pathTakenError(ctx, in.Path)
	}
	receipt.Result = result
	return receipt.confirm(ctx, file, in, common)
}

// An interruption inside the host may leave only the intent. In that case
// require the exact linked registration, checkout branch and frozen commit.
// A completed receipt additionally pins both directories by filesystem ID.
func (r *checkoutReceipt) confirm(ctx context.Context, file string, in WorktreeCreateParams, common string) (proto.WorktreeCreateResult, error) {
	var empty proto.WorktreeCreateResult
	dest := r.Destination
	checkout, err := FileID(in.Path)
	if err != nil || r.Reserved != "" && r.Reserved != checkout || managedworkspace.CheckRegistration(ctx, dest, common, false) != "" {
		return empty, pathTakenError(ctx, in.Path)
	}
	branch, err := managedworkspace.ReadGit(ctx, dest, "symbolic-ref", "HEAD")
	if err != nil || branch != "refs/heads/"+in.Branch {
		return empty, pathTakenError(ctx, in.Path)
	}
	dir, err := managedworkspace.ReadGit(ctx, dest, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return empty, err
	}
	admin, err := FileID(dir)
	if err != nil {
		return empty, err
	}
	if r.Checkout != "" {
		if checkout != r.Checkout || admin != r.GitDir || r.Result.Branch != in.Branch || realPath(r.Result.Path) != dest {
			return empty, pathTakenError(ctx, in.Path)
		}
		return r.Result, nil
	}
	if r.Result.Path == "" {
		head, err := managedworkspace.ReadGit(ctx, dest, "rev-parse", "HEAD")
		if err != nil || head != r.InitialHead {
			return empty, pathTakenError(ctx, in.Path)
		}
		r.Result = proto.WorktreeCreateResult{Path: in.Path, Branch: in.Branch}
	}
	r.Checkout, r.GitDir = checkout, admin
	if err := WriteReceipt(file, r); err != nil {
		return empty, &rpc.Error{Code: "worktree_receipt_pending", Message: err.Error(), Data: json.RawMessage(`{"delivered":"unknown"}`)}
	}
	return r.Result, nil
}
