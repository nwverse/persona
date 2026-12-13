package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// nodeRepoInventoryCache is the Service's field type (service.go).
type nodeRepoInventoryCache = nodeAdapterCache

type nodeRepositoryAdapters struct {
	devs       Devices
	cache      *nodeRepoInventoryCache
	cachedOnly bool
}

func (s *Service) nodeRepositoryAdapters() nodeRepositoryAdapters {
	return nodeRepositoryAdapters{devs: s.physicalDevices(), cache: &s.nodeRepoInventory}
}

// adapters is n as the inventory and routing's own value.
func (n nodeRepositoryAdapters) adapters() nodeAdapters {
	return newNodeAdapters(n.devs, n.cache, n.cachedOnly)
}

func (n nodeRepositoryAdapters) connections() map[string]time.Time { return n.adapters().connections() }

func (n nodeRepositoryAdapters) missingInventory(online map[string]time.Time) map[string]time.Time {
	return n.adapters().missingInventory(online)
}

func (n nodeRepositoryAdapters) NodeProviders(ctx context.Context) []repository.ProviderInfo {
	return n.adapters().NodeProviders(ctx)
}

type taskRepoMachineKey struct{}

func (s *Service) withTaskRepoMachine(ctx context.Context, taskID string) context.Context {
	if task, ok := s.todoNow(taskID); ok {
		if machine := lastAgent(task).MachineID; machine != "" {
			return context.WithValue(ctx, taskRepoMachineKey{}, machine)
		}
	}
	return ctx
}

// CallAdapter prefers the tool caller's computer, then the task's (withTaskRepoMachine): both are read off ctx here.
func (n nodeRepositoryAdapters) CallAdapter(ctx context.Context, hosts []string, req repositorywire.AdapterCallRequest) (repositorywire.AdapterInfo, repositorywire.AdapterCallResponse, error) {
	taskMachine, _ := ctx.Value(taskRepoMachineKey{}).(string)
	return n.adapters().callAdapter(ctx, toolCallerMachine(ctx), taskMachine, hosts, req)
}
