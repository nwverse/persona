package hostproc

import "runtime"

// CountUserProcesses counts the node user's running processes matching match for admission gates.
// Linux reuses the cached /proc walk (UserProcesses); other platforms report unknown (ok=false)
// rather than a guess.
func CountUserProcesses(match func([]string) bool) (n int, ok bool) {
	if runtime.GOOS != "linux" {
		return 0, false
	}
	return countMatchingArgv(userProcesses(), match), true
}

// countMatchingArgv counts the pid -> argv entries accepted by match. Split out so tests do not
// need a real /proc.
func countMatchingArgv(procs map[int][]string, match func([]string) bool) int {
	if match == nil {
		return 0
	}
	n := 0
	for _, argv := range procs {
		if match(argv) {
			n++
		}
	}
	return n
}
