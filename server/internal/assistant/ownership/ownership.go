// Package ownership marks the context of a tool call from a conversation that is not the owner's, for the tools that
// may do for the owner what nobody else may (docs/assistant/knowledge.md "Rewrite pacing"). Such a conversation writes
// to other people (the Inbox's, Lark /agent's, one an extension opened), or someone else holds it though it runs as the
// owner's own does (a Lark private-DM visitor's full session), or one of these opened or scheduled it. The assistant's
// root package tells which from the conversations' origins and marks the call (With); kb_update then may not ask for a
// summary to be rewritten past the knowledge base's rewrite cooldown, and what conversation_new opens and what
// schedule_followup and schedule_routine schedule are noted not the owner's in turn (NotOwner), so the mark follows
// every conversation such a call leads to, now or when a scheduled run starts it.
//
// It is one context key that the root and two of its components (kbtools, schedule) read, so it is a library here
// rather than a method on each component's Host, as requestrole is.
//
//persona:layer library
package ownership

import "context"

// Marks says whether the root marks a call of tool (With): the tools that read the mark.
func Marks(tool string) bool {
	switch tool {
	case "kb_update", "conversation_new", "schedule_routine", "schedule_followup":
		return true
	}
	return false
}

type notOwnerKey struct{}

// With is ctx marked as that of a tool call from a conversation that is not the owner's, when notOwner is set.
func With(ctx context.Context, notOwner bool) context.Context {
	if !notOwner {
		return ctx
	}
	return context.WithValue(ctx, notOwnerKey{}, true)
}

// NotOwner says whether ctx is that of a tool call from a conversation that is not the owner's (With).
func NotOwner(ctx context.Context) bool {
	v, _ := ctx.Value(notOwnerKey{}).(bool)
	return v
}
