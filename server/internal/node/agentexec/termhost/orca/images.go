package orca

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/proto"
)

// imageKeep and pictureMax match orcahost's cache retention window and picture size cap for existing tests.
const (
	imageKeep  = 24 * time.Hour
	pictureMax = 32 << 20
)

// Images writes the phone's images out as files for Orca (Orca takes images as files on this machine), named by
// their content, in a folder of this user only; images older than imageKeep go first.
func Images(images []proto.Image) ([]string, error) { return orcahost.WriteImages(images) }

// Pictures reads the pictures of a waiting message back from their files on this computer, for an app's message box; one
// that is gone, too large or no picture is left out.
func Pictures(paths []string) []proto.Image { return orcahost.ReadPictures(paths) }

func stripDataURLBase64(data string) string { return orcahost.StripDataURLBase64(data) }
