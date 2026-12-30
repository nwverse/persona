// Command wake-on-lan sends Wake-on-LAN packets for Persona (docs/extensions/wake-on-lan.md). It answers the
// cloud_hosts extension point: each computer registered in the settings is an instance that offers only start, so the
// hub's confirmation and audit hold every wake. The packet then waits for the user's own approval (approve.go).
//
// The hub starts `wake-on-lan` with no arguments. That program is sandboxed and cannot send a broadcast, so it asks
// `wake-on-lan node`, the same program on the computers the user picked, through nodes.call.
package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
)

//go:embed persona-extension.json
var authorManifest []byte

var manifest = pluginkit.PackagedManifest(authorManifest)

var about = func() (m struct{ ID, Version string }) {
	if err := json.Unmarshal(manifest, &m); err != nil {
		panic(err)
	}
	return m
}()

const usage = `wake-on-lan: Persona's Wake-on-LAN extension.

  wake-on-lan            the hub's program (protocol on stdin / stdout)
  wake-on-lan node       the program on a computer that sends the packets
  wake-on-lan manifest   print persona-extension.json
`

func main() {
	if len(os.Args) < 2 {
		ext.Main(hubProgram(hubDecisions, approvalPoll))
		return
	}
	switch os.Args[1] {
	case "node":
		ext.Main(nodeProgram(localNetworks, sendUDP))
	case "manifest":
		os.Stdout.Write(manifest)
	default:
		fmt.Print(usage)
	}
}
