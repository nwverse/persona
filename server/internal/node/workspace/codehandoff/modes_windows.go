package codehandoff

import "io/fs"

// keepsModes: Windows has no executable bit, so a file keeps the mode it was sent with.
const keepsModes = false

// aloneOnDisk: how many names a file has is not in what a listing says here, so none counts as alone.
func aloneOnDisk(fs.FileInfo) bool { return false }
