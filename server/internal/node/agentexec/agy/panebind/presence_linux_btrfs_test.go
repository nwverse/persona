//go:build linux

package panebind

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestMatchLinuxLockHeldBtrfsSuperblockDev(t *testing.T) {
	// Btrfs subvolumes report an anonymous st_dev (here 0:60) from stat(2) while Linux /proc/locks
	// records inode->i_sb->s_dev (here 0:31 = 00:1f), which appears in field 3 of /proc/self/mountinfo.
	mountInfo := parseMountInfo([]byte(
		"34 2 0:31 /@ / rw,noatime - btrfs /dev/nvme0n1p2 rw,subvol=/@\n" +
			"268 34 0:31 /@home /home rw,noatime - btrfs /dev/nvme0n1p2 rw,subvol=/@home\n" +
			"61 34 0:56 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw\n" +
			"301 34 0:77 / /mnt/my\\040data rw - btrfs /dev/sdb1 rw\n",
	))

	held := LocksHeld([]byte(
		"30: FLOCK  ADVISORY  WRITE 4048410 00:1f:28834579 0 EOF\n" +
			"31: FLOCK  ADVISORY  WRITE 5000001 00:38:999999 0 EOF\n" +
			"32: FLOCK  ADVISORY  WRITE 5000002 00:4d:777777 0 EOF\n",
	))
	inos := heldInodes(held)

	loads := 0
	loadMountInfo := func() (mountInfoTable, bool) {
		loads++
		return mountInfo, true
	}

	// 1. Subvolume st_dev (0:60) mismatches /proc/locks (00:1f), resolved via statx mnt_id=268.
	btrfsHeld := linuxLockTarget{
		file:   LockFile{Major: 0, Minor: 60, Ino: 28834579},
		path:   "/home/tester/.gemini/antigravity-cli/presence/11111111-2222-3333-4444-555555555555.lock",
		mntID:  268,
		hasMnt: true,
	}
	if !matchLinuxLockHeld(btrfsHeld, held, inos, loadMountInfo) {
		t.Fatal("Btrfs subvolume lock held under superblock 0:31 must match via mnt_id")
	}
	if loads != 1 {
		t.Fatalf("mountinfo loads = %d, want 1", loads)
	}

	// 2. Unlocked file on the same Btrfs subvolume skips mountinfo completely (inode not in /proc/locks).
	btrfsFree := linuxLockTarget{
		file:   LockFile{Major: 0, Minor: 60, Ino: 23270347},
		path:   "/home/tester/.gemini/antigravity-cli/presence/22222222-3333-4444-5555-666666666666.lock",
		mntID:  268,
		hasMnt: true,
	}
	if matchLinuxLockHeld(btrfsFree, held, inos, loadMountInfo) {
		t.Fatal("unlocked Btrfs file must not match")
	}
	if loads != 1 {
		t.Fatalf("unlocked file should not load mountinfo; loads = %d, want 1", loads)
	}

	// 3. Same inode number held on a DIFFERENT filesystem (tmpfs 0:56 = 00:38) must NOT match Btrfs 0:31.
	crossFSCollision := linuxLockTarget{
		file:   LockFile{Major: 0, Minor: 60, Ino: 999999},
		path:   "/home/tester/.gemini/antigravity-cli/presence/33333333-4444-5555-6666-777777777777.lock",
		mntID:  268,
		hasMnt: true,
	}
	if matchLinuxLockHeld(crossFSCollision, held, inos, loadMountInfo) {
		t.Fatal("same inode held on tmpfs must not match unlocked Btrfs file")
	}

	// 4. Fallback without STATX_MNT_ID resolves longest mount-point prefix (including octal-escaped spaces).
	noMntID := linuxLockTarget{
		file:   LockFile{Major: 0, Minor: 99, Ino: 777777},
		path:   "/mnt/my data/presence/44444444-5555-6666-7777-888888888888.lock",
		hasMnt: false,
	}
	if !matchLinuxLockHeld(noMntID, held, inos, loadMountInfo) {
		t.Fatal("path-prefix fallback with escaped space in mountpoint must match superblock 0:77")
	}

	// 5. Direct st_dev match short-circuits without consulting mountinfo.
	directHeld := linuxLockTarget{
		file:   LockFile{Major: 0, Minor: 56, Ino: 999999},
		path:   "/tmp/presence/55555555-6666-7777-8888-999999999999.lock",
		mntID:  61,
		hasMnt: true,
	}
	before := loads
	if !matchLinuxLockHeld(directHeld, held, inos, loadMountInfo) {
		t.Fatal("direct st_dev match must return true")
	}
	if loads != before {
		t.Fatalf("direct st_dev match must not read mountinfo: loads %d -> %d", before, loads)
	}
}

func TestPresenceLockStatesAtSyntheticMountInfo(t *testing.T) {
	dir := t.TempDir()
	heldPath := filepath.Join(dir, "held.lock")
	freePath := filepath.Join(dir, "free.lock")
	missingPath := filepath.Join(dir, "missing.lock")
	if err := os.WriteFile(heldPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(freePath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	target, state := statLinuxLockTarget(heldPath)
	if state != LockFree {
		t.Fatalf("statLinuxLockTarget(%s) state = %v, want LockFree", heldPath, state)
	}
	// Synthesize a Btrfs-style mismatch: /proc/locks records synthetic superblock 0:99 (00:63),
	// and synthetic mountinfo maps the file's real mount ID (and mountpoint) to 0:99.
	const sbMajor, sbMinor uint32 = 0, 99
	if target.file.Major == sbMajor && target.file.Minor == sbMinor {
		t.Skip("unexpected test host dev 0:99")
	}
	mntID := target.mntID
	if !target.hasMnt {
		mntID = 9999
	}
	mountInfoPath := filepath.Join(dir, "mountinfo")
	mountInfoLine := fmt.Sprintf("%d 1 %d:%d / %s rw - btrfs /dev/test rw\n", mntID, sbMajor, sbMinor, dir)
	if err := os.WriteFile(mountInfoPath, []byte(mountInfoLine), 0o600); err != nil {
		t.Fatal(err)
	}
	procLocksPath := filepath.Join(dir, "locks")
	procLocksLine := fmt.Sprintf("1: FLOCK  ADVISORY  WRITE 12345 %02x:%02x:%d 0 EOF\n", sbMajor, sbMinor, target.file.Ino)
	if err := os.WriteFile(procLocksPath, []byte(procLocksLine), 0o600); err != nil {
		t.Fatal(err)
	}

	got := presenceLockStatesAt([]string{heldPath, freePath, missingPath}, procLocksPath, mountInfoPath)
	want := []LockState{LockHeld, LockFree, LockMissing}
	if !slices.Equal(got, want) {
		t.Fatalf("presenceLockStatesAt = %v, want %v", got, want)
	}
}
