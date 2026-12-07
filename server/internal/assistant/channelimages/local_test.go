package channelimages

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/localimage"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/remoteimage"
)

// picture is a w×h opaque picture, random pixels (which no encoding makes small) when noise, else one color.
func picture(w, h int, noise bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = 40, 90, 160, 255
		if noise {
			img.Pix[i], img.Pix[i+1], img.Pix[i+2] = uint8(r.Uint32()), uint8(r.Uint32()), uint8(r.Uint32())
		}
	}
	return img
}

func encoded(t *testing.T, enc func(*bytes.Buffer) error) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := enc(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func pngOf(t *testing.T, w, h int, noise bool) []byte {
	return encoded(t, func(b *bytes.Buffer) error { return png.Encode(b, picture(w, h, noise)) })
}

// padded is n bytes that start as a PNG and then are zeros: a PNG by its first bytes, but not one that decodes.
func padded(n int) []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, n-8)...)
}

// assistantDir is a home directory with a manager's assistant directory in it, as a local computer reports them.
func assistantDir(t *testing.T) (home, dir string) {
	t.Helper()
	home = t.TempDir()
	dir = filepath.Join(home, ".persona", "assistant")
	if err := os.MkdirAll(filepath.Join(dir, "tmp-img"), 0o700); err != nil {
		t.Fatal(err)
	}
	return home, dir
}

