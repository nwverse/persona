package assistantwire

import "context"

// A node attests a non-assistant secret_store caller only after binding its peer
// process to a local Agent session. The hub keeps this attestation in the call
// context, separate from the session id in the request, so an ordinary cached
// session miss does not turn a verified local caller into an unknown one. It is
// not usable from app or external-A2A ingress: only the authenticated node RPC
// decoder installs it.
type verifiedSecretStoreCallerKey struct{}

type verifiedSecretStoreCaller struct {
	session string
}

// WithVerifiedSecretStoreCaller binds the attestation to the exact session id
// the node verified. A later session remap intentionally loses it.
func WithVerifiedSecretStoreCaller(ctx context.Context, session string) context.Context {
	return context.WithValue(ctx, verifiedSecretStoreCallerKey{}, verifiedSecretStoreCaller{session: session})
}

// VerifiedSecretStoreCaller reports whether ctx carries the node attestation
// for session. It never authorizes a different session id.
func VerifiedSecretStoreCaller(ctx context.Context, session string) bool {
	v, ok := ctx.Value(verifiedSecretStoreCallerKey{}).(verifiedSecretStoreCaller)
	return ok && v.session != "" && v.session == session
}
