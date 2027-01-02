package demo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxSteps       = 60
	maxPlanned     = 180.0
	defaultTimeout = 10.0
	maxTimeout     = 60.0
	typeInterval   = 0.07
)

// Script is one recording: the window and the steps, in order.
type Script struct {
	Title string   `json:"title"`
	Lang  string   `json:"lang"`
	Size  string   `json:"size"`
	Scale float64  `json:"scale"`
	Theme string   `json:"theme"`
	Serve string   `json:"serve"`
	Allow []string `json:"allow"`
	Steps []Step   `json:"steps"`

	Width  int  `json:"-"`
	Height int  `json:"-"`
	Phone  bool `json:"-"` // laid out and touched like a phone
}

// Step does exactly one thing: open, click, type, press, scroll, wait or pause.
type Step struct {
	Open   *string         `json:"open"`
	Click  *string         `json:"click"`
	Type   *string         `json:"type"`
	Press  *string         `json:"press"`
	Scroll json.RawMessage `json:"scroll"`
	Wait   *string         `json:"wait"`
	Pause  *float64        `json:"pause"`

	Into    string  `json:"into"`    // type: the field
	Clear   bool    `json:"clear"`   // type: empty the field first
	Nth     int     `json:"nth"`     // which match, from 1, when several are visible
	Say     *string `json:"say"`     // caption; absent keeps the previous one, "" removes it
	Hold    float64 `json:"hold"`    // the step lasts at least this many seconds
	Timeout float64 `json:"timeout"` // seconds to wait for the element or the page

	Kind     string  `json:"-"`
	Target   string  `json:"-"`
	ScrollBy float64 `json:"-"`
	Keys     []key   `json:"-"`
	Caption  string  `json:"-"` // what is on screen during the step
}

var sizeRE = regexp.MustCompile(`^(\d{3,4})x(\d{3,4})$`)

// LoadScript reads and checks a script file. A relative serve directory is resolved against the script's own.
func LoadScript(path string) (*Script, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fail(exitScript, "script_unreadable", "读不了脚本 %s：%v", filePath(path), err)
	}
	s, err := ParseScript(raw)
	if err != nil {
		return nil, err
	}
	if s.Serve != "" {
		if !filepath.IsAbs(s.Serve) {
			s.Serve = filepath.Join(filepath.Dir(path), s.Serve)
		}
		if st, err := os.Stat(s.Serve); err != nil || !st.IsDir() {
			return nil, fail(exitScript, "serve_missing", "serve 写的文件夹不存在：%s", filePath(s.Serve))
		}
	}
	return s, nil
}

// ParseScript decodes a script strictly: an unknown field is an error, not a step that silently does nothing.
func ParseScript(raw []byte) (*Script, error) {
	raw = bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var s Script
	if err := dec.Decode(&s); err != nil {
		return nil, jsonFailure(raw, dec, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fail(exitScript, "script_invalid", "脚本的 JSON 后面还有多余内容")
	}
	if err := s.normalize(); err != nil {
		return nil, err
	}
	return &s, nil
}

func jsonFailure(raw []byte, dec *json.Decoder, err error) error {
	off := dec.InputOffset()
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syn):
		off = syn.Offset
	case errors.As(err, &typ):
		off = typ.Offset
	}
	off = max(0, min(off, int64(len(raw))))
	line := 1 + bytes.Count(raw[:off], []byte("\n"))
	msg := err.Error()
	if name, ok := strings.CutPrefix(msg, "json: unknown field "); ok {
		return fail(exitScript, "script_invalid", "脚本里有不认识的字段 %s（第 %d 行附近）", quote(name, 60), line)
	}
	return fail(exitScript, "script_invalid", "脚本不是合格的 JSON（第 %d 行附近）：%s", line, msg)
}

