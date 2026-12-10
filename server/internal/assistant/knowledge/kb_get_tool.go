package knowledge

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/knowledge/recordingview"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// RenderKBGetTool is the kb_get tool's read path: parameter validation, entity resolution, the outward-document
// guard, recording windows and the optional truncated-transcript hour index. The assistant root only supplies the
// locale and recording action-line callbacks.
func RenderKBGetTool(
	e *kb.Engine,
	kind, id, section, from, to string,
	recentCharsArg *int,
	limit, maxBytes, offset int,
	outward bool,
	loc *time.Location,
	lang i18n.Lang,
	minutesActions func(id string, m *kb.Minutes) string,
	recapActions func(id string, rc *kb.DayRecap) string,
	recordingsAt func(kind, id string) string,
) (string, error) {
	section, recentChars, err := KBGetRecentChars(section, recentCharsArg)
	if err != nil {
		return "", err
	}
	from, to = strings.TrimSpace(from), strings.TrimSpace(to)
	if kind != kb.KindRecording && (from != "" || to != "") {
		return "", fmt.Errorf("from/to are supported only for kind=%q", kb.KindRecording)
	}
	_, _, windowActive, err := recordingview.ParseWindow(from, to)
	if err != nil {
		return "", err
	}
	var allowDoc func(string) bool
	if kind == kb.KindDoc && outward {
		allowDoc = func(docID string) bool {
			it, ok := e.Store.Item(kb.KindDoc, docID)
			return !ok || !DocSensitive(it.Sensitive, it.Category)
		}
	}
	resolved, hint := e.ResolveEntityID(kind, id, allowDoc)
	if kind == kb.KindDoc && outward {
		if it, ok := e.Store.Item(kb.KindDoc, resolved); ok && DocSensitive(it.Sensitive, it.Category) {
			return "", fmt.Errorf("%s/%s: %w", kind, id, kb.ErrNotFound)
		}
	}
	d, err := e.Get(kind, resolved, recentChars)
	if err != nil {
		if hint != "" {
			return "", fmt.Errorf("%s/%s: %w (%s)", kind, id, err, hint)
		}
		return "", fmt.Errorf("%s/%s: %w", kind, id, err)
	}
	var plan *recordingPlan
	if kind == kb.KindRecording {
		plan, err = prepareRecordingPlan(e, d, from, to, windowActive, section, limit, offset, recentChars, recentCharsArg != nil)
		if err != nil {
			return "", fmt.Errorf("%s/%s: %w", kind, id, err)
		}
	}
	var review strings.Builder
	WriteProjectReview(&review, lang, d.ProjectMode, d.Freshness, d.Sources, false)
	render := kbGetRender{
		e:              e,
		kind:           kind,
		detail:         d,
		section:        section,
		limit:          limit,
		offset:         offset,
		loc:            loc,
		lang:           lang,
		review:         review.String(),
		minutesActions: minutesActions,
		recapActions:   recapActions,
		recordingsAt:   recordingsAt,
	}
	out, info := render.run(maxBytes)
	if plan == nil || !plan.indexAllowed() || (!plan.recentClipped && !info.transcriptCut()) {
		return out, nil
	}
	footer := plan.hourFooter(d)
	if footer == "" || EstTokens(out)+EstTokens(footer)+1 > GetMaxTokens {
		return out, nil
	}
	byteLimit := 0
	if section == "" || section == "all" || maxBytes > 0 {
		byteLimit = effectiveKBGetMaxBytes(maxBytes)
	}
	if byteLimit > 0 && len(out)+len(footer) > byteLimit {
		reduced := byteLimit - len(footer) - 1
		if reduced < MinKBGetMaxBytes {
			return out, nil
		}
		candidate, _ := render.run(reduced)
		if len(candidate)+len(footer) > byteLimit || EstTokens(candidate)+EstTokens(footer)+1 > GetMaxTokens {
			return out, nil
		}
		out = candidate
	}
	if byteLimit > 0 && len(out)+len(footer) > byteLimit {
		return out, nil
	}
	return out + footer, nil
}

type recordingPlan struct {
	rec           kb.Recording
	zone          *time.Location
	recentClipped bool
	section       string
	limit         int
	offset        int
}

