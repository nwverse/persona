// Package tonecard resolves which tone card speaks at a place: the bindings that put cards at surfaces, audiences,
// channels, settings, conversations and contacts, the conflicts among them, and the social setting of an outward
// message, derived without a model.
//
// The setting's thresholds: a group of at most 10 members (the owner included) can be familiar; a chat is familiar
// when the owner wrote in it on at least 3 of the last 30 days, or 5 where nothing says whether it stays inside the
// owner's organisation. A missing signal always moves to the more formal setting (DeriveSetting).
//
//persona:layer core
package tonecard
