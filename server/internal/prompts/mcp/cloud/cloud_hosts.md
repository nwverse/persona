The cloud servers the user's cloud host extensions see: each one's state, addresses, the actions it takes now with their safety (`read`, `confirm`, `destructive`) and the computer bound to it (`machine`). With `machine`, only that computer's server. Changes nothing. With `offers`, what the providers can create now instead: each offer's provider, account, size, `cost` (`free`, `paid` or `unknown`), what it draws on, when it stops and is deleted by itself, and `blocked` when it cannot be created from here.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "machine": {
      "type": "string",
      "description": "computer id or name; leave out for every server"
    },
    "offers": {
      "type": "boolean",
      "description": "list what can be created instead of the servers"
    },
    "refresh": {
      "type": "boolean",
      "description": "read from the vendor now, not a recent answer"
    }
  }
}
```
