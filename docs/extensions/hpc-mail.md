# Limit the mailboxes included in a sync

In HPC Mail, list individual addresses to read selected mailboxes or specify a domain
for a broader selection. If you fill in both lists, an address must match both.
Shared mailboxes are excluded by default. In that case the read-only key needs
`mail.read` and `mailbox.read` so the extension can [verify ownership](../../extensions/hpc-mail/config.go),
even for an explicitly listed address.

A successful first sync can leave the Inbox empty. The default initial sync starts at
the latest message, so it picks up new mail without importing old conversations.
Check the [initial sync options](../../extensions/hpc-mail/persona-extension.json)
before connecting if you need earlier mail.
