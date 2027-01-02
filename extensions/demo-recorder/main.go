// Command demo-recorder records a scripted web page walkthrough as a captioned video. It is the program of the
// demo-recorder skill (skills/demo-recorder/SKILL.md) and needs only a Chromium-family browser on the computer.
package main

import (
	"os"

	"github.com/nwverse/persona-extensions/extensions/demo-recorder/internal/demo"
)

func main() { os.Exit(demo.Main(os.Args[1:], os.Stdout, os.Stderr)) }