func prepareRecordingPlan(
	e *kb.Engine,
	d *kb.Detail,
	from, to string,
	windowActive bool,
	section string,
	limit, offset, recentChars int,
	explicitRecent bool,
) (*recordingPlan, error) {
	var rec kb.Recording
	if err := json.Unmarshal(d.Meta, &rec); err != nil || rec.StartedAt.IsZero() {
		if windowActive {
			return nil, fmt.Errorf("recording start time is unavailable, so from/to cannot be applied")
		}
		return nil, nil
	}
	zone := time.UTC
	if e.Store != nil && e.Store.Zone() != nil {
		zone = e.Store.Zone()
	}
	zone = recordingwire.RecordingZone(&rec, zone)
	lines, err := recordingview.SelectLines(d.Segments, rec, zone, from, to)
	if err != nil {
		return nil, err
	}
	if windowActive {
		text := strings.Join(lines, "\n")
		if text == "" {
			text = fmt.Sprintf("[no transcript lines in from=%q to=%q; times use the recording's local clock]", from, to)
		}
		// Without an explicit recent_chars the window selects from the complete retained transcript; max_bytes, the
		// token ceiling and offset/limit still bound the answer. An explicit recent_chars keeps its old hard prefix.
		if explicitRecent {
			if recentChars <= 0 {
				text = ""
			} else {
				text = textfmt.Clip(text, recentChars)
			}
		}
		d.Recent = text
		return nil, nil
	}
	if recentChars <= 0 || len(lines) == 0 {
		return nil, nil
	}
	fullRunes := utf8.RuneCountInString(strings.Join(lines, "\n"))
	return &recordingPlan{
		rec:           rec,
		zone:          zone,
		recentClipped: fullRunes > recentChars,
		section:       section,
		limit:         limit,
		offset:        offset,
	}, nil
}

func (p *recordingPlan) indexAllowed() bool {
	if p.limit > 0 || p.offset > 0 {
		return false
	}
	return p.section == "" || p.section == "all" || p.section == "messages"
}

func (p *recordingPlan) hourFooter(d *kb.Detail) string {
	index := recordingview.HourIndex(d.Segments, p.rec, p.zone, d.Speakers)
	if index == "" {
		return ""
	}
	return "\n" + index
}

func effectiveKBGetMaxBytes(maxBytes int) int {
	if maxBytes <= 0 {
		return DefaultKBGetMaxBytes
	}
	return min(max(maxBytes, MinKBGetMaxBytes), MaxKBGetMaxBytes)
}

type kbGetRender struct {
	e              *kb.Engine
	kind           string
	detail         *kb.Detail
	section        string
	limit          int
	offset         int
	loc            *time.Location
	lang           i18n.Lang
	review         string
	minutesActions func(id string, m *kb.Minutes) string
	recapActions   func(id string, rc *kb.DayRecap) string
	recordingsAt   func(kind, id string) string
}

type kbGetRenderInfo struct {
	raw             string
	transcriptStart int
	fit             kbGetFitInfo
}

func (i kbGetRenderInfo) transcriptCut() bool {
	if i.transcriptStart < 0 || !i.fit.cut {
		return false
	}
	if i.fit.prefixCut {
		return true
	}
	return i.fit.omittedEnd > i.transcriptStart && i.fit.omittedStart < len(i.raw)
}

func (r kbGetRender) run(maxBytes int) (string, kbGetRenderInfo) {
	d := r.detail
	if (r.section == "" || r.section == "all") && r.limit == 0 {
		raw := renderKBGetFullRaw(r.e, r.kind, d, 0, 0, r.loc, r.lang, r.review, r.minutesActions, r.recapActions, r.recordingsAt)
		start := -1
		if r.kind == kb.KindRecording {
			start = recordingTranscriptStart(raw)
		}
		out, fit := fitKBGetBoundedInfo(raw, d.Path, maxBytes, r.offset)
		return out, kbGetRenderInfo{raw: raw, transcriptStart: start, fit: fit}
	}
	if r.section == "messages" && r.limit == 0 && r.offset == 0 && r.kind == kb.KindRecording {
		raw := renderKBGetMessages(r.kind, d, 0, 0, r.loc)
		start := recordingTranscriptStart(raw)
		out, tokenCut := fitKBGetInfo(raw, d.Path)
		fit := kbGetFitInfo{}
		if tokenCut {
			fit = kbGetFitInfo{cut: true, prefixCut: true}
		}
		if maxBytes > 0 {
			var byteFit kbGetFitInfo
			out, byteFit = fitKBGetBoundedInfo(out, d.Path, maxBytes, 0)
			if tokenCut {
				byteFit.cut, byteFit.prefixCut = true, true
			}
			fit = byteFit
		}
		return out, kbGetRenderInfo{raw: raw, transcriptStart: start, fit: fit}
	}
	out := RenderKBGet(r.e, r.kind, d, r.section, r.limit, r.offset, r.loc, r.lang, r.review, r.minutesActions, r.recapActions, r.recordingsAt)
	if maxBytes > 0 {
		out = FitKBGetBounded(out, d.Path, maxBytes, 0)
	}
	return out, kbGetRenderInfo{}
}

func recordingTranscriptStart(raw string) int {
	const heading = "\ntranscript.md:\n"
	at := strings.LastIndex(raw, heading)
	if at < 0 {
		return -1
	}
	return at + len(heading)
}
