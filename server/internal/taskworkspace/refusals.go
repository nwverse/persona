package taskworkspace

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// StartFailedForSure reports whether a start error says nothing of the process
// running (a refusal with delivered none) and no tab was kept for it.
func StartFailedForSure(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	var delivery struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(re.Data, &delivery)
	if delivery.Delivered != "none" {
		return false
	}
	var kept struct {
		Pane      string `json:"pane"`
		KeptUntil string `json:"kept_until"`
	}
	if json.Unmarshal(re.Data, &kept) == nil && (kept.Pane != "" || kept.KeptUntil != "") {
		return false
	}
	return true
}

// EngineCannotPrepare reports that the selected engine cannot create the requested worktree.
func EngineCannotPrepare(err error) bool {
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == proto.CodeWorktreeUnsupported
}

// RepositoryWithoutCommits reports that a checkout cannot be prepared because the repository has no commit yet.
func RepositoryWithoutCommits(err error) bool {
	if p, ok := errors.AsType[*Problem](err); ok {
		return p.Code == "no_commits"
	}
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == proto.CodeWorktreeNoCommits
}

// PathTaken returns the path in a worktree path-taken refusal.
func PathTaken(err error) (string, bool) {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeWorktreePathTaken {
		return "", false
	}
	var data struct{ Path string }
	_ = json.Unmarshal(re.Data, &data)
	return data.Path, data.Path != ""
}
