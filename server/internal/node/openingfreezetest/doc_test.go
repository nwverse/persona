// Package openingfreezetest holds black-box end-to-end tests verifying that
// Claude, Codex, and Antigravity assistant conversations freeze their opening
// instructions once at creation and restore them byte-for-byte across prompt
// updates, device/connector changes, first supervision, eviction, and process
// or node restarts until context compaction replaces the record.
//
//persona:layer testkit
package openingfreezetest
