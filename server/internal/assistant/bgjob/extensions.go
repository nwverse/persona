package bgjob

import (
	"context"
	"errors"
	"strings"

	w "github.com/nwverse/persona/server/internal/bgjobwire"
)

type ExtensionProbes interface {
	ProbeJob(context.Context, string, w.ProbeSpec) (w.JobSnapshot, error)
	JobHints() <-chan w.JobHint
}

// SetExtensions runs after construction and before the kernel starts.
func WithExtensions[T any](h Host, history History, provider *T) Module {
	m := New(h, history)
	m.extensions = func() ExtensionProbes { e, _ := any(*provider).(ExtensionProbes); return e }
	return m
}
func (m Module) probes() ExtensionProbes {
	if m.extensions == nil {
		return nil
	}
	return m.extensions()
}
func (m Module) wake(ctx context.Context, h w.JobHint) {
	if !m.host.JobReady(ctx) {
		return
	}
	if st, ok := m.host.JobStore().(interface {
		WakeSupervisedJobs(context.Context, w.JobHint) error
	}); ok {
		if err := st.WakeSupervisedJobs(ctx, h); err != nil {
			m.host.Logf("background job hint: %v", err)
		}
	}
}
func validPart(v string) bool {
	return v != "" && len(v) <= 128 && strings.TrimSpace(v) == v && !strings.ContainsAny(v, "|\x00\r\n")
}
func (m Module) validateProbe(ctx context.Context, c w.Caller, a registration) error {
	p := a.Spec
	switch a.Kind {
	case "builtin":
		if a.Target != "kb_history" || !validPart(p.Source) || p.Tool != "" || p.JobKey != "" || p.Args != nil {
			return errInvalid
		}
		return nil
	case "extension_rpc":
		if p.Tool != "" || p.Args != nil {
			return errInvalid
		}
	case "extension_read_tool":
		if !c.Main && !(c.Leader && c.MainSpace) {
			return errDenied
		}
		if !validPart(p.Tool) || !strings.HasSuffix(p.Tool, "_status") || len(p.Args) > 2048 {
			return errInvalid
		}
	default:
		return errors.New("probe_unsupported")
	}
	e := m.probes()
	if e == nil {
		return errors.New("probe_unsupported")
	}
	if !validPart(a.Target) || !validPart(p.JobKey) || p.Source != "" {
		return errInvalid
	}
	s, err := e.ProbeJob(ctx, a.Target, p)
	if err != nil {
		return err
	}
	if s.State == w.StateUnavailable {
		return errors.New("unavailable")
	}
	return nil
}
