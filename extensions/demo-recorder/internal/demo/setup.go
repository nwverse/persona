package demo

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// pin is one official download: nothing else is ever run or installed.
type pin struct {
	name     string
	dir      string // folder inside the archive
	url      string
	sha256   string
	size     int64
	unpacked int64
}

const pinnedVersion = "159.0.8154.112"

const cft = "https://storage.googleapis.com/chrome-for-testing-public/" + pinnedVersion + "/"

// Chrome for Testing, headless shell. The hashes are of the archives on Google's download site on 2026-12-31.
var pins = map[string]pin{
	"darwin-arm64": {"chrome-headless-shell", "chrome-headless-shell-mac-arm64", cft + "mac-arm64/chrome-headless-shell-mac-arm64.zip",
		"8f64b835cbc04ab0a6f6cf014fcf5b1acd97bc386045e96d5e3d8fddc9714a54", 105866992, 216445565},
	"linux-amd64": {"chrome-headless-shell", "chrome-headless-shell-linux64", cft + "linux64/chrome-headless-shell-linux64.zip",
		"698e182d4e1144476a76e1453057a7cd8b4a5532270ff8813942df620b02a802", 131970436, 294196399},
	"linux-arm64": {"chrome-headless-shell", "chrome-headless-shell-linux-arm64", cft + "linux-arm64/chrome-headless-shell-linux-arm64.zip",
		"c9133d3f2ab193c266b6b5611e65d30813c8168896e15d00440df4030757bd00", 130065932, 294827402},
}

// Noto Sans SC, SIL Open Font License 1.1.
var fontPin = pin{name: "NotoSansSC-Regular.otf",
	url:    "https://raw.githubusercontent.com/notofonts/noto-cjk/Sans2.004/Sans/SubsetOTF/SC/NotoSansSC-Regular.otf",
	sha256: "faa6c9df652116dde789d351359f3d7e5d2285a2b2a1f04a2d7244df706d5ea9", size: 8331336, unpacked: 8331336}

// The libraries the headless shell links to that a minimal Debian or Ubuntu lacks.
const debianPackages = "libglib2.0-0 libnss3 libnspr4 libatk1.0-0 libatk-bridge2.0-0 libatspi2.0-0 libdbus-1-3 " +
	"libx11-6 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxrandr2 libxcb1 libxkbcommon0 libgbm1 libexpat1 libudev1 libasound2t64"

func platform() string { return runtime.GOOS + "-" + runtime.GOARCH }

// freeBytes is a variable so tests can fill the disk.
var freeBytes = func(dir string) (int64, error) {
	for {
		var st syscall.Statfs_t
		err := syscall.Statfs(dir, &st)
		if err == nil {
			return int64(st.Bavail) * int64(st.Bsize), nil
		}
		parent := filepath.Dir(dir)
		if !errors.Is(err, syscall.ENOENT) || parent == dir {
			return 0, err
		}
		dir = parent
	}
}

func needSpace(dir string, need int64, what string) error {
	free, err := freeBytes(dir)
	if err != nil {
		return fail(exitEnv, "disk", "看不了 %s 的剩余空间：%v", filePath(dir), err)
	}
	if free < need {
		return fail(exitEnv, "disk", "磁盘空间不够：%s要 %d MB，%s 只剩 %d MB", what, need/1e6, filePath(dir), free/1e6).hint("先清出一些空间再来")
	}
	return nil
}

// download fetches a pinned file into dir and returns its path only when every byte is as expected.
func download(ctx context.Context, f fetcher, p pin, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	res, err := f.get(ctx, p.url)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if errors.Is(err, errNetwork) {
			return "", fail(exitEnv, "offline", "下载失败，连不上官方下载站：%s", showURL(p.url)).hint("看看这台电脑是不是断网了；要走代理就先设 HTTPS_PROXY")
		}
		return "", fail(exitEnv, "download_failed", "下载失败：%v", err)
	}
	defer res.conn.Close()
	// Ctrl-C ends a download at once instead of after the next read.
	defer context.AfterFunc(ctx, func() { res.conn.Close() })()
	if res.status != 200 {
		return "", fail(exitEnv, "download_failed", "下载失败，官方下载站返回 %d", res.status)
	}
	out, err := os.CreateTemp(dir, "download-")
	if err != nil {
		return "", fail(exitEnv, "disk", "写不了文件：%v", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(res.body, p.size+1))
	err = errors.Join(err, out.Close())
	if err == nil && (n != p.size || hex.EncodeToString(h.Sum(nil)) != p.sha256) {
		err = fail(exitEnv, "checksum", "下载的文件和官方校验值对不上，已经删掉，没有安装")
	} else if err != nil && ctx.Err() == nil {
		err = fail(exitEnv, "download_failed", "下载中断了：%v", err)
	}
	if err != nil {
		os.Remove(out.Name())
		return "", err
	}
	return out.Name(), nil
}

