package nodekit

import "context"

type visitorRuntimeKey struct{}

// WithVisitorRuntime notes that the hub sends ctx's start for runtime, which is to run it as a visitor's under the id the
// hub gives.
func WithVisitorRuntime(ctx context.Context, runtime string) context.Context {
	return context.WithValue(ctx, visitorRuntimeKey{}, runtime)
}

// VisitorRuntime is the runtime WithVisitorRuntime noted ("" none).
func VisitorRuntime(ctx context.Context) string {
	runtime, _ := ctx.Value(visitorRuntimeKey{}).(string)
	return runtime
}

// VisitorElsewhere says whether a visitor's start sent for one runtime would go to runtime, which is another ("" none).
func VisitorElsewhere(ctx context.Context, runtime string) bool {
	want := VisitorRuntime(ctx)
	return want != "" && want != runtime
}
