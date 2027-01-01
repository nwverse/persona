package demo

import (
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"os"
	"sort"

	_ "embed"
)

//go:embed encoder.js
var encoderJS string

const (
	stripHeight = 96       // CSS pixels under the page, for the caption
	stripPhone  = 112      // the same on a phone: three short lines and the step number
	maxFile     = 10000000 // what GitHub takes from a free account
	maxDrift    = 3.0      // mean difference per channel, of 255, between a drawn frame and the decoded one
)

func (s *Script) strip() int {
	if s.Phone {
		return stripPhone
	}
	return stripHeight
}

// videoSize is the page and the caption strip in video pixels. Encoders want even numbers, and phones may be 393 wide.
func (s *Script) videoSize() (w, h int) {
	even := func(f float64) int { return (int(f) + 1) / 2 * 2 }
	return even(float64(s.Width) * s.Scale), even(float64(s.Height+s.strip()) * s.Scale)
}

type codecInfo struct {
	Name  string `json:"name"`
	Codec string `json:"codec"`
}

type rawChunk struct {
	N    int    `json:"n"`
	Key  bool   `json:"key"`
	Data string `json:"data"`
}

func (r *recorder) encJS(out any, fn string, args ...any) error {
	return r.b.eval(r.ctx, r.enc, 0, out, fn, args...)
}

// setupEncoder checks, before anything is recorded, that the browser can encode and that every caption can be drawn.
func (r *recorder) setupEncoder(only string) (codecInfo, error) {
	var c *codecInfo
	if err := r.encJS(nil, "() => { "+encoderJS+" }"); err != nil {
		return codecInfo{}, err
	}
	w, h := r.s.videoSize()
	conf := map[string]any{"width": r.s.Width, "height": r.s.Height, "scale": r.s.Scale, "strip": r.s.strip(), "outWidth": w, "outHeight": h, "phone": r.s.Phone,
		"theme": r.s.Theme, "lang": r.s.Lang, "fps": fps, "total": len(r.s.Steps)}
	if err := r.encJS(nil, "c => __enc.init(c)", conf); err != nil {
		return codecInfo{}, err
	}
	if err := r.encJS(&c, "c => __enc.codec(c)", only); err != nil {
		return codecInfo{}, err
	}
	if c == nil {
		return codecInfo{}, fail(exitEnv, "no_encoder", "这个浏览器不会编码视频：%s（%s）", filePath(r.b.path.Path), r.b.version).
			hint("运行 demo-recorder setup --yes 下载一个能用的")
	}
	for i, st := range r.s.Steps {
		if err := r.checkGlyphs(st.Caption); err != nil {
			return *c, atScriptStep(err, i+1)
		}
		fits := true
		if err := r.encJS(&fits, "t => __enc.fits(t)", st.Caption); err != nil {
			return *c, err
		}
		if !fits {
			return *c, atScriptStep(fail(exitScript, "caption_too_long", "字幕太长，%d 行放不下：%s", map[bool]int{false: 2, true: 3}[r.s.Phone], quote(st.Caption, 30)).hint("拆成两步，每步一句"), i+1)
		}
	}
	return *c, nil
}

func (r *recorder) checkGlyphs(text string) error {
	var missing string
	if err := r.encJS(&missing, "t => __enc.missing(t)", text); err != nil {
		return err
	}
	if missing == "" {
		return nil
	}
	f := fail(exitEnv, "font_missing", "这台电脑缺字体，这些字会变成方块：%s", clip(missing, 20))
	return f.hint("运行 demo-recorder setup --font --yes 下载中文字体（%d MB，不需要管理员权限）", fontPin.size/1e6)
}

// checkPageGlyphs looks at the page's own Chinese and Japanese text: captions in English do not prove those fonts.
func (r *recorder) checkPageGlyphs() error {
	seen := map[rune]bool{}
	var text []rune
	lines := make([]string, 0, len(r.text.first))
	for line := range r.text.first {
		lines = append(lines, line)
	}
	sort.Strings(lines)
	for _, line := range lines {
		for _, c := range line {
			if isCJK(c) && !seen[c] && len(text) < 200 {
				seen[c] = true
				text = append(text, c)
			}
		}
	}
	return r.checkGlyphs(string(text))
}

type verdict struct {
	Width    int       `json:"width"`
	Height   int       `json:"height"`
	Duration float64   `json:"duration"`
	Worst    float64   `json:"worst"`
	WorstAt  int       `json:"worstAt"`
	Drift    []float64 `json:"drift"`
	Sheet    string    `json:"sheet"`
}

type video struct {
	data     []byte
	sheet    []byte
	frames   int
	width    int
	height   int
	duration float64
	drift    []float64
}

// marks picks the frame that stands for each step: just before it ends, when its action is done.
func (r *recorder) marks(total int) (marks []int, labels []string) {
	for _, s := range r.results {
		n := min(total-1, max(int(s.Start*fps)+1, int((s.End-.2)*fps)))
		marks = append(marks, n)
		labels = append(labels, fmt.Sprintf("%d / %d   %d:%02d", s.N, len(r.results), n/fps/60, n/fps%60))
	}
	return marks, labels
}

