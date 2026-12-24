//go:build unix

package rulebooks

import "syscall"

// Refuse links and avoid blocking if a FIFO replaces the file after Lstat.
const mainRulesReadFlags = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