func write(t *testing.T, path string, data []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// noFit fails the test when asked: the picture should not have needed making smaller.
func noFit(t *testing.T) func([]byte) (*remoteimage.Image, error) {
	return func([]byte) (*remoteimage.Image, error) {
		t.Error("fit was asked")
		return nil, errors.New("no fit")
	}
}

func TestIsLocal(t *testing.T) {
	for address, want := range map[string]bool{
		"/home/me/.persona/assistant/a.png": true, "~/.persona/assistant/a.png": true,
		"tmp-img/a.png": false, "./a.png": false, "~me/a.png": false, "https://pics.example/a.png": false,
		"file:///home/me/a.png": false, "data:image/png;base64,AAAA": false,
	} {
		if IsLocal(address) != want {
			t.Errorf("IsLocal(%q) = %v", address, !want)
		}
	}
}

// A PNG or JPEG in the assistant directory is sent as it is, named by its absolute path, under "~/", through a
// relative link inside the directory, and at exactly channel.ImageMost. A link with an absolute target is refused even
// when the target is inside (os.Root takes every absolute target as leaving the root).
func TestReadSendsPicturesInTheDirectory(t *testing.T) {
	home, dir := assistantDir(t)
	root := NewRoot(dir, home)
	shot := write(t, filepath.Join(dir, "tmp-img", "shot.png"), pngOf(t, 8, 6, false))
	photo := write(t, filepath.Join(dir, "photo.jpg"), encoded(t, func(b *bytes.Buffer) error { return jpeg.Encode(b, picture(8, 6, false), nil) }))
	if err := os.Symlink(filepath.Join("tmp-img", "shot.png"), filepath.Join(dir, "latest.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shot, filepath.Join(dir, "absolute.png")); err != nil {
		t.Fatal(err)
	}
	if _, err := root.Read(filepath.Join(dir, "absolute.png"), noFit(t)); err == nil {
		t.Error("a link with an absolute target was followed")
	}
	full := write(t, filepath.Join(dir, "full.png"), padded(channel.ImageMost))
	for path, mime := range map[string]string{
		shot: "image/png", photo: "image/jpeg", "~/.persona/assistant/tmp-img/shot.png": "image/png",
		filepath.Join(dir, "latest.png"): "image/png", full: "image/png",
	} {
		blob, err := root.Read(path, noFit(t))
		if err != nil || blob.MIME != mime || len(blob.Data) == 0 {
			t.Errorf("%s: %s %d bytes, %v", path, blob.MIME, len(blob.Data), err)
		}
	}
	if blob, _ := root.Read(full, noFit(t)); len(blob.Data) != channel.ImageMost {
		t.Errorf("the full one: %d bytes", len(blob.Data))
	}
}

// The assistant directory reached through a symbolic link (a ~/.persona that is a link) reads the same files, named
// either way.
func TestReadThroughALinkedDirectory(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	shot := write(t, filepath.Join(real, "assistant", "shot.png"), pngOf(t, 4, 4, false))
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(home, ".persona")); err != nil {
		t.Fatal(err)
	}
	root := NewRoot(filepath.Join(home, ".persona", "assistant"), home)
	if !root.IsDir(filepath.Join(real, "assistant")) || root.IsDir(real) {
		t.Error("the directory under its real path is not the root's")
	}
	for _, path := range []string{filepath.Join(home, ".persona", "assistant", "shot.png"), shot, "~/.persona/assistant/shot.png"} {
		if blob, err := root.Read(path, noFit(t)); err != nil || blob.MIME != "image/png" {
			t.Errorf("%s: %+v %v", path, blob.MIME, err)
		}
	}
}

// One over channel.ImageMost (a full-page screenshot) is made smaller to fit and sent; one that does not decode, one
// with nothing to make it smaller, and one over localimage.MaxBytes are not.
func TestReadMakesLargePicturesSmaller(t *testing.T) {
	home, dir := assistantDir(t)
	root := NewRoot(dir, home)
	big := pngOf(t, 1100, 1100, true)
	if len(big) <= channel.ImageMost || len(big) > localimage.MaxBytes {
		t.Fatalf("the big picture is %d bytes", len(big))
	}
	fetcher := remoteimage.New(remoteimage.Options{})
	fit := func(data []byte) (*remoteimage.Image, error) {
		return fetcher.Fit(t.Context(), data, channel.ImageMost)
	}
	blob, err := root.Read(write(t, filepath.Join(dir, "page.png"), big), fit)
	if err != nil || len(blob.Data) > channel.ImageMost || (blob.MIME != "image/jpeg" && blob.MIME != "image/png") {
		t.Fatalf("the big one: %s %d bytes, %v", blob.MIME, len(blob.Data), err)
	}
	over := write(t, filepath.Join(dir, "over.png"), padded(channel.ImageMost+1))
	if _, err := root.Read(over, fit); err == nil {
		t.Error("a picture that does not decode was made smaller")
	}
	if _, err := root.Read(over, nil); !errors.Is(err, errTooLarge) {
		t.Errorf("with no fit: %v", err)
	}
	if _, err := root.Read(write(t, filepath.Join(dir, "huge.png"), padded(localimage.MaxBytes+1)), noFit(t)); err == nil {
		t.Error("one over localimage.MaxBytes was read")
	}
}

// Anything else is not read: another type, a file that is not a picture, a path outside the directory or with "..",
// a link out of it, a relative path, a directory, a file that is missing or empty, and anything for the zero Root.
func TestReadRefuses(t *testing.T) {
	home, dir := assistantDir(t)
	root := NewRoot(dir, home)
	outside := write(t, filepath.Join(home, "elsewhere", "secret.png"), pngOf(t, 4, 4, false))
	write(t, filepath.Join(dir, "..", "beside.png"), pngOf(t, 4, 4, false))
	write(t, filepath.Join(dir, "inside.png"), pngOf(t, 4, 4, false))
	if err := os.Symlink(outside, filepath.Join(dir, "link-out.png")); err != nil {
		t.Fatal(err)
	}
	animated := encoded(t, func(b *bytes.Buffer) error {
		return gif.Encode(b, image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White}), nil)
	})
	cases := map[string]string{
		"gif":         write(t, filepath.Join(dir, "a.gif"), animated),
		"webp":        write(t, filepath.Join(dir, "a.webp"), []byte("RIFF\x10\x00\x00\x00WEBPVP8 \x00\x00\x00\x00")),
		"not a png":   write(t, filepath.Join(dir, "notes.png"), []byte("just some text, not a picture")),
		"outside":     outside,
		"parent":      dir + "/../beside.png",
		"parent in":   dir + "/tmp-img/../inside.png",
		"home parent": "~/.persona/assistant/../beside.png",
		"link out":    filepath.Join(dir, "link-out.png"),
		"relative":    "tmp-img/shot.png",
		"directory":   filepath.Join(dir, "tmp-img"),
		"missing":     filepath.Join(dir, "missing.png"),
		"empty":       write(t, filepath.Join(dir, "empty.png"), nil),
		"the dir":     dir,
	}
	for name, path := range cases {
		if blob, err := root.Read(path, noFit(t)); err == nil {
			t.Errorf("%s (%s) was read: %s", name, path, blob.MIME)
		}
	}
	if _, err := NewRoot(dir, "").Read("~/.persona/assistant/inside.png", noFit(t)); !errors.Is(err, errNoHome) {
		t.Errorf("no home: %v", err)
	}
	if _, err := (Root{}).Read(filepath.Join(dir, "inside.png"), noFit(t)); !errors.Is(err, errNoRoot) || (Root{}).Reads() || NewRoot("", home).Reads() {
		t.Errorf("the zero Root: %v", err)
	}
}

