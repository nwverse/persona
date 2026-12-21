//go:build windows && focuslab

// Local prototype. No network API and no automatic worker.
package main

import (
	"fmt"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/focusbox"
	"os"
)

func usage() {
	fmt.Fprintln(os.Stderr, "focus-lab DIRECTORY init SESSION HOME THREAD | status | cancel ID | check ID | release-once ID --allow-native-queue")
	os.Exit(2)
}
func main() {
	a := os.Args
	if len(a) < 3 {
		usage()
	}
	st := focusbox.Store(a[1])
	var err error
	switch a[2] {
	case "init":
		if len(a) != 6 {
			usage()
		}
		err = st.Init(focusbox.Target{Session: a[3], Home: a[4], Thread: a[5]})
	case "status":
		if len(a) != 3 {
			usage()
		}
		var b focusbox.Box
		b, err = st.Read()
		if err == nil {
			fmt.Printf("Target %q\n", b.Target.Thread)
			for _, m := range b.Rows {
				fmt.Printf("%q %s\n", m.ID, m.State)
			}
		}
	case "release-once", "cancel", "check":
		if a[2] == "release-once" {
			if len(a) != 5 || a[4] != "--allow-native-queue" {
				usage()
			}
		} else if len(a) != 4 {
			usage()
		}
		var state string
		state, err = node.FocusManual(a[1], a[3], a[2])
		fmt.Println(state)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Action incomplete. Inspect status. Do not resubmit an unknown message.")
		os.Exit(1)
	}
}
