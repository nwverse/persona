// Package doctor runs the node's machine self-diagnostic checks: sockets and the
// generated hook/MCP files, the programs those files run, Claude Code and the
// plugin, Codex/Antigravity hooks, the agent sandbox and the macOS LaunchAgent,
// which it also picks, repairs and reloads. It also owns the update inventory:
// the complete read of what an update would end, its process/argv inspection
// and host binding checks, and update commit reply detection.
//
// The check orchestration, report aggregation and human-readable projection are
// node-free: the node root injects the machine-specific ports (generated-file
// writer, resident-node probes) through Options, and its owners answer the update
// read through InventoryOwners. Check and report shapes keep the stable node.doctor wire
// fields and the legacy zh-Hans wording.
//
//persona:layer application
package doctor
