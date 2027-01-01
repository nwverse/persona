//go:build !windows

package claude

import "os"

// On Unix rename(2) atomically replaces a target even while readers hold it open, and a file is never busy.
func replaceTranscriptFile(from, to string) error { return os.Rename(from, to) }

func isPruneReplaceBusy(error) bool { return false }