// unzip unpacks an archive whose hash was checked. It still refuses paths and links that leave dir.
func unzip(archive, dir string, limit int64) error {
	z, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer z.Close()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, e := range z.File {
		name := strings.TrimSuffix(e.Name, "/")
		if !filepath.IsLocal(name) {
			return fmt.Errorf("压缩包里有不安全的路径：%s", e.Name)
		}
		if e.FileInfo().IsDir() {
			if err := root.MkdirAll(name, 0o755); err != nil {
				return err
			}
			continue
		}
		if !e.Mode().IsRegular() {
			return fmt.Errorf("压缩包里有不支持的文件：%s", e.Name)
		}
		if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if e.Mode()&0o111 != 0 {
			mode = 0o755
		}
		if limit -= int64(e.UncompressedSize64); limit < 0 {
			return errors.New("压缩包解开后比预期大")
		}
		if err := unzipFile(root, e, name, mode); err != nil {
			return err
		}
	}
	return nil
}

func unzipFile(root *os.Root, e *zip.File, name string, mode os.FileMode) error {
	in, err := e.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	// limit in unzip counts the declared sizes, so a file must not turn out larger than it says.
	size := int64(e.UncompressedSize64)
	n, err := io.Copy(out, io.LimitReader(in, size+1))
	if err == nil && n > size {
		err = fmt.Errorf("压缩包里的文件比声明的大：%s", e.Name)
	}
	return errors.Join(err, out.Close())
}

func installBrowser(ctx context.Context, f fetcher, p pin, home string) (string, error) {
	final := filepath.Join(home, "browser-"+pinnedVersion)
	program := filepath.Join(final, p.dir, p.name)
	if _, err := os.Stat(program); err == nil {
		return program, nil
	}
	if err := needSpace(home, p.size+p.unpacked+50e6, "下载和解开浏览器"); err != nil {
		return "", err
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		return "", fail(exitEnv, "disk", "建不了文件夹：%v", err)
	}
	tmp, err := newWorkDir(home)
	if err != nil {
		return "", fail(exitEnv, "disk", "建不了文件夹：%v", err)
	}
	defer tmp.remove()
	archive, err := download(ctx, f, p, tmp.path)
	if err != nil {
		return "", err
	}
	work := filepath.Join(tmp.path, "unpacked")
	if err := os.Mkdir(work, 0o755); err != nil {
		return "", fail(exitEnv, "disk", "建不了文件夹：%v", err)
	}
	if err := unzip(archive, work, p.unpacked+1e6); err != nil {
		return "", fail(exitEnv, "unpack_failed", "解开浏览器失败：%v", err)
	}
	// It appears under its final name only when complete.
	if err := os.Rename(work, final); err != nil {
		return "", fail(exitEnv, "unpack_failed", "放不好浏览器：%v", err)
	}
	return program, nil
}

func installFont(ctx context.Context, f fetcher, home string) (string, error) {
	dir := filepath.Join(home, "fonts")
	final := filepath.Join(dir, fontPin.name)
	if _, err := os.Stat(final); err == nil {
		return final, nil
	}
	if err := needSpace(home, fontPin.size+5e6, "下载字体"); err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fail(exitEnv, "disk", "建不了文件夹：%v", err)
	}
	tmp, err := newWorkDir(home)
	if err != nil {
		return "", fail(exitEnv, "disk", "建不了文件夹：%v", err)
	}
	defer tmp.remove()
	file, err := download(ctx, f, fontPin, tmp.path)
	if err != nil {
		return "", err
	}
	return final, os.Rename(file, final)
}
