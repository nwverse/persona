package assistant

import "context"

// BeginExternalStart registers one pending initialization on this connection generation.
func (o *Owner) BeginExternalStart(ctx context.Context, id string) (context.Context, func()) {
	return o.external.Begin(ctx, id)
}

// ExternalStartPending says id has an initialization whose cancellation belongs to this send generation.
func (o *Owner) ExternalStartPending(id string) bool { return o.external.Has(id) }

// CancelExternalStarts ends every pending initialization of id; later registrations remain independent.
func (o *Owner) CancelExternalStarts(id string) { o.external.Cancel(id) }
