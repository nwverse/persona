// Package modelbulk serves bulk model switching and override reset routes for Settings › Model configuration:
// previewing and atomically applying one provider/model/effort across all compatible global purposes, overridden
// sub-purposes and active-profile Agent presets (with model-profile rollback integration), plus previewing and
// clearing locked conversation picks and scheduled routine overrides.
//
//persona:layer application
package modelbulk

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/kernel/seam"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// Module registers the bulk model switch routes through the assistant kernel.
// The zero Module has no component; only NewModule makes one.
type Module struct{ c *Component }

// NewModule wraps c as a kernel module. A nil c is a defect.
func NewModule(c *Component) Module {
	if c == nil {
		defect.Raise("modelbulk.NewModule", "the component is nil: build it with New")
	}
	return Module{c: c}
}

// Name is the module name in the assistant kernel.
func (Module) Name() seam.ModuleName { return seam.NewModuleName("model-bulk") }

// Register adds the bulk model configuration routes through k.
func (m Module) Register(k seam.Kernel) {
	const op = "modelbulk.Module.Register"
	if m.c == nil {
		defect.Raise(op, "a Module comes from NewModule")
	}
	if m.c.kernel != nil {
		defect.Raise(op, "modelbulk registered through a kernel already")
	}
	m.c.kernel = &k
	m.c.routes()
}

func (c *Component) kern(op string) seam.Kernel {
	if c.kernel == nil {
		defect.Raise(op, "modelbulk reaches its kernel only after Register")
	}
	return *c.kernel
}

func (c *Component) route(pattern string, fn http.HandlerFunc) {
	c.kern("modelbulk.Component.route").Route(seam.NewRoute(pattern, fn))
}

func (c *Component) full(r *http.Request) bool {
	return c.kern("modelbulk.Component.full").Full(r)
}

func (c *Component) bodyError(w http.ResponseWriter, err, bad error) {
	c.kern("modelbulk.Component.bodyError").BodyError(w, err, bad)
}
