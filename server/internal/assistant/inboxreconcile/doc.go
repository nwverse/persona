// Package inboxreconcile validates and executes controlled Inbox item reconciliation and undo
// with optimistic version locking, optional auditable evidence, watermark checks, and a
// non-blocking reminder when an external reply is still owed.
//
//persona:layer application
package inboxreconcile
