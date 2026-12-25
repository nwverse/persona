Lend the code of one commit to another of the user's computers that has no sign-in to the repository, and take its changes back. Use it when work on a repository should run on a computer that cannot clone it; do not copy a sign-in, use file_transfer or push a temporary branch for that. `send` takes named folders of a committed state from the repository on this computer (nothing uncommitted, untracked, no history, no hooks or tool settings) to `machine` and answers the folder of the copy; then start the Agent on that computer in that folder. The first time a repository goes to a computer, and when more is asked than before, the user confirms it. `return` stores the copy's changes on a new local branch `persona/handoff/<id>` in the source repository, checks them, and only then has the copy deleted; it never touches the work tree, pushes or merges, and it ends the handoff. The Agent that works in the copy, or whoever sent it, calls it once when the work is done. `revoke` ends the access at once; changes that were not returned stay closed on that computer until they are returned or the user gives them up. `list` shows the handoffs and where each stands. Say that a copy is deleted only when the answer says so: a computer that is offline deletes later. Files that look like credentials stop the whole handoff; submodules, Git LFS files and links that leave the folders are not supported.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["action"],
  "properties": {
    "action": {
      "type": "string",
      "enum": ["send", "list", "return", "revoke"]
    },
    "id": {
      "type": "string",
      "description": "return, revoke: the handoff, as send or list gave it"
    },
    "machine": {
      "type": "string",
      "description": "send: the id or name of the computer that gets the copy"
    },
    "from": {
      "type": "string",
      "description": "send, assistant conversations only: the computer that has the repository. Leave it out for this one"
    },
    "repository": {
      "type": "string",
      "description": "send: absolute path of the repository. An Agent can send only the one it works in and may leave this out"
    },
    "commit": {
      "type": "string",
      "description": "send: the commit, branch or tag to send; HEAD when left out. It is pinned to one commit"
    },
    "folders": {
      "type": "array",
      "items": { "type": "string" },
      "description": "send, required: the folders or files the work needs, relative to the repository; \".\" is all of it. Changes elsewhere are refused"
    },
    "exclude": {
      "type": "array",
      "items": { "type": "string" },
      "description": "send: folders or files inside them to leave out; they cannot be changed"
    },
    "access": {
      "type": "string",
      "enum": ["read", "edit"],
      "description": "send: read (default) takes no change back; edit takes changes back to a local branch. Neither may push"
    },
    "delegate": {
      "type": "boolean",
      "description": "send: true lets more than one session on that computer work in the copy; false (default) allows one and refuses to pass it on"
    },
    "hours": {
      "type": "number",
      "description": "send: how long the copy may be used; 168 (7 days) when left out, 720 at most"
    },
    "max_mb": {
      "type": "integer",
      "description": "send: the size limit; 200 when left out, 1024 at most"
    },
    "todo_id": {
      "type": "string",
      "description": "send, assistant conversations: the open to-do the work belongs to. An Agent's own is used"
    },
    "drop_ignored": {
      "type": "boolean",
      "description": "return: true accepts that new files .gitignore leaves out (build output) are deleted with the copy"
    }
  }
}
```
