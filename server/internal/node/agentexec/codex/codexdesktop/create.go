package codexdesktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/nodeclient"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

var BundledCodexCLIs = func() []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	return codexstart.MacCLIs(os.Stat)
}

var StartChat = func(ctx context.Context, cli, home, dir, title string) (string, error) {
	return startProjectChat(ctx, cli, home, dir, title, "")
}

func startProjectChat(ctx context.Context, cli, home, dir, title, projectID string) (string, error) {
	return seedWithSettings(ctx, cli, home, dir, title, projectID, "", "")
}

// Apply settings only while creating a new thread, before the desktop owns it.
func seedWithSettings(ctx context.Context, cli, home, dir, title, projectID, model, effort string) (string, error) {
	thread := ""
	err := WithServer(ctx, cli, home, dir, func(call AppCall) error {
		if err := CheckSeedEffort(ctx, call, model, effort); err != nil {
			return err
		}
		params := map[string]string{"cwd": dir}
		projects, err := ListProjects(ProjectCall(call))
		if err != nil {
			var rpcErr *serverError
			if projectID != "" || !errors.As(err, &rpcErr) || rpcErr.Code != -32601 {
				return err
			}
		} else {
			project, err := SelectProject(projects, dir, projectID, func(p string) string { return localpath.ResolveExisting(p, filepath.EvalSymlinks) })
			if err != nil {
				return err
			}
			if project != "" {
				params["projectId"] = project
			}
		}
		var started struct {
			Thread struct {
				ID string `json:"id"`
			} `json:"thread"`
		}
		if err := call("thread/start", params, &started); err != nil {
			var rejected *serverError
			if !errors.As(err, &rejected) {
				return uncertain(fmt.Errorf("the desktop may have created the chat before its response was lost: %w", err))
			}
			return err
		}
		if !nodeclient.ValidSessionID(started.Thread.ID) {
			return errors.New("thread/start: no valid thread")
		}
		thread = started.Thread.ID
		return FinishSeed(call, thread, title, model, effort)
	})
	return thread, err
}
