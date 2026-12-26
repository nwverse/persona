# Check what still needs approval

A prompt from Claude Code can be intentional even when Bypass Auto-Allow is active.
The extension leaves a request to Claude Code when it matches a user rule that asks for confirmation
or denies the action. Protected deletion targets also stay outside automatic approval.

Review the requested action before deciding. The hook checks the local node's heartbeat.
Once that heartbeat is five minutes old, the hook no longer grants approval. See the [Claude Code decision rules](../../extensions/agent-bypass-allow/hook.go)
and [protected target tests](../../extensions/agent-bypass-allow/parser_confirmations_test.go).
