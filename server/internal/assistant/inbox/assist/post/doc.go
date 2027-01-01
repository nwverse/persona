// Package post owns the assistant's own Inbox rows: the tool and scheduled-run rules for putting a conversation's
// result into the Inbox, and the text limits a posted row keeps. The conversation, schedule and privacy facts come
// from the rest of the assistant through Host; the items and their persistence stay with the ledger and source desk.
//
//persona:layer application
package post
