// Package access owns the Inbox's visibility boundary on stored items: whether fresh configuration, the provider
// declaration and the item's own exclusion allow a model to read it, the retroactive quarantine, and the related
// session/to-do spaces that make a conversation private. The tool-call boundary in inboxvisibility handles the
// conversation's tools; this package handles the item before its content reaches a model.
//
//persona:layer application
package access