// encode draws and encodes the recording, then has the browser play the file back. A file that is too large is
// encoded again with fewer bits; one that does not play as drawn is not returned.
func (r *recorder) encode(codec codecInfo, progress func(string)) (*video, error) {
	total := int(math.Round(r.end * fps))
	marks, labels := r.marks(total)
	timeline := map[string]any{"moves": r.moves, "clicks": r.clicks, "keys": r.keys, "captions": r.captions}
	if err := r.encJS(nil, "t => __enc.timeline(t)", timeline); err != nil {
		return nil, err
	}
	// Still pages take far fewer bits than they are given, so ask for more than fits and come back down if needed.
	bitrate := min(4e6, 1.7*maxFile*8/r.end)
	for try := 0; try < 4; try++ {
		progress(fmt.Sprintf("正在编码 %.0f 秒的视频…", r.end))
		t, err := r.encodeOnce(codec, bitrate, total, marks)
		if err != nil {
			return nil, err
		}
		data, mime := muxMP4(t), "video/mp4"
		if codec.Name == "vp9" {
			data, mime = muxWebM(t), "video/webm"
		}
		if len(data) > maxFile {
			bitrate *= .85 * maxFile / float64(len(data))
			continue
		}
		progress("正在回放检查…")
		return r.check(data, mime, t, marks, labels)
	}
	return nil, fail(exitCheck, "too_large", "画面变化太多，压不进 10 MB").hint("缩短一点，或者把 scale 写成 1")
}

// settles reports that the picture stops changing at frame i after moving for a while, such as at the end of a
// scroll. Without a complete frame there, smears of the movement would stay until the next one.
func settles(frames []frameRef, i int) bool {
	const run, still = 8, 6
	return i >= run && frames[i].n-frames[i-run].n <= 2*run && (i+1 == len(frames) || frames[i+1].n-frames[i].n >= still)
}

func (r *recorder) encodeOnce(codec codecInfo, bitrate float64, total int, marks []int) (track, error) {
	w, h := r.s.videoSize()
	t := track{width: w, height: h, fps: fps, codec: codec.Codec}
	if err := r.encJS(nil, "b => __enc.start(b)", math.Round(bitrate)); err != nil {
		return t, err
	}
	take := func(chunks []rawChunk) error {
		for _, c := range chunks {
			if c.N != len(t.samples) {
				return fail(exitCheck, "encode_failed", "编码丢了画面：第 %d 帧", len(t.samples))
			}
			raw, err := base64.StdEncoding.DecodeString(c.Data)
			if err != nil {
				return err
			}
			t.samples = append(t.samples, sample{raw, c.Key})
		}
		return nil
	}
	for i, f := range r.frames {
		to := total
		if i+1 < len(r.frames) {
			to = min(total, r.frames[i+1].n)
		}
		if f.n >= to {
			continue
		}
		raw, err := os.ReadFile(f.file)
		if err != nil {
			return t, err
		}
		img := base64.StdEncoding.EncodeToString(raw)
		for from := f.n; from < to; from += 60 {
			var chunks []rawChunk
			if err := r.encJS(&chunks, "(i, a, b, m, k) => __enc.frames(i, a, b, m, k)", img, from, min(to, from+60), marks, from == f.n && settles(r.frames, i)); err != nil {
				return t, err
			}
			if err := take(chunks); err != nil {
				return t, err
			}
			img = ""
		}
	}
	var last struct {
		Chunks      []rawChunk `json:"chunks"`
		Description string     `json:"description"`
		Color       struct {
			FullRange bool   `json:"fullRange"`
			Matrix    string `json:"matrix"`
		} `json:"color"`
	}
	if err := r.encJS(&last, "() => __enc.finish()"); err != nil {
		return t, err
	}
	if err := take(last.Chunks); err != nil {
		return t, err
	}
	if len(t.samples) != total || total == 0 || !t.samples[0].key {
		return t, fail(exitCheck, "encode_failed", "编码出来 %d 帧，应该是 %d 帧", len(t.samples), total)
	}
	t.fullRange, t.matrix = last.Color.FullRange, 1
	if last.Color.Matrix == "smpte170m" || last.Color.Matrix == "bt470bg" {
		t.matrix = 6
	}
	var err error
	t.config, err = base64.StdEncoding.DecodeString(last.Description)
	if err == nil && codec.Name == "h264" && len(t.config) == 0 {
		err = fail(exitCheck, "encode_failed", "编码器没有给出解码参数")
	}
	return t, err
}

func (r *recorder) check(data []byte, mime string, t track, marks []int, labels []string) (*video, error) {
	title := r.s.Title
	if title == "" {
		title = "demo-recorder"
	}
	var v verdict
	if err := r.encJS(&v, "(f, m, k, l, t) => __enc.verify(f, m, k, l, t)", base64.StdEncoding.EncodeToString(data), mime, marks, labels, title); err != nil {
		if r.ctx.Err() != nil {
			return nil, context.Cause(r.ctx)
		}
		return nil, fail(exitCheck, "check_failed", "录好的视频放不出来：%v", err)
	}
	if err := judge(v, t, r.results); err != nil {
		return nil, err
	}
	sheet, err := base64.StdEncoding.DecodeString(v.Sheet)
	return &video{data, sheet, len(t.samples), v.Width, v.Height, v.Duration, v.Drift}, err
}

// judge compares the decoded file with what was meant to be in it.
func judge(v verdict, t track, steps []StepResult) error {
	want := float64(len(t.samples)) / float64(t.fps)
	switch {
	case v.Width != t.width || v.Height != t.height:
		return fail(exitCheck, "check_failed", "视频尺寸是 %d×%d，应该是 %d×%d", v.Width, v.Height, t.width, t.height)
	case math.IsNaN(v.Duration) || math.Abs(v.Duration-want) > .2:
		return fail(exitCheck, "check_failed", "视频长 %.1f 秒，应该是 %.1f 秒", v.Duration, want)
	case v.Worst > maxDrift:
		f := fail(exitCheck, "check_failed", "视频里的画面和录到的对不上（差 %.1f）", v.Worst)
		if v.WorstAt < len(steps) {
			f.Step = steps[v.WorstAt].N
		}
		return f
	}
	return nil
}
