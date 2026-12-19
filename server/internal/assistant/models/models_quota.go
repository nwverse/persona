package models

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/quota"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A launcher's quota at its gateway (docs/integrations/launchers.md "Quota"): GET /api/v1/launchers/{name}/quota. Which gateway and
// which machine is the launchers' business (here); reading it is the quota plugins' (the hub's, plugins.quota), and
// what they send goes back here with the key (models.launcher_http). Answers are kept a minute: the page opens often,
// the gateways count every read.
//
// A gateway can take seconds to answer, longer than a person keeps the panel open. A read therefore runs to its end
// apart from the request that started it and is remembered even when that request gave up (#35400), one read per
// launcher and machine at a time; an answer past its minute but within quotaStale is given at once while a read
// refreshes it. refresh=1 always waits for a read.

const quotaFresh = time.Minute

// quotaStale is how old a remembered answer may be and still be given at once while a new read runs.
const quotaStale = 10 * time.Minute

// quotaReadTimeout bounds a read once no request waits on it: the route's own budget.
const quotaReadTimeout = 45 * time.Second

type quotaEntry struct {
	report  quota.Report
	machine string
	Cause   error `json:"-"` // why there is no report, for people in the language of the request reading it
	at      time.Time
}

type quotaCache struct {
	mu     sync.Mutex
	m      map[string]quotaEntry
	flight singleflight.Group // one read per launcher and machine
}

func (c *quotaCache) get(name string) (quotaEntry, bool) {
	e, age, ok := c.recall(name)
	return e, ok && age < quotaFresh
}

// recall is the remembered answer for name and its age, however old.
func (c *quotaCache) recall(name string) (quotaEntry, time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.m[name]
	return e, time.Since(e.at), ok
}

func (c *quotaCache) put(name string, e quotaEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]quotaEntry{}
	}
	c.m[name] = e
}

var (
	ErrNoGateway   = i18n.Err("assistant-models_launchers.no_gateway")
	ErrNoLauncher  = errors.New("no such launcher")
	errUnsupported = quota.ErrUnsupported
)

// LauncherQuota reads (or recalls) one launcher's quota; machine picks which machine reads a ~/.zshrc launcher. An
// error is this request's failure (no such launcher, the machine offline, the hub away); a gateway that has nothing to
// read or says no is an entry with its cause.
func (c *Component) LauncherQuota(ctx context.Context, name, machine string, refresh bool) (quotaEntry, error) {
	q := &c.models.quotas
	if e, age, ok := q.recall(name); ok && !refresh && (machine == "" || machine == e.machine) {
		if age >= quotaFresh && age < quotaStale {
			q.flight.DoChan(name+"\x00"+machine, func() (any, error) { return c.readLauncherQuota(ctx, name, machine) })
		}
		if age < quotaStale {
			return e, nil
		}
	}
	got := q.flight.DoChan(name+"\x00"+machine, func() (any, error) { return c.readLauncherQuota(ctx, name, machine) })
	select {
	case r := <-got:
		e, _ := r.Val.(quotaEntry)
		return e, r.Err
	case <-ctx.Done():
		return quotaEntry{}, ctx.Err() // the read goes on and is remembered for the next request
	}
}

// readLauncherQuota reads name's quota apart from the request that asked (bounded by quotaReadTimeout) and remembers
// what it found.
func (c *Component) readLauncherQuota(parent context.Context, name, machine string) (quotaEntry, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), quotaReadTimeout)
	defer cancel()
	e := quotaEntry{at: time.Now()}
	gw, err := c.LauncherHTTP(ctx, name, machine, nil)
	var re *rpc.Error
	switch {
	case errors.As(err, &re) && re.Code == assistantwire.CodeNoLauncher:
		return quotaEntry{}, ErrNoLauncher
	case errors.As(err, &re) && re.Code == assistantwire.CodeMachineOffline:
		return quotaEntry{}, apierr.ErrOffline
	case errors.As(err, &re) && re.Code == assistantwire.CodeNoGateway:
		e.Cause = ErrNoGateway
		if e.machine == "" {
			e.machine = machine // the cache is keyed by name but matched per machine; remember which machine asked
		}
	case err != nil:
		e.Cause = err
	}
	if err == nil {
		where, _ := gw.(map[string]any)
		base, _ := where["base_url"].(string)
		e.machine, _ = where["machine"].(string)
		var res struct {
			Report quota.Report `json:"report"`
		}
		params := map[string]any{"name": name, "machine": e.machine, "base_url": base, "tz": c.host.Location(ctx).String()}
		if err := c.host.AppCall(ctx, assistantwire.AppPlugins, assistantwire.PluginsQuota, params, &res); err != nil {
			if errors.As(err, &re) && re.Code == assistantwire.CodeAssistantOffline {
				return quotaEntry{}, err
			}
			if !strings.Contains(err.Error(), errUnsupported.Error()) && ctx.Err() != nil {
				return quotaEntry{}, err // cancelled: nothing to remember
			}
			e.Cause = err
		} else {
			e.report = res.Report
		}
	}
	c.models.quotas.put(name, e)
	return e, nil
}

// knownGatewaylessLauncher reports whether name is a launcher the machines advertise but launcherViews omits from the
// quota-capable list because it has no gateway address Persona can infer: the plain built-in `claude` (the zshrc merge
// skips the name, builtinClaude is appended only to the /launchers list) and runtime bridge launchers whose source is
// a runtime id such as "orca" (orca-claude/orca-codex/orca-antigravity, synthesized by the Orca bridge with no
// BaseURL). The panel polls these names, so they degrade to the unsupported quota answer instead of a 502 no_launcher.
// A machine filter narrows the scan to the machine the request names; an empty machine scans every snapshot.
func (c *Component) knownGatewaylessLauncher(ctx context.Context, name, machine string) bool {
	for _, m := range c.ZshrcLaunchers(ctx, false) {
		if machine != "" && m.MachineID != machine {
			continue
		}
		for _, l := range m.Launchers {
			if l.Name == name && l.BaseURL == "" {
				return true
			}
		}
	}
	return false
}

func (c *Component) LauncherQuotaRoutes() {
	c.launcherQuotasRoute()
	c.host.Handle("GET /api/v1/launchers/{name}/quota", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()
		e, err := c.LauncherQuota(ctx, r.PathValue("name"), r.URL.Query().Get("machine"), r.URL.Query().Get("refresh") == "1")
		if err != nil {
			apierr.Call(w, err)
			return
		}
		out := map[string]any{"machine": e.machine, "checked_at": e.at.UTC()}
		if e.Cause != nil {
			// Not a failure of this request: the gateway has nothing to read, or said no; the page shows why.
			out["error"] = i18n.Localize(e.Cause, c.RequestCtxLang(r.Context()))
			out["unsupported"] = strings.Contains(e.Cause.Error(), errUnsupported.Error()) || errors.Is(e.Cause, ErrNoGateway)
		} else {
			out["quota"] = e.report
		}
		apierr.WriteJSON(w, out)
	})
}
