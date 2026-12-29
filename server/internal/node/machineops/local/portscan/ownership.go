package portscan

import (
	"slices"
)

// children is each process's children, sorted by pid. A self-parent link (a reused/odd snapshot) is
// ignored.
func children(procs map[int]Proc) map[int][]int {
	out := map[int][]int{}
	for pid, p := range procs {
		if p.ppid > 0 && p.ppid != pid {
			out[p.ppid] = append(out[p.ppid], pid)
		}
	}
	for _, c := range out {
		slices.Sort(c)
	}
	return out
}

// Owned returns the processes under roots, and those on the same terminal as a root (a server started
// with `&` whose shell has exited is no longer under it, but keeps the terminal).
func Owned(roots []int, procs map[int]Proc) map[int]bool {
	return ownedWithIndex(roots, procs, children(procs), nil)
}

// ownedWithIndex is Owned with a precomputed child index and optional tty index.
func ownedWithIndex(roots []int, procs map[int]Proc, children map[int][]int, byTTY map[string][]int) map[int]bool {
	ttys := map[string]bool{}
	out := map[int]bool{}
	var walk func(int)
	walk = func(pid int) {
		if out[pid] {
			return
		}
		out[pid] = true
		for _, c := range children[pid] {
			walk(c)
		}
	}
	for _, r := range roots {
		if _, ok := procs[r]; !ok {
			continue
		}
		if t := procs[r].tty; t != "" {
			ttys[t] = true
		}
		walk(r)
	}
	if byTTY != nil {
		for t := range ttys {
			for _, pid := range byTTY[t] {
				walk(pid)
			}
		}
	} else if len(ttys) > 0 {
		for pid, p := range procs {
			if p.tty != "" && ttys[p.tty] {
				walk(pid)
			}
		}
	}
	return out
}
