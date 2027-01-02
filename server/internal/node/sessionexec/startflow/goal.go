package startflow

import "strings"

// CleanGoal is a start's goal on one line, "" for none: a newline would submit the command with only its first
// line.
func CleanGoal(goal string) string { return strings.Join(strings.Fields(goal), " ") }
