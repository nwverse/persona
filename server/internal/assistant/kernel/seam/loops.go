package seam

import (
	"context"
	"strconv"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// Loop is one of a module's own loops: work it does on its own while the assistant runs, as the loops Service.Run
// starts do. The zero Loop is no loop; only NewLoop makes one.
type Loop struct {
	name string
	run  func(ctx context.Context)
}

// NewLoop is the loop name, run by fn until its ctx ends. An empty name, one with a character outside [a-z0-9-], or a
// nil fn is a defect.
func NewLoop(name string, fn func(ctx context.Context)) Loop {
	const op = "seam.NewLoop"
	if name == "" {
		defect.Raise(op, "a loop name is not empty")
	}
	if !kebab(name) {
		defect.Raise(op, strconv.Quote(name)+" has a character outside [a-z0-9-]")
	}
	if fn == nil {
		defect.Raise(op, strconv.Quote(name)+" has no function")
	}
	return Loop{name: name, run: fn}
}

// Loop runs l on a goroutine of its own from where Service.Run starts its loops (Registry.Loops), until Run's context
// ends. A zero Loop, a name this module gave a loop already, or a call after Seal is a defect.
func (k Kernel) Loop(l Loop) {
	const op = "seam.Kernel.Loop"
	reg := k.registry(op)
	reg.open(op)
	if l.run == nil {
		defect.Raise(op, "a Loop comes from NewLoop")
	}
	for _, e := range reg.loops {
		if e.module == k.module && e.loop.name == l.name {
			defect.Raise(op, "module "+strconv.Quote(k.module.moduleName)+" has a loop "+strconv.Quote(l.name)+" already")
		}
	}
	reg.loops = append(reg.loops, registeredLoop{module: k.module, loop: l})
}

// registeredLoop is a loop and the module that registered it.
type registeredLoop struct {
	module ModuleName
	loop   Loop
}

// Loops starts each module's loops in registration order, each on a goroutine of its own with ctx, and returns: they
// run until ctx ends. Service.Run calls it once, where it starts its own loops.
func (r *Registry) Loops(ctx context.Context) {
	r.made("seam.Registry.Loops")
	for _, e := range r.loops {
		go e.loop.run(ctx)
	}
}
