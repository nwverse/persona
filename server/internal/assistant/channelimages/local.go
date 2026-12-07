package channelimages

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // decodes checks them whole
	_ "image/png"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/localimage"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/remoteimage"
)

// A file on the manager's own computer is a picture's other source (#14462), apart from the web addresses remoteimage
// fetches: a picture the assistant made in its working directory, named by its absolute path or one under "~/". It is
// read only for an owner's private answer whose conversation runs on a computer whose node the manager itself starts
// (a local computer), so the manager opens the very files the conversation wrote; the assistant's channels_images.go
// decides that and hands over the Root.

// Root is where an answer's pictures may be read on the manager's own computer: the assistant directory of the
// conversation's computer, and the home directory "~/" names there. The zero Root reads none, as for a conversation on
// another computer, whose files the manager reaches only through its node.
type Root struct{ dir, home string }

// NewRoot is the Root of the assistant directory dir, home naming "~/"; the zero Root when dir is "".
func NewRoot(dir, home string) Root {
	if dir == "" {
		return Root{}
	}
	return Root{dir: dir, home: home}
}

// Reads reports whether r reads pictures at all: it is not the zero Root.
func (r Root) Reads() bool { return r.dir != "" }

// IsDir reports whether path is r's directory, where a conversation that runs there writes its pictures: the same path,
// or the same directory once symbolic links are followed.
func (r Root) IsDir(path string) bool {
	if r.dir == "" || path == "" {
		return false
	}
	if filepath.Clean(path) == filepath.Clean(r.dir) {
		return true
	}
	a, errA := filepath.EvalSymlinks(path)
	b, errB := filepath.EvalSymlinks(r.dir)
	return errA == nil && errB == nil && a == b
}

// IsLocal reports whether address names a file on a computer rather than a web address: an absolute path or one under
// "~/". A relative path is neither, and is not sent.
func IsLocal(address string) bool { return filepath.IsAbs(address) || strings.HasPrefix(address, "~/") }

var (
	errNoRoot   = errors.New("no directory to read pictures from on this computer")
	errNoHome   = errors.New("the computer's home directory is not known")
	errRelative = errors.New("not an absolute path")
	errParent   = errors.New("the path has a '..' part")
	errType     = errors.New("not a PNG or JPEG")
	errBroken   = errors.New("does not decode")
	errPixels   = fmt.Errorf("more than %d pixels", remoteimage.Pictures.MaxPixels)
	errTooLarge = fmt.Errorf("larger than %d bytes and not made smaller", channel.ImageMost)
)

// Read is the picture at path as a channel sends it. path is absolute or under "~/", with no ".." part, and names a
// file whose real path (links followed, so a ~/.persona or /var that is a link names it either way) is inside r's
// directory; it is opened there through os.Root (localimage.Read, which also refuses one over localimage.MaxBytes), so
// a link swapped in meanwhile does not lead out. The file's first bytes must be a PNG or JPEG. One within
// channel.ImageMost must decode whole, at most remoteimage.Pictures.MaxPixels; a larger one goes through fit (nil: it is
// not sent), which decodes it and must give a PNG or JPEG within channel.ImageMost.
func (r Root) Read(path string, fit func([]byte) (*remoteimage.Image, error)) (channel.Blob, error) {
	if r.dir == "" {
		return channel.Blob{}, errNoRoot
	}
	if hasParent(path) {
		return channel.Blob{}, errParent
	}
	abs := path
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if r.home == "" {
			return channel.Blob{}, errNoHome
		}
		abs = filepath.Join(r.home, rest)
	}
	if !filepath.IsAbs(abs) {
		return channel.Blob{}, errRelative
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	_, data, _, err := localimage.Read(r.dir, abs)
	if err != nil {
		return channel.Blob{}, err
	}
	if mime, ok := jpegOrPNG(data); !ok {
		return channel.Blob{}, errType
	} else if len(data) <= channel.ImageMost {
		if err := decodes(data); err != nil {
			return channel.Blob{}, err
		}
		return channel.Blob{MIME: mime, Data: data}, nil
	}
	if fit == nil {
		return channel.Blob{}, errTooLarge
	}
	img, err := fit(data)
	if err != nil {
		return channel.Blob{}, err
	}
	mime, ok := jpegOrPNG(img.Data)
	if !ok || len(img.Data) > channel.ImageMost {
		return channel.Blob{}, errTooLarge
	}
	return channel.Blob{MIME: mime, Data: img.Data}, nil
}

// hasParent reports whether path has a ".." part, which Read refuses before it reads anything, even one that would
// stay inside the directory.
func hasParent(path string) bool {
	for _, part := range strings.FieldsFunc(path, func(c rune) bool { return c == '/' || c == filepath.Separator }) {
		if part == ".." {
			return true
		}
	}
	return false
}

// decoding holds the whole decodes decodes makes, two at a time: one may take remoteimage.Pictures.MaxPixels × 4
// bytes.
var decoding = make(chan struct{}, 2)

// decodes checks that data decodes whole within remoteimage.Pictures.MaxPixels. Its first bytes do not show a file cut
// short or broken, which the chat app would refuse after its line had left the answer.
func decodes(data []byte) error {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return errBroken
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > remoteimage.Pictures.MaxPixels {
		return errPixels
	}
	decoding <- struct{}{}
	defer func() { <-decoding }()
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return errBroken
	}
	return nil
}

// jpegOrPNG is the type data's first bytes say, when it is one a chat app shows: image/jpeg or image/png.
func jpegOrPNG(data []byte) (string, bool) {
	mime, _, ok := botcard.DetectImageMIME(data)
	return mime, ok && (mime == "image/jpeg" || mime == "image/png")
}