func (s *Script) normalize() error {
	bad := func(format string, args ...any) error { return fail(exitScript, "script_invalid", format, args...) }
	if s.Lang == "" {
		s.Lang = "zh"
	}
	if s.Lang != "zh" && s.Lang != "en" && s.Lang != "ja" {
		return bad("lang 只能是 zh、en 或 ja")
	}
	if s.Theme == "" {
		s.Theme = "light"
	}
	if s.Theme != "light" && s.Theme != "dark" {
		return bad("theme 只能是 light 或 dark")
	}
	if s.Size == "" {
		s.Size = "1280x800"
	}
	if s.Size == "phone" {
		s.Size = "390x844"
	}
	m := sizeRE.FindStringSubmatch(s.Size)
	if m == nil {
		return bad("size 要写成 1280x800 这样，或者写 phone")
	}
	s.Width, _ = strconv.Atoi(m[1])
	s.Height, _ = strconv.Atoi(m[2])
	s.Phone = s.Width >= 360 && s.Width <= 480 && s.Height >= 640 && s.Height <= 932
	if !s.Phone && (s.Width < 1280 || s.Height < 800 || s.Width > 1920 || s.Height > 1200 || s.Width%2 != 0 || s.Height%2 != 0) {
		return bad("size 有两档：手机宽 360 到 480、高 640 到 932；桌面宽 1280 到 1920、高 800 到 1200，桌面的宽高要是双数。现在写的是 %s", s.Size)
	}
	if s.Scale == 0 {
		s.Scale = 1
		if s.Phone {
			s.Scale = 2
		} else if s.Width <= 1440 && s.Height <= 900 {
			s.Scale = 1.5
		}
	}
	if s.Phone && s.Scale != 2 && s.Scale != 3 {
		return bad("手机宽的 scale 只能是 2 或 3")
	}
	if !s.Phone && s.Scale != 1 && s.Scale != 1.5 && s.Scale != 2 {
		return bad("桌面宽的 scale 只能是 1、1.5 或 2")
	}
	if float64(s.Width)*s.Scale > 2560 {
		return bad("size 乘以 scale 之后太大，宽度最多 2560")
	}
	for _, a := range s.Allow {
		if err := checkAllowEntry(a); err != nil {
			return err
		}
	}
	if len(s.Steps) == 0 {
		return bad("脚本里没有 steps")
	}
	if len(s.Steps) > maxSteps {
		return bad("最多 %d 步，现在有 %d 步", maxSteps, len(s.Steps))
	}
	caption := ""
	for i := range s.Steps {
		if err := s.Steps[i].normalize(s, i); err != nil {
			return atScriptStep(err, i+1)
		}
		if s.Steps[i].Say != nil {
			caption = strings.TrimSpace(*s.Steps[i].Say)
		}
		s.Steps[i].Caption = caption
	}
	if s.Steps[0].Kind != "open" {
		return bad("第 1 步必须是 open（打开网页）")
	}
	if p := s.Planned(); p > maxPlanned {
		return bad("预计要 %.0f 秒，最长 %.0f 秒，请拆成几段", p, maxPlanned)
	}
	return nil
}

func atScriptStep(err error, step int) error {
	var f *Failure
	if errors.As(err, &f) {
		g := *f
		g.Step = step
		return &g
	}
	return err
}

