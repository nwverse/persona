package doctor

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/nodeclient"
)

// ObserveCodexThreads reads one app-server's loaded threads without resuming/joining a thread, canceling asks or
// replacing the normal display cache. An unread loaded thread is unknown, never an idle copy from a previous refresh.
// instance and generation name the connection call goes over; pending is, read together, whether that connection is
// ready and the thread of each interaction waiting on it. The caller owns the total read deadline.
func ObserveCodexThreads(ctx context.Context, instance, generation string,
	call func(context.Context, string, any, any) error, pending func() (ready bool, threads []string)) (UpdateCodexObservation, error) {
	out := UpdateCodexObservation{Instance: instance, Generation: generation, Threads: []UpdateCodexThread{}}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if ready, _ := pending(); !ready || instance == "" || generation == "" {
		return out, errors.New("app-server source identity is not ready")
	}
	ids, err := nodekit.LoadedForUpdate(ctx, call)
	if err != nil {
		return out, fmt.Errorf("read complete loaded thread inventory: %w", err)
	}
	slices.Sort(ids)
	for i, id := range ids {
		if !nodeclient.ValidSessionID(id) || i > 0 && id == ids[i-1] {
			return out, errors.New("invalid or duplicate loaded thread identity")
		}
		thread, err := readCodexThread(ctx, call, id)
		if err != nil {
			return out, err
		}
		out.Threads = append(out.Threads, thread)
	}
	finalIDs, err := nodekit.LoadedForUpdate(ctx, call)
	if err != nil {
		return out, fmt.Errorf("recheck loaded thread inventory: %w", err)
	}
	slices.Sort(finalIDs)
	if !slices.Equal(ids, finalIDs) {
		return out, errors.New("loaded thread inventory changed while being read")
	}
	ready, waiting := pending()
	for i := range out.Threads {
		for _, thread := range waiting {
			if thread == out.Threads[i].ID {
				out.Threads[i].PendingInteractions++
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if !ready {
		return out, errors.New("app-server disconnected during activity read")
	}
	rev := UpdateDigest(out)
	if rev == "" {
		return out, errors.New("marshal update observation")
	}
	out.Revision = rev
	return out, nil
}

// readCodexThread keeps activity and identity only. Conversation previews, prompts, titles and transcript paths do not
// belong in an update receipt.
func readCodexThread(ctx context.Context, call func(context.Context, string, any, any) error, id string) (UpdateCodexThread, error) {
	var response struct {
		Thread struct {
			ID             string `json:"id"`
			ParentThreadID string `json:"parentThreadId"`
			Ephemeral      bool   `json:"ephemeral"`
			Turns          []struct {
				Status string `json:"status"`
			} `json:"turns"`
			Status struct {
				Type        string   `json:"type"`
				ActiveFlags []string `json:"activeFlags"`
			} `json:"status"`
		} `json:"thread"`
	}
	if err := call(ctx, "thread/read", map[string]any{"threadId": id, "includeTurns": true}, &response); err != nil {
		return UpdateCodexThread{}, fmt.Errorf("loaded thread activity unavailable: %w", err)
	}
	d := response.Thread
	if d.ID != id {
		return UpdateCodexThread{}, errors.New("loaded thread read identity conflicts")
	}
	turnStatuses := make([]string, len(d.Turns))
	for i, turn := range d.Turns {
		turnStatuses[i] = turn.Status
	}
	background, revision, err := nodekit.UpdateBackground(ctx, call, id)
	if err != nil {
		return UpdateCodexThread{}, err
	}
	return UpdateCodexThread{
		ID:                  id,
		Status:              ClassifyCodexThreadStatus(d.Status.Type, d.Status.ActiveFlags, turnStatuses),
		Ephemeral:           d.Ephemeral,
		ParentThreadID:      d.ParentThreadID,
		BackgroundTerminals: background,
		BackgroundRevision:  revision,
	}, nil
}
