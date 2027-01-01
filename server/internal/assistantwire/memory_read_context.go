package assistantwire

import "context"

// MemoryReadFlags marks the memory-read path that may use the narrow,
// process-local last-known-good standing snapshot. LKGOnly additionally skips
// provider work and reads only a snapshot valid for the current generation.
type MemoryReadFlags struct {
	Standing bool
	LKGOnly  bool
}

type memoryReadFlagsKey struct{}

// WithStandingMemoryRead marks ctx as the standing-only assembly read. Other
// memory reads keep their existing failure behavior.
func WithStandingMemoryRead(ctx context.Context) context.Context {
	flags := MemoryReadFlagsOf(ctx)
	flags.Standing = true
	return context.WithValue(ctx, memoryReadFlagsKey{}, flags)
}

// WithMemoryLKGOnly asks the memory host to return immediately from a valid
// last-known-good snapshot and never start a provider call.
func WithMemoryLKGOnly(ctx context.Context) context.Context {
	flags := MemoryReadFlagsOf(ctx)
	flags.LKGOnly = true
	return context.WithValue(ctx, memoryReadFlagsKey{}, flags)
}

// MemoryReadFlagsOf reports the flags carried by ctx.
func MemoryReadFlagsOf(ctx context.Context) MemoryReadFlags {
	if ctx == nil {
		return MemoryReadFlags{}
	}
	flags, _ := ctx.Value(memoryReadFlagsKey{}).(MemoryReadFlags)
	return flags
}
