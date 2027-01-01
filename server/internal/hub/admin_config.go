package hub

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The overview page's restart comparison lives in hub/httpauth; the root supplies the disk and running facts and
// the live machine-presence checks. The five admin overview/hub/doctor/restart routes are registered there too.

// diskConfig is hub.json as it is on disk now, with the environment's overrides like the running hub's.
func (h *Hub) diskConfig() (*Config, error) {
	b, err := os.ReadFile(filepath.Join(h.cfg.dir, "hub.json"))
	if err != nil {
		return nil, err
	}
	// The same defaults LoadConfig starts from (no public_url or machines in the file means the default ones).
	cfg := defaultConfig()
	if err := json.Unmarshal(b, cfg); err != nil {
		return nil, err
	}
	cfg.applyEnv()
	return cfg, nil
}

// restartFacts converts a configuration to the comparison's shape. A name is taken at once (machine_rename.go), so it
// does not participate in the restart decision on either side.
func restartFacts(cfg *Config) httpauth.RestartConfig[MachineConfig] {
	facts := httpauth.RestartConfig[MachineConfig]{
		Listen: cfg.Listen, PublicURL: cfg.PublicURL,
		TLSListen: cfg.Public.TLSListen, CertFile: cfg.Public.CertFile, KeyFile: cfg.Public.KeyFile,
		Advertise: cfg.Public.Advertise, AdvertiseIPv6: cfg.Public.AdvertiseIPv6, AdvertiseLAN: cfg.Public.AdvertiseLAN,
	}
	for _, m := range cfg.Machines {
		m.Name = ""
		facts.Machines = append(facts.Machines, httpauth.RestartMachine[MachineConfig]{ID: m.ID, Config: m})
	}
	return facts
}

// pendingRestart lists what hub.json says that the running hub does not do yet: it read the file when it started.
func (h *Hub) pendingRestart(l i18n.Lang) httpauth.RestartView {
	disk, err := h.diskConfig()
	if err != nil {
		return httpauth.RestartView{Reasons: []string{}}
	}
	// A switch to Persona Link, or back, is taken at once (link_switch.go kindLive): the running entry's kind.
	liveKind := map[string]string{}
	for _, mc := range h.cfgEntries() {
		if _, dup := liveKind[mc.ID]; !dup {
			liveKind[mc.ID] = mc.Kind
		}
	}
	running := *h.cfg
	running.Machines = append([]MachineConfig(nil), h.cfg.Machines...)
	for i := range running.Machines {
		if kind, ok := liveKind[running.Machines[i].ID]; ok {
			running.Machines[i].Kind = kind
		}
	}
	running.Machines = append(running.Machines, h.addedLive()...) // added while running: already connecting
	return httpauth.PendingRestart(l, restartFacts(disk), restartFacts(&running), func(id string) httpauth.MachinePresence {
		return httpauth.MachinePresence{
			KeptByManager: h.keptBy(id) != "",
			Known: func() bool {
				return h.knownEntry(id) != nil || h.reg().MachineByID(id) != nil
			},
		}
	})
}
