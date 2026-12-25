# Code handoffs: lending a commit's code to another computer

Who this serves: people who run Agents on several computers, and developers changing how code moves between them.

Work on a private repository sometimes has to run on a computer that cannot sign in to it. A code handoff sends one
commit's files from named folders there, takes the changes back onto a local branch of their own, and then deletes
the copy. That computer never gets a sign-in, the history or a remote. The feature is off until manager.json
`agents.code_handoff.enabled` is true ([config.md](../operations/config.md)).

Agents and assistant conversations use the MCP tool `code_handoff` (`send`, `list`, `return`, `revoke`). People see the
handoffs under Settings › Repositories on the web and can take changes back, revoke, or give changes up.

## The way there and back

```text
source node                    manager (memory only)              receiving node
pack: check, read Git objects ──▶ owner's card, code_handoffs row
      package + manifest      ──▶ 1 MiB pieces ─────────────────▶ receive, open: verify, make the copy
                                                                  one Agent session works in it
apply: verify, new branch     ◀── 1 MiB pieces ◀──────────────── collect: close the copy, pack the changes
      read back, confirm      ──▶ written down ─────────────────▶ purge: same content? delete, look again
purge the packages            ◀── only then "deleted"
```

| Phase | Meaning |
| --- | --- |
| `preparing` | On its way. A dropped transfer goes on from the last whole piece. |
| `sent` | Open on the other computer. |
| `returning` | Its changes are on their way back. |
| `closing` | Expired or revoked; that computer has not confirmed that access ended. |
| `closed` | Access ended. Changes nobody took back are kept until someone takes them back or the owner gives them up. |
| `deleting` | To be deleted; a computer that is offline does it when it is back. |
| `deleted` | Both nodes looked again after deleting and found nothing. |
| `failed` | It was refused on the way, never opened, and what had arrived is deleted. |

The manager repeats an unfinished step every minute, and after a restart. Each node also closes an expired copy and
finishes an interrupted deletion by itself, while it is connected or within a minute of connecting again.

## Who decides what

Rules are enforced by programs, not by prompts:

| Rule | Where |
| --- | --- |
| The sender may read the repository | The source node: an Agent can send only the repository it works in, the read guard applies, and the repository's remote must answer `git ls-remote` with the sign-in that account already has. Git asks from outside the repository, so nothing the repository's own configuration names is run. |
| Both computers are confirmed; a read-only Agent cannot allow changes | The manager, before the card and again after it |
| The owner agrees | A card names the repository and its remote, the folders and what is left out, both computers, the permission and the time. It is asked for the first handoff of a repository to a computer, after 30 days, when the folder or the remote is another one, and whenever more folders, a higher permission, a longer time or a larger size is asked. For an Agent's repository without a remote it is asked every time, since nothing shows who may read it. Revoking any handoff withdraws the consent for that repository and computer, also after the handoff ended. |
| `read` takes nothing back; `edit` may never push | The receiving node starts sessions only in a terminal, where it can hold and stop them. `read` allows `plan` mode alone, enforced as read-only; `edit` allows `default`, `acceptEdits` and `plan`. Every start method is checked, and a terminal start once more where its final folder is known. Panes, plain shells and preview servers are not opened in a copy, and an approved plan goes on in a mode the grant allows. The source refuses a return of a `read` handoff. Terminals started in a copy get `GIT_ALLOW_PROTOCOL=none`. |
| No passing on | One session per handoff unless `delegate` is true (then more on the same computer). `file_transfer`, web publishing and the dispatch tools refuse a session that works in the copy. |
| Expiry and revocation | Both sides keep the time. Closing renames the copy, removes its folder permissions and stops its sessions; one that does not stop is reported and tried again. |
| Nothing goes to a session after that | The node compares the time and the state at each call, so it does not wait for the sessions to stop. Every call about a session is held (messages, answers, the queue, modes, rewind, takeover, start questions, keys and driven terminals) except a list of those that read or end it (`harmless` in `codehandoff/admit.go`), so a new method is held until it is listed. What the node itself typed later (a message, plan, model or name that waited, a repeat) is looked at again where it enters the terminal or the Codex connection; so are an answer to a card and a tool's late result. |
| Which session a call is about | The node's own records and folders decide, not the folder a caller names. An earlier id of a session counts as the session it leads to now. |

The node stops the sessions when the time is over, not at its next look around, and that can take some seconds. Until
then the node cannot hold back what does not pass through it: keys typed in the owner's full herdr view or at the
computer, and messages the Agent already had in its own queue.

Defaults: 7 days (30 at most), 200 MB (1 GB at most), 20,000 files at most.

## What is sent

Files come from the commit's Git objects, never from the work tree, so nothing uncommitted or untracked is included and
no filter or hook runs. Git hooks (`.githooks`, `.husky`, `core.hooksPath`), `.gitmodules` and the Agents' own hook and
tool settings are left out; a return may not write them. A file that looks like a credential by its name or content
stops the whole handoff and is named, never shown. The content check finds common forms only. Submodules, Git LFS
files and links that leave the folders are refused.

## What comes back

The copy is closed to its sessions, renamed and made read-only (not on Windows) before it is read. The Agent that returned it may finish its
turn and is then stopped. The node looks at the content once more before it deletes. A program that
still has a file open, or changes the permissions back, could lose what it writes in the moment between. The source node checks the return against its own record:
task, computers, commit, manifest hash, package hash, each file's hash and size, the folders, and each path (no `..`,
absolute path, backslash, colon, control character, spelling of `.git`, new or changed link, or second spelling of a
file or folder). It then writes objects with Git plumbing and creates `persona/handoff/<id>` on top of the commit that was
sent. An existing branch is never replaced. The work tree, index and other branches stay as they are, and nothing is
pushed or merged. When the repository has moved on, the answer says so.

A handoff is taken back once. If the copy changed after that, it is kept, closed, and its owner can only copy those
changes on that computer or give them up.

New files that `.gitignore` leaves out are not taken back. The first try lists them; `drop_ignored` accepts losing them.

## What deletion does and does not do

A node deletes only a folder it made and recorded, whose identity on the disk still matches, and follows no link. It
deletes directly, not into a trash, and needs a reason: the source stored exactly this content, nothing had changed, or
the owner gave the changes up.

Persona cannot delete:

- disk blocks, snapshots and system backups;
- what an Agent read or wrote into its own conversation records, terminal output or start diagnostics, and what the
  manager keeps of that conversation;
- what a model provider already received.

It is not an isolation boundary against the receiving computer either: until the copy is closed, its administrator or
another program under the same account can copy the files. An Agent in `edit` can run commands the owner approves. Hand code
only to a computer you trust with it.

Kept afterwards: the manager's `code_handoffs` row (names, folders, counts, hashes; no file contents) and a small record
on each node for 30 days, so a repeated deletion gets the same answer.

## Compatibility

A node announces `code_handoff_v1`; the manager refuses to use one that does not. Turning the feature off stops new
handoffs; those that exist can still be returned, closed and deleted.

Not supported yet: Agents that run in another program than a terminal (Cursor included), switching the engine of a session in a copy, sending from a worktree Persona manages for a task (send from your own checkout), a third computer, several returns of one handoff, computers of another manager, and phone screens.

Code: `server/internal/repositorywire/code_handoff.go` (contract), `server/internal/node/workspace/codehandoff` (both
nodes' sides), `server/internal/devices/codehandoff` (the manager), `server/internal/assistant/filetransfer` (the tool).
Two real nodes run in `server/internal/devices/codehandoff/integration`.
