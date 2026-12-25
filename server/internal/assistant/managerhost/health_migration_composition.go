package managerhost

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/wireids"
)

type healthMigrationInspector struct {
	manager **extmgr.Manager
}

func (i healthMigrationInspector) InspectHealthMigrationTarget(ctx context.Context) (healthhost.MigrationInstallation, error) {
	if i.manager == nil || *i.manager == nil {
		return healthhost.MigrationInstallation{}, errors.New("extension manager is unavailable")
	}
	return (*i.manager).InspectClaimedMigrationTarget(ctx, healthhost.ClaimedModule(nil).Contract())
}

type healthMigrationDrain struct {
	manager **extmgr.Manager
}

func (d healthMigrationDrain) DrainLegacyHealth(ctx context.Context) error {
	if d.manager == nil || *d.manager == nil {
		return errors.New("extension manager is unavailable")
	}
	report := (*d.manager).DrainExtensions(ctx, extmgr.ExtensionDrainRequest{
		Action:       "drain",
		Reason:       "health_claim",
		ExtensionIDs: []wireids.ExtensionID{wireids.ExtensionID(healthhost.ProviderID)},
	})
	if !report.AllSafe || !report.Drained {
		for _, item := range report.Extensions {
			if item.Error != "" {
				return errors.New(item.Error)
			}
		}
		return errors.New("health extension did not drain safely")
	}
	return nil
}

func (d healthMigrationDrain) ResumeLegacyHealth(ctx context.Context) error {
	if d.manager == nil || *d.manager == nil {
		return errors.New("extension manager is unavailable")
	}
	report := (*d.manager).ResumeExtensions(ctx, []string{healthhost.ProviderID})
	if !report.AllSafe || !report.Drained {
		for _, item := range report.Extensions {
			if item.Error != "" {
				return errors.New(item.Error)
			}
		}
		return errors.New("health extension resume did not complete")
	}
	return nil
}

func (d healthMigrationDrain) StartClaimedHealth(ctx context.Context) error {
	return d.ResumeLegacyHealth(ctx)
}

type healthMigrationConverter struct {
	manager **extmgr.Manager
	mu      sync.Mutex
	process *extmgr.OfflineMigrationProcess
}

func (c *healthMigrationConverter) ConvertHealthLegacy(ctx context.Context, domain string,
	input json.RawMessage) (healthhost.MigrationDomainResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.manager == nil || *c.manager == nil {
		return healthhost.MigrationDomainResult{}, errors.New("extension manager is unavailable")
	}
	if c.process == nil {
		installation, err := (*c.manager).InspectClaimedMigrationTarget(ctx, healthhost.ClaimedModule(nil).Contract())
		if err != nil {
			return healthhost.MigrationDomainResult{}, err
		}
		process, err := (*c.manager).StartOfflineMigrationConverter(ctx, installation.Target, "", "")
		if err != nil {
			return healthhost.MigrationDomainResult{}, err
		}
		c.process = process
	}
	return c.process.ConvertMigrationDomain(ctx, domain, input)
}

func (c *healthMigrationConverter) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.process == nil {
		return nil
	}
	err := c.process.Close()
	c.process = nil
	return err
}

func newHealthClaimMigrationService(managerID string, store extmgr.Store,
	manager **extmgr.Manager) extmgr.ClaimMigrationService {
	database, ok := store.(*db.DB)
	if !ok || database == nil || managerID == "" {
		return nil
	}
	service, err := healthhost.NewMigrationService(
		managerID,
		database,
		healthMigrationInspector{manager: manager},
		&healthMigrationConverter{manager: manager},
		healthMigrationDrain{manager: manager},
		healthhost.WithMigrationTriggerEnabled(),
	)
	if err != nil {
		return nil
	}
	return service
}
