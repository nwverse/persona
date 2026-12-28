# Distinguish vault access from write approval

## Phone-approved writes

Review each proposed change on your phone or the web. A vault connection lets Persona
request a write. You still need to approve the change, and the connection must have
permission to make it. The metadata search tools stay read-only.

For local file input, use private files and check the [supported item categories and
field restrictions](secret-providers.md#phone-approved-storage). Items with passkeys or
attachments cannot be edited this way. If a write result is uncertain, inspect the item
before requesting another change.

<a name="authorized-once-never-prompted-on-everyday-asks"></a>

## When desktop authorization expires

With the desktop CLI connection, previously cached metadata can remain visible after
authorization expires. Seeing an item in search does not mean a new vault operation will succeed.
An item lookup that misses the cache may ask for desktop approval.
Use **Check again** to request authorization if needed. An unanswered prompt leaves authorization pending.

[Connection behavior](../../extensions/onepassword/README.md) · [Authorization states](../../extensions/onepassword/keepalive.go)
