package herdr

import (
	"slices"
	"testing"
)

func TestListeningSocketsOfTheTable(t *testing.T) {
	const table = `Num       RefCount Protocol Flags    Type St Inode Path
0000000000000000: 00000002 00000000 00010000 0001 01 4021 /home/me/.config/herdr/herdr.sock
0000000000000000: 00000003 00000000 00000000 0001 03 4022 /home/me/.config/herdr/herdr.sock
0000000000000000: 00000002 00000000 00010000 0001 01 4023 /home/me/a folder/herdr.sock
0000000000000000: 00000002 00000000 00010000 0001 01 4024 @abstract
0000000000000000: 00000002 00000000 00000000 0002 01 4025
`
	want := []string{"/home/me/.config/herdr/herdr.sock", "/home/me/a folder/herdr.sock"}
	if got := listeningIn(table); !slices.Equal(got, want) {
		t.Fatalf("listening: %q, want %q", got, want)
	}
}
