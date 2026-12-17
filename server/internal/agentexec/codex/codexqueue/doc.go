// Package codexqueue holds the pure Codex app-server queue planning, wire-codec
// and native SQLite-cache core: the thread/queue entry shape and pagination,
// the Send-now uniqueness plan, the typed input items, the queued-delivery
// context marker, and the decoded queue_*.sqlite cache. The node package owns
// the live wires, process discovery, retention state and Node orchestration
// (#33387, Wave 4).
//
//persona:layer library
package codexqueue
