// Package fileinfo reads the platform-specific owner, group, permission bits and timestamps shown
// on a file's details card, plus bounded folder item counts and cached uid/gid name lookups. It is
// the standalone local metadata core behind the node's fs.stat detail handler.
//
//persona:layer application
package fileinfo

import (
	"io/fs"
	"os"
	"os/user"
	"strconv"
	"sync"
	"time"
)

// MaxItems bounds the count of a folder's entries (a folder of millions is "more than 10 000").
const MaxItems = 10000

// Owner is the uid, gid and the times only the system's own stat has.
type Owner struct {
	UID        int
	GID        int
	OK         bool
	ChangeTime time.Time
	Birth      time.Time // zero where the platform does not keep it
	BirthKnown bool
}

// UnixMode returns a FileMode's permission bits as chmod takes them, with setuid/setgid/sticky.
func UnixMode(m fs.FileMode) int {
	bits := int(m.Perm())
	if m&fs.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if m&fs.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if m&fs.ModeSticky != 0 {
		bits |= 0o1000
	}
	return bits
}

// CountItems counts a folder's entries, up to MaxItems; more is true when the cap was exceeded.
func CountItems(dir string) (*int, bool) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	count := 0
	for count <= MaxItems {
		names, err := f.Readdirnames(1000)
		count += len(names)
		if err != nil {
			break
		}
	}
	if count > MaxItems {
		c := MaxItems
		return &c, true
	}
	return &count, false
}

var (
	namesMu sync.Mutex
	users   = map[int]string{}
	groups  = map[int]string{}
)

// UserName is a uid's name: this process's own user from user.Current (works without cgo), others
// from the system tables, else the number. Results are cached.
func UserName(uid int) string {
	namesMu.Lock()
	defer namesMu.Unlock()
	if name, ok := users[uid]; ok {
		return name
	}
	name := strconv.Itoa(uid)
	if uid == os.Getuid() {
		if u, err := user.Current(); err == nil && u.Username != "" {
			name = u.Username
		}
	} else if u, err := user.LookupId(name); err == nil && u.Username != "" {
		name = u.Username
	}
	users[uid] = name
	return name
}

// GroupName is a gid's group name from the system tables, else the number; cached.
func GroupName(gid int) string {
	namesMu.Lock()
	defer namesMu.Unlock()
	if name, ok := groups[gid]; ok {
		return name
	}
	name := strconv.Itoa(gid)
	if g, err := user.LookupGroupId(name); err == nil && g.Name != "" {
		name = g.Name
	}
	groups[gid] = name
	return name
}
