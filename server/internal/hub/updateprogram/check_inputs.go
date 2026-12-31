package updateprogram

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/updatelayers"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// RequestClient is the Hub-verified client identity from a request. Version and build are normalized exactly once
// at this boundary; principal ID comes from the authenticated context.
type RequestClient = requestClient

type requestClient struct {
	Platform       string
	Channel        string
	Version        string
	Build          int64
	ClientProtocol int
	MinHubProtocol int
}

// UpgradeRequester normalizes the client that asked for an update check.
func UpgradeRequester(principalID string, c RequestClient) Requester {
	version, build, _ := strings.Cut(c.Version, "+")
	if c.Build > 0 {
		build = strconv.FormatInt(c.Build, 10)
	}
	return NewRequester(principalID, assistantwire.ClientApp{
		Platform: ClientAppPlatform(c.Platform), Channel: ClientAppChannel(c.Channel),
		Version: VersionToken(version), Build: VersionToken(build),
		ClientProtocol: c.ClientProtocol, MinHubProtocol: c.MinHubProtocol,
	})
}

// RegisteredDeviceNames selects non-revoked, unexpired device credentials for the client-impact inventory.
func RegisteredDeviceNames(tokens []db.DeviceToken, now time.Time) map[string]string {
	return installupgrade.RegisteredDevices(tokens, now)
}

// LayerManager is one connected manager's switch facts.
type LayerManager = layerManager

type layerManager struct {
	ID     string
	Name   string
	Switch *assistantwire.SwitchStatus
}

// LayerNode is one computer's deployment facts.
type LayerNode = layerNode

type layerNode struct {
	ID, Name, DeployPhase string
	LegacyRunners         int
}

// LayerInputs constructs the status layer inputs from the roster snapshots the Hub gathered. It takes no locks and
// performs no I/O, so it may run after the Hub released them.
func LayerInputs(managers []LayerManager, nodes []LayerNode) ([]updatelayers.ManagerInput, []updatelayers.NodeInput) {
	var ms []updatelayers.ManagerInput
	for _, p := range managers {
		ms = append(ms, updatelayers.NewManagerInput(p.ID, p.Name, true, p.Switch))
	}
	var ns []updatelayers.NodeInput
	for _, m := range nodes {
		ns = append(ns, updatelayers.NewNodeInput(m.ID, m.Name, m.DeployPhase, m.LegacyRunners))
	}
	return ms, ns
}

// DatabaseTargetConfig is the hub.json database topology input for a controlled backup target.
type DatabaseTargetConfig = databaseTargetConfig

type databaseTargetConfig struct {
	DatabaseURL string
	ConfigDir   string
	Topology    AssistantTopologyConfig
}

// SelectDatabaseTarget selects the database/window target for a hub or manager backup part.
func SelectDatabaseTarget(cfg DatabaseTargetConfig, part string) (backup.Target, error) {
	return ControlledDatabaseTarget(cfg.DatabaseURL, cfg.ConfigDir, cfg.Topology, part)
}

// DeviceTokenStore is the part of the Hub store needed by UpgradeDeviceNames.
type DeviceTokenStore interface {
	DeviceTokens(ctx context.Context) ([]db.DeviceToken, error)
}

// UpgradeDeviceNames reads registered device names unless there is no store yet.
func UpgradeDeviceNames(ctx context.Context, store DeviceTokenStore, now time.Time) (map[string]string, error) {
	if store == nil {
		return nil, nil
	}
	tokens, err := store.DeviceTokens(ctx)
	if err != nil {
		return nil, err
	}
	return RegisteredDeviceNames(tokens, now), nil
}

// ProjectLiveClient completes a connected client's app projection. The base app comes from the Hub's shared hello
// decoding; release channel and protocol floors come from the same verified metadata.
func ProjectLiveClient(id, role string, app assistantwire.ClientApp, platform, channel string, clientProtocol, minHubProtocol int) LiveClient {
	app.Platform, app.Channel = ClientAppPlatform(platform), ClientAppChannel(channel)
	app.ClientProtocol, app.MinHubProtocol = max(0, clientProtocol), max(0, minHubProtocol)
	return LiveClient{ID: id, Role: role, App: app}
}
