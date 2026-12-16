package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/nwverse/persona/server/internal/link"
)

// browserMenuCmd is `persona-link browser-menu [on|off]`: show or set the local opt-in for the optional
// "Open Persona in Browser" menu/tray entry. It edits only link.json and never reconnects the link.
func browserMenuCmd(e *env, args []string) error {
	path := e.configPath()
	if len(args) == 0 {
		c, err := link.Read(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		on := err == nil && c.ShowBrowserInMenu
		state := terminalText("link-cli.browser_menu_off")
		if on {
			state = terminalText("link-cli.browser_menu_on")
		}
		fmt.Fprintln(e.stdout, state)
		return nil
	}
	if len(args) != 1 || (args[0] != "on" && args[0] != "off") {
		return errUsage
	}
	on := args[0] == "on"
	if err := link.SetShowBrowserInMenu(path, on); err != nil {
		return err
	}
	key := "link-cli.browser_menu_turned_off"
	if on {
		key = "link-cli.browser_menu_turned_on"
	}
	fmt.Fprintln(e.stdout, terminalText(key))
	return nil
}
