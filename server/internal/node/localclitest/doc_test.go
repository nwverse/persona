// Package localclitest holds black-box tests of launchers that are the computer's own CLI (#4406): a node, a login
// shell, a wrapper script the probe cannot read and a fake claude behind it. The same node also answers for a conversation
// switched to Claude Code before its first message, and starts a gateway's launchers (gateway_harness_external_test.go).
//
//persona:layer testkit
package localclitest