func (st *Step) normalize(s *Script, i int) error {
	bad := func(format string, args ...any) error { return fail(exitScript, "script_invalid", format, args...) }
	var kinds []string
	text := func(name string, v *string) {
		if v != nil {
			kinds = append(kinds, name)
			st.Target = *v
		}
	}
	text("open", st.Open)
	text("click", st.Click)
	text("type", st.Type)
	text("press", st.Press)
	text("wait", st.Wait)
	if len(st.Scroll) > 0 {
		kinds = append(kinds, "scroll")
	}
	if st.Pause != nil {
		kinds = append(kinds, "pause")
	}
	if len(kinds) != 1 {
		return bad("每步只能做一件事（open、click、type、press、scroll、wait、pause 选一个），这里写了 %d 个", len(kinds))
	}
	st.Kind = kinds[0]
	if st.Kind != "scroll" && st.Kind != "pause" && strings.TrimSpace(st.Target) == "" {
		return bad("%s 的内容是空的", st.Kind)
	}
	switch st.Kind {
	case "open":
		if strings.HasPrefix(st.Target, "/") && !strings.HasPrefix(st.Target, "//") {
			if s.Serve == "" {
				return bad("open 写了 %s，但没有写 serve（要录的文件夹）", showURL(st.Target))
			}
		} else if err := checkOpenURL(st.Target); err != nil {
			return err
		}
	case "type":
		if st.Into == "" {
			return bad("type 要用 into 写明输入到哪个框")
		}
		if strings.ContainsAny(st.Target, "\r\n\t") {
			return bad("type 不能带换行或制表符，换行请用 press")
		}
		if utf8.RuneCountInString(st.Target) > 200 {
			return bad("type 一次最多 200 个字")
		}
	case "press":
		k, err := parseKeys(st.Target)
		if err != nil {
			return err
		}
		st.Keys = k
	case "scroll":
		if err := json.Unmarshal(st.Scroll, &st.ScrollBy); err != nil {
			if err := json.Unmarshal(st.Scroll, &st.Target); err != nil || strings.TrimSpace(st.Target) == "" {
				return bad("scroll 要写元素（文字），或者向下滚多少像素（数字）")
			}
		} else if st.ScrollBy == 0 || math.Abs(st.ScrollBy) > 20000 {
			return bad("scroll 的像素数不能是 0，也不能超过 20000")
		}
	case "pause":
		if *st.Pause <= 0 || *st.Pause > 30 {
			return bad("pause 要在 0 到 30 秒之间")
		}
	}
	if st.Into != "" && st.Kind != "type" {
		return bad("into 只能和 type 一起用")
	}
	if st.Clear && st.Kind != "type" {
		return bad("clear 只能和 type 一起用")
	}
	if st.Nth < 0 || st.Hold < 0 || st.Hold > 30 {
		return bad("nth 从 1 开始，hold 在 0 到 30 秒之间")
	}
	if st.Timeout == 0 {
		st.Timeout = defaultTimeout
	}
	if st.Timeout < 0 || st.Timeout > maxTimeout {
		return bad("timeout 在 0 到 %.0f 秒之间", maxTimeout)
	}
	if st.Say != nil {
		for _, r := range *st.Say {
			if unicode.IsControl(r) {
				return bad("字幕里不能有换行或控制字符，长了会自动换行")
			}
		}
	}
	return nil
}

// ReadingTime is how long a caption must stay to be read once: five CJK characters or 2.8 Latin words a second.
func ReadingTime(text string) float64 {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	cjk, words, inWord := 0, 0, false
	for _, r := range text {
		switch {
		case isCJK(r):
			cjk++
			inWord = false
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if !inWord {
				words++
			}
			inWord = true
		default:
			inWord = false
		}
	}
	return 1 + float64(cjk)/5 + float64(words)/2.8
}

func isCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// Planned is how long the step lasts when the page keeps up. Page speed is absorbed by it, so runs last the same.
func (st *Step) Planned() float64 {
	base := map[string]float64{"open": 2, "click": 1.8, "press": 1.4, "scroll": 1.8, "wait": 1}[st.Kind]
	switch st.Kind {
	case "type":
		base = 2 + typeInterval*float64(utf8.RuneCountInString(st.Target))
	case "pause":
		base = *st.Pause
	}
	d := max(base, st.Hold)
	if st.Say != nil {
		d = max(d, ReadingTime(*st.Say))
	}
	return math.Ceil(d*10) / 10
}

// Planned is the expected length of the whole video.
func (s *Script) Planned() float64 {
	t := 0.0
	for i := range s.Steps {
		t += s.Steps[i].Planned()
	}
	return t
}

func stepNote(i int, text string) string { return fmt.Sprintf("第 %d 步：%s", i+1, text) }

// Describe names a step in messages and in the report. Nothing that looks private is spelled out.
func (st *Step) Describe() string {
	target := scrub(st.Target)
	switch st.Kind {
	case "open":
		target = string(showURL(st.Target))
	case "type":
		return "在 " + scrub(st.Into) + " 输入文字"
	case "scroll":
		if st.Target == "" {
			return fmt.Sprintf("滚动 %.0f 像素", st.ScrollBy)
		}
		return "滚动到 " + target
	case "pause":
		return fmt.Sprintf("停 %g 秒", *st.Pause)
	}
	return map[string]string{"open": "打开 ", "click": "点 ", "press": "按 ", "wait": "等 "}[st.Kind] + target
}
