package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/rpc"
)

const agyProfileDrainKind = "agy.profile_drain"

func drainLocalAgyProfile(home, id string) error {
	current, err := os.UserHomeDir()
	if err != nil || home != current {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, path := range []string{nodeclient.SocketPath(), nodeclient.LegacySocketPath()} {
		if path == "" {
			continue
		}
		entry, err := socketEntry(path)
		if err != nil {
			return err
		}
		if entry == nil {
			continue
		}
		line, err := nodeclient.DialAt(ctx, path, nodeclient.Request{Kind: agyProfileDrainKind, Name: id})
		if errors.Is(err, nodeclient.ErrNoNode) && probeSocket(ctx, path, nil) == nil {
			continue
		}
		var reply struct {
			Drained bool `json:"drained"`
		}
		if err != nil || json.Unmarshal(line, &reply) != nil || !reply.Drained {
			return errors.New("agy-profile: the local node could not confirm that profile workers stopped")
		}
		return nil
	}
	return nil
}

func (n *Node) drainDisabledAgyProfile(id string) bool {
	if !validAgyProfileID(id) {
		return false
	}
	profiles, err := loadAgyProfiles(n.home)
	if err != nil {
		return false
	}
	for _, profile := range profiles {
		if profile.ID == id && profile.Enabled {
			return false
		}
	}
	return n.drainAgyProfile(id) == nil
}

func (n *Node) trackAgyProfileCall(ctx context.Context, id string) (context.Context, func()) {
	return n.agyProfileCalls.Track(ctx, id)
}

func (n *Node) drainAgyProfile(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pending := n.agyProfileCalls.Cancel(id)
	for _, done := range pending {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	n.modelAdapterTable()
	n.adapters.agy.StopProfile(id)
	if n.runtimes == nil {
		return nil
	}
	var peers []*rpc.Peer
	for _, host := range n.runtimes.Ready() {
		if n.isBuiltinAgyRuntime(host) || host.LocalAgyRuntime() {
			peers = append(peers, host.Peer())
		}
	}
	return profile.DrainPeers(ctx, peers, profile.Prefix+id)
}
