package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extension/negotiation"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const memoryContractVersion = 2

var errMemoryLegacyContract = errors.New("the memory source only answers the legacy read")

type memoryProcessCaller struct {
	proc       *host.Proc
	generation uint64
}

func (c memoryProcessCaller) Call(ctx context.Context, method string, params, out any) error {
	return c.proc.CallInRun(ctx, c.generation, method, params, out)
}

func (t *memorySourcesTracker) processCaller(hp *hubExtension, id string, ctx context.Context) (memoryCaller, uint64, negotiation.Set, error) {
	if t.caller != nil {
		caller := t.caller(id)
		if caller == nil {
			return nil, 0, nil, host.ErrNotRunning
		}
		return caller, t.procGeneration(hp), nil, nil
	}
	if hp == nil || hp.proc == nil {
		return nil, 0, nil, host.ErrNotRunning
	}
	p := hp.proc
	gen := p.Generation()
	if gen == 0 {
		state, _ := p.Status()
		if !p.Spec().OnCall && state != host.StateStarting {
			return nil, 0, nil, host.ErrNotRunning
		}
		release := p.Hold()
		defer release()
		if err := p.Wait(ctx); err != nil {
			return nil, 0, nil, err
		}
		gen = p.Generation()
	}
	res, ok := p.Result()
	if !ok || gen == 0 || p.Generation() != gen {
		return nil, 0, nil, errMemorySourceChanged
	}
	return memoryProcessCaller{proc: p, generation: gen}, gen, res.HostCapabilities, nil
}

type memoryEntriesV2 = ext.MemoryEntriesParams

func memoryAudience(space string, private bool) string {
	if space != "" && space != "main" {
		if id, ok := strings.CutPrefix(space, "guest-"); ok {
			return "guest:" + id
		}
		return "space:" + space
	}
	if private {
		return ext.MemoryScopeOwner
	}
	return ext.MemoryScopeWorker
}

type memoryV2Caller struct {
	memoryCaller
	dataset              string
	answerMost           int
	includeAssistantOnly bool
}

func (c memoryV2Caller) Call(ctx context.Context, method string, params, out any) error {
	p := params.(wire.MemoryEntriesParams)
	project := ""
	if len(p.Projects) == 1 {
		project = p.Projects[0]
	}
	private := c.includeAssistantOnly && mainSpace(p.Space) == ""
	visibility := ext.MemoryShared
	if private {
		visibility = ext.MemoryPrivate
	}
	err := c.memoryCaller.Call(ctx, method, memoryEntriesV2{
		Scope: memoryAudience(p.Space, private), Project: project, Visibility: visibility,
		MemoryEntriesParams: p, ContractVersion: memoryContractVersion, Dataset: c.dataset,
		IncludeAssistantOnly: private,
	}, out)
	if err != nil {
		var remote *rpc.Error
		if p.After == "" && errors.As(err, &remote) &&
			(remote.Code == extension.CodeUnsupported || remote.Code == extension.CodeUnknownMethod ||
				strings.Contains(strings.ToLower(remote.Message), "unknown field") &&
					(strings.Contains(remote.Message, "contract_version") || strings.Contains(remote.Message, "dataset_id"))) {
			return errMemoryLegacyContract
		}
		return err
	}
	raw := *out.(*json.RawMessage)
	if len(raw) > c.answerMost {
		return ErrMemoryResponseTooLarge
	}
	var ack struct {
		Version int    `json:"contract_version"`
		Dataset string `json:"dataset_id"`
	}
	if err := json.Unmarshal(raw, &ack); err != nil {
		return errors.New("invalid memory contract response")
	}
	if p.After == "" && ack.Version == 0 && ack.Dataset == "" {
		return errMemoryLegacyContract
	}
	if ack.Version != memoryContractVersion || ack.Dataset != c.dataset {
		return errors.New("memory response does not match its negotiated contract or dataset")
	}
	return nil
}

func readMemoryEngine(ctx context.Context, caller memoryCaller, capabilities negotiation.Set, legacy bool, b MemoryReadBounds, binding memoryEngineBinding, scene memorySceneRead, r *MemorySourceRead) (tried, downgraded bool) {
	n := capabilities.Negotiate(negotiation.Request{
		Capability: negotiation.MemoryEntriesContract, Contribution: binding.Contribution, Method: extwire.MethodMemoryEntries,
		MaxVersion: memoryContractVersion, MaxDeadlineMS: b.CallTimeout.Milliseconds(),
	})
	if !legacy && n.Version == memoryContractVersion {
		if n.DeadlineMS > 0 {
			b.CallTimeout = min(b.CallTimeout, time.Duration(n.DeadlineMS)*time.Millisecond)
		}
		p := scene.MemoryEntriesParams
		p.Contribution = binding.Contribution
		if !binding.ShareQuery {
			p.Query, p.Projects = "", nil
		}
		v2 := memoryV2Caller{memoryCaller: caller, dataset: binding.Dataset, answerMost: b.AnswerMost, includeAssistantOnly: scene.includeAssistantOnly}
		r.Pages, r.Err = readMemoryQuery(ctx, v2, &p, b, &r.Drops)
		if !errors.Is(r.Err, errMemoryLegacyContract) {
			r.SceneMatched = r.Err == nil && strings.TrimSpace(p.Query) != ""
			return true, false
		}
		r.Drops = nil
		downgraded = true
	}
	if !binding.AllowLegacyPool {
		r.Err = errMemoryReadNotGranted
		return false, downgraded
	}
	r.Pages, r.Err = readMemoryPagesCollect(ctx, caller, binding.Contribution, b, &r.Drops)
	return true, downgraded
}
