// Package callerror is what an error from a call to one of the user's machines, or to an app the hub runs, says about
// what happened on the other side: whether the node marked the write as delivered, whether a node refused a profile
// only Claude Code takes, and whether an app answered that it has no such method. Each reads the error alone, so the
// root package and the components that ask the same question read them here instead of declaring a method for each
// (#24453).
//
// The root's sendUnknown is not here: it reads two of the root's own error types, which the root's node-write path
// constructs, so it stays the schedule's Host method until that path moves.
//
// It computes from the error it is handed, so it is a library: it does nothing of its own for an application layer to
// show (docs/server/architecture.md "Layers").
//
//persona:layer library
package callerror

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	WaitWatchChangedExample = `{"reason":"CI status changes","watch":{"command":"gh run list --limit 1 --json status","trigger":"changed"}}`
	WaitWatchAnyExample     = `{"reason":"CI finishes","watch":{"command":"gh run list --limit 1 --json conclusion","trigger":"match_any","match_any":["success","failure","cancelled"]}}`
	WaitPRExample           = `{"reason":"PR reaches a terminal state","url":"https://github.com/example/project/pull/42","pr_event":"terminal"}`
	WaitDeployExample       = `{"reason":"Hub serves the new commit","deploy_contains":{"environment":"local_hub","repository":"nwverse/persona","commit":"0123456789abcdef0123456789abcdef01234567"}}`
)

// WaitUntilArguments adds example arguments for the condition the caller attempted to supply.
func WaitUntilArguments(err error, hasWatch, hasPR, hasDeploy bool) error {
	example := WaitWatchChangedExample + "\n" + WaitWatchAnyExample
	switch {
	case hasWatch:
	case hasPR:
		example = WaitPRExample
	case hasDeploy:
		example = WaitDeployExample
	default:
		example += "\n" + WaitPRExample + "\n" + WaitDeployExample
	}
	return fmt.Errorf("%w\nExample arguments (adapt identifiers to your task):\n%s", err, example)
}

// Delivered is what err says the node did with a write ("none", "unknown", "yes"), "" when it says nothing.
func Delivered(err error) string {
	var re *rpc.Error
	if !errors.As(err, &re) || len(re.Data) == 0 {
		return ""
	}
	var d struct {
		Delivered string `json:"delivered"`
	}
	if json.Unmarshal(re.Data, &d) != nil {
		return ""
	}
	return d.Delivered
}

// ProfileRefused: the node refused a config_dir because the launcher runs another agent than Claude Code, before
// starting anything (assistantwire.ConfigDirClaudeOnly; its own words, also from a node older than the constant).
func ProfileRefused(err error) bool {
	return err != nil && strings.Contains(err.Error(), assistantwire.ConfigDirClaudeOnly)
}

// GoalSyncUnsupported reports a node old enough to lack guarded goal synchronization. Such a node keeps its previous
// send behavior during a rolling upgrade; transport failures are not compatibility skips.
func GoalSyncUnsupported(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) && (re.Code == proto.CodeNodeOutdated || re.Code == "unsupported") {
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "unknown method "+assistantwire.NodeGoalSync) || strings.Contains(message, "method not found")
}

// Unsupported says whether a connector answered that it has no such method.
func Unsupported(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case "unknown_method", "unsupported", "no_capability":
			return true
		}
	}
	return false
}