func TestRootIsDir(t *testing.T) {
	root := NewRoot("/home/me/.persona/assistant", "/home/me")
	for path, want := range map[string]bool{
		"/home/me/.persona/assistant": true, "/home/me/.persona/assistant/": true, "/home/me/.persona/health": false,
		"/home/me/.persona/assistant/tmp-img": false, "": false,
	} {
		if root.IsDir(path) != want {
			t.Errorf("IsDir(%q) = %v", path, !want)
		}
	}
	if (Root{}).IsDir("") || (Root{}).IsDir("/home/me/.persona/assistant") {
		t.Error("the zero Root has a directory")
	}
}

// In an answer, files and web pictures go in the order written, at most channel.ImagesMost; the one past it, a file
// the Root does not read, and pictures inline or in code are named or kept as they are. With the zero Root a file is
// named and a web picture is still sent.
func TestTakeWithFilesOnThisComputer(t *testing.T) {
	home, dir := assistantDir(t)
	a := write(t, filepath.Join(dir, "a.png"), pngOf(t, 4, 4, false))
	b := write(t, filepath.Join(dir, "tmp-img", "b.png"), pngOf(t, 5, 5, false))
	c := write(t, filepath.Join(dir, "c.png"), pngOf(t, 6, 6, false))
	take := func(root Root, text string) (string, []channel.Blob) {
		return Take(text, func(_, address string) (channel.Blob, bool) {
			if IsLocal(address) {
				blob, err := root.Read(address, nil)
				return blob, err == nil
			}
			return channel.Blob{MIME: "image/jpeg", Data: []byte(address)}, true
		}, func(alt, address string) string { return "[" + alt + " " + address + "]" })
	}
	answer := strings.Join([]string{
		"![w1](https://pics.example/1.png)", "![a](" + a + ")", "![out](/etc/hosts)", "![w2](https://pics.example/2.png)",
		"![b](~/.persona/assistant/tmp-img/b.png)", "![c](" + c + ")",
		"行内 ![x](" + a + ") 留着", "```", "![code](" + b + ")", "```", "", "    ![indented](" + b + ")",
	}, "\n")
	text, blobs := take(NewRoot(dir, home), answer)
	if len(blobs) != channel.ImagesMost || string(blobs[0].Data) != "https://pics.example/1.png" || blobs[1].MIME != "image/png" ||
		string(blobs[2].Data) != "https://pics.example/2.png" || blobs[3].MIME != "image/png" {
		t.Fatalf("sent %d: %+v", len(blobs), blobs)
	}
	for _, want := range []string{"[out /etc/hosts]", "[c " + c + "]", "行内 ![x](" + a + ") 留着", "![code](" + b + ")", "    ![indented](" + b + ")"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lost %q:\n%s", want, text)
		}
	}
	text, blobs = take(Root{}, "![a]("+a+")\n![w](https://pics.example/w.png)")
	if len(blobs) != 1 || string(blobs[0].Data) != "https://pics.example/w.png" || text != "[a "+a+"]" {
		t.Fatalf("the zero Root: %q %+v", text, blobs)
	}
}
