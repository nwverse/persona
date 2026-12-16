package kb

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// Tier-quota interleaved search for the kb_search tool.
//
// The knowledge base holds two source layers:
//
//   - layerOriginal (primary records): chat message days, mail/message originals, meeting transcripts and minutes
//     originals, document originals and notes, plus the per-source profile pages and the ExtraDirs note files.
//   - layerDerived (curation pages): the distilled pages the knowledge curation writes from those records for
//     projects and topics — projects/<id>/summary.md, projects/<id>/log.md and topics/<slug>/summary.md.
//
// The search ranks across all matching files, reserves slots across kinds
// and layers, and relaxes the match only when no strict results exist.

// Source layers for a search hit. They are untyped constants rather than a named int type: the kb domain ratchet
// counts named primitive type declarations against a baseline that only shrinks.
const (
	// layerOriginal is a primary record or a per-source page (chat days, transcripts, docs, notes, …).
	layerOriginal = 0
	// layerDerived is a curated project/topic summary or log page distilled from primary records.
	layerDerived = 1

	fallbackNone      = 0
	fallbackProximity = 1
	fallbackRelaxedOR = 2
)

// searchLayerTag is the stable, English, model-facing label rendered before each hit line.
func searchLayerTag(layer int) string {
	if layer == layerDerived {
		return "[derived]"
	}
	return "[original]"
}

// tieredHit is a line hit carrying its source layer and the match metadata the relaxed ordering uses.
type tieredHit struct {
	Hit
	Layer        int
	WordHits     int
	WindowHits   int
	Recency      time.Time
	Score        float64
	kind, entity string
}

// searchReport is the result of searchTiered; FormatSearchReport renders it for the kb_search tool.
type searchReport struct {
	Query            string
	Words            []string
	Hits             []tieredHit
	Fallback         bool
	FallbackMode     int
	SkippedExtraDirs int
}

// searchLayerOf classifies a slash-form path relative to the data dir (or an absolute ExtraDir path) into the
// original or derived layer. Only the curation's distilled project/topic pages are derived; every other searched
// file is a primary record or a per-source profile.
func searchLayerOf(rel string) int {
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 3 && (parts[0] == KindProject || parts[0] == KindTopic) {
		if parts[2] == "summary.md" || parts[2] == "log.md" {
			return layerDerived
		}
	}
	return layerOriginal
}

// hasAny reports whether lowered text contains at least one of the folded query words (the relaxed OR gate).
func hasAny(lowered string, ws []string) bool {
	for _, w := range ws {
		if strings.Contains(lowered, w) {
			return true
		}
	}
	return false
}

// countWordHits counts the distinct query words found in a folded line.
func countWordHits(foldedLine string, ws []string) int {
	n := 0
	for _, w := range ws {
		if strings.Contains(foldedLine, w) {
			n++
		}
	}
	return n
}

// Prefer source dates to the time an archive was copied. Recordings use
// the same accepted metadata snapshot as searchText (including journal undo).
func hitRecency(rel string, st fileStat, raw string, recording map[string]map[string][]byte) time.Time {
	kind, id, _ := entryOf(rel)
	switch kind {
	case KindChat:
		if strings.Contains(rel, "/messages/") {
			if d, err := time.Parse(time.DateOnly, strings.TrimSuffix(filepath.Base(rel), ".md")); err == nil {
				return d
			}
		}
	case KindRecording:
		var meta struct {
			Started time.Time `json:"started_at"`
		}
		if json.Unmarshal(recording[id]["meta.json"], &meta) == nil && !meta.Started.IsZero() {
			return meta.Started
		}
		if st.mod == 0 {
			if f := statFile(st.path); f.ok {
				return time.Unix(0, f.mod)
			}
		}
	case KindDoc, KindMeeting, KindEvent:
		var meta struct {
			Modified time.Time `json:"modified_at"`
			At       time.Time `json:"at"`
		}
		if json.Unmarshal([]byte(raw), &meta) == nil {
			if !meta.Modified.IsZero() {
				return meta.Modified
			}
			if !meta.At.IsZero() {
				return meta.At
			}
		}
	}
	return time.Unix(0, st.mod)
}

func lineSkipped(l string, skips []func(line string) bool) bool {
	for _, f := range skips {
		if f(l) {
			return true
		}
	}
	return false
}

// collectTiered visits every eligible file that can improve the result.
// Index pruning is independent of both the page size and the coverage counter.
func (e *Engine) collectTiered(ws []string, fileKeeps func(string) bool, filter *searchFilter,
	extraDirs []string, messages bool, limit int, anyWord, proximityMode bool, kindFilter string,
	skipPath func(rel string) bool, skips []func(line string) bool, coverage *searchCoverage,
) []tieredHit {
	var recording map[string]map[string][]byte
	if kindFilter == "" || kindFilter == KindRecording {
		recording = e.Store.recordingSearchView()
	}
	folded := e.foldedMeetingFiles()
	gen := e.find.begin()
	o := e.rankedFiles(kindFilter, messages)
	now := e.now()
	entityCap := max(3, limit/8)
	type bucketKey struct {
		kind  string
		layer int
	}
	buckets := make(map[bucketKey]*searchBucket)
	eligible := func(rel string) bool {
		return (kindFilter == "" || strings.HasPrefix(rel, kindFilter+"/")) &&
			kbSearchAllowed(rel) && (skipPath == nil || !skipPath(rel)) && !folded(rel)
	}
	scanText := func(rel string, t *findText, ok bool) {
		if !ok || !fileKeeps(t.lower) || strings.HasPrefix(rel, KindDoc+"/") && isUntitledDocStubContent(rel, t.raw) {
			return
		}
		kind, entity := searchEntity(rel)
		at := hitRecency(rel, t.stat, t.raw, recording)
		h := tieredHit{Hit: Hit{Path: rel}, kind: kind, entity: entity, Layer: searchLayerOf(rel), Recency: at}
		key := bucketKey{kind, h.Layer}
		b := buckets[key]
		if b == nil {
			b = &searchBucket{counts: make(map[string]int)}
			buckets[key] = b
		}
		if proximityMode {
			// Every window in a file has the same rank.
			n := entityCap
			if coverage != nil {
				n = max(n, coverage.maxCount-coverage.total)
			}
			h.WordHits, h.WindowHits = len(ws), len(ws)
			for _, snippet := range proximitySnippets(t, ws, skips, n) {
				coverage.match(rel, t.raw)
				h.Line = snippet
				b.offer(h, limit, entityCap)
			}
			return
		}
		if anyWord {
			lines := nonEmptyLines(t, skips)
			for i, ln := range lines {
				if !hasAny(ln.folded, ws) {
					continue
				}
				coverage.match(rel, t.raw)
				h.Line = ln.trimmed
				h.WordHits = countWordHits(ln.folded, ws)
				h.WindowHits = windowWordHits(lines, i, ws)
				b.offer(h, limit, entityCap)
			}
			return
		}

		decay := searchDecay(now, at)
		uniform := !strings.HasSuffix(rel, ".json")
		matched := 0
		for l := range strings.SplitSeq(t.raw, "\n") {
			fl := l
			if !t.same {
				fl = fold(l)
			}
			if !hasAll(fl, ws) || lineSkipped(l, skips) {
				continue
			}
			coverage.match(rel, t.raw)
			if !uniform || matched < entityCap {
				h.Line = strings.TrimSpace(l)
				h.Score = fieldWeight(rel, h.Line, ws) * decay
				b.offer(h, limit, entityCap)
			}
			matched++
			if uniform && matched >= entityCap && (coverage == nil || coverage.full()) {
				break // later lines of this file cannot improve the rank
			}
		}
	}

	scanFile := func(p, rel string) {
		t, _, ok := e.searchText(p, gen, recording)
		scanText(rel, t, ok)
	}

	// A day has a single score known before reading it. Once counting
	// saturates, only days that can improve the chat bucket need opening.
	strict := !anyWord && !proximityMode
	dayCanRank := func(d *dirEnt) bool {
		if !strict || coverage != nil && !coverage.full() {
			return true
		}
		b := buckets[bucketKey{KindChat, layerOriginal}]
		if b == nil || len(b.hits) < limit {
			return true
		}
		last := b.hits[limit-1]
		at, err := time.Parse(time.DateOnly, strings.TrimSuffix(d.name, ".md"))
		return err != nil || compareHits(tieredHit{Hit: Hit{Path: d.rel}, Recency: at, Score: searchDecay(now, at)}, last) < 0
	}

	type candidate struct {
		d     *dirEnt
		st    fileTime
		score float64
	}
	workers := max(1, min(8, runtime.NumCPU()))
	scanEnts := func(l []*dirEnt, days bool, capacity int) {
		if days && filter == nil {
			for _, d := range l {
				if d.kind == KindChat && dayCanRank(d) && (skipPath == nil || !skipPath(d.rel)) {
					scanFile(d.path, d.rel)
				}
			}
			return
		}
		for len(l) > 0 {
			part := l[:min(1024, len(l))]
			l = l[len(part):]
			candidates := make([]candidate, len(part))
			each(len(part), workers, func(i int) {
				d := part[i]
				if days && !dayCanRank(d) {
					return
				}
				if d.kind == "" {
					if !eligible(d.rel) {
						return
					}
				} else if kindFilter != "" && d.kind != kindFilter || skipPath != nil && skipPath(d.rel) || d.kind == KindMeeting && folded(d.rel) {
					return
				}
				var st fileTime
				uniform := strict && !days && d.kind != KindRecording && strings.HasSuffix(d.name, ".md")
				if (filter != nil || uniform) && !recordingViewFile(d.rel) {
					st = statFile(d.path)
					if filter != nil && st.ok && filter.skip(d.rel, st) {
						return
					}
				}
				c := candidate{d: d, st: st}
				if uniform && st.ok {
					c.score = fieldWeight(d.rel, "", ws) * searchDecay(now, time.Unix(0, st.mod))
				}
				candidates[i] = c
			})
			candidates = slices.DeleteFunc(candidates, func(c candidate) bool { return c.d == nil })
			if strict && !days {
				slices.SortFunc(candidates, func(a, b candidate) int {
					if a.score != b.score {
						return cmp.Compare(b.score, a.score)
					}
					if a.st.mod != b.st.mod {
						return cmp.Compare(b.st.mod, a.st.mod)
					}
					return cmp.Compare(a.d.rel, b.d.rel)
				})
			}
			for _, c := range candidates {
				d := c.d
				if days && !dayCanRank(d) {
					continue
				}
				if c.score > 0 && (coverage == nil || coverage.full()) {
					kind, _ := searchEntity(d.rel)
					layer := searchLayerOf(d.rel)
					if b := buckets[bucketKey{kind, layer}]; b != nil && len(b.hits) >= capacity {
						best := tieredHit{Hit: Hit{Path: d.rel}, Score: c.score, Layer: layer, Recency: time.Unix(0, c.st.mod)}
						if compareHits(best, b.hits[capacity-1]) >= 0 {
							continue
						}
					}
				}
				if c.st.ok {
					t, ok := e.find.textAt(d.path, gen, fileStat{path: d.path, mod: c.st.mod, size: c.st.size})
					scanText(d.rel, t, ok)
				} else {
					scanFile(d.path, d.rel)
				}
			}
		}
	}

	if messages && (kindFilter == "" || kindFilter == KindChat) {
		scanEnts(o.days, true, limit)
	}
	var derived []*dirEnt
	files := o.files
	if strict && kindFilter == "" {
		files = make([]*dirEnt, 0, len(o.files))
		for _, d := range o.files {
			if (d.kind == KindProject || d.kind == KindTopic) && (d.name == "summary.md" || d.name == "log.md") {
				derived = append(derived, d)
			} else {
				files = append(files, d)
			}
		}
	}
	scanEnts(files, false, limit)
	// If enough originals from non-curated kinds already match, derived
	// pages cannot backfill. Keep a full pool when layers share entities.
	n := 0
	for k, b := range buckets {
		if k.kind != KindProject && k.kind != KindTopic {
			n += len(b.hits)
		}
	}
	capacity := limit
	if n >= limit && buckets[bucketKey{KindProject, layerOriginal}] == nil && buckets[bucketKey{KindTopic, layerOriginal}] == nil {
		capacity = max(1, derivedQuota(limit, 1))
	}
	scanEnts(derived, false, capacity)
	if kindFilter == "" {
		for _, dir := range extraDirs {
			_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if d.IsDir() && p != dir && strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				if !d.IsDir() && strings.HasSuffix(p, ".md") {
					rel, err := filepath.Rel(e.Store.Dir, p)
					if err != nil || strings.HasPrefix(rel, "..") {
						if skipPath == nil || !skipPath(p) {
							scanFile(p, filepath.ToSlash(p))
						}
					} else if eligible(filepath.ToSlash(rel)) {
						scanFile(p, filepath.ToSlash(rel))
					}
				}
				return nil
			})
		}
		scanEnts(o.moments, false, limit)
	}
	var out []tieredHit
	for _, b := range buckets {
		out = append(out, b.hits...)
	}
	return selectTiered(out, limit, kindFilter == "")
}

// derivedQuota is the maximum number of derived-layer hits a limit-sized result may carry. The derived share is
// the quarter share with a floor of two in the normal range, but it is never allowed to eat more than half the
// slots (the original-first goal): d = min(max(limit/4, 2), limit/2). Thus limit 1 -> 0 (the single slot is
// original-first), limit 2-3 -> 1, limit 4-11 -> 2, limit >= 12 -> limit/4. Callers cut the cap to the available
// count and backfill spare slots across layers.
func derivedQuota(limit, derivedAvailable int) int {
	if limit <= 0 || derivedAvailable <= 0 {
		return 0
	}
	return min(max(limit/4, 2), limit/2)
}

// searchTiered is the all-kinds query entry: tier-quota interleaving with layer labels, .search/ index pruning,
// and zero-hit fallback (script-split AND -> paragraph/nearby-line proximity AND -> CJK bigram / multi-term OR).
func (e *Engine) searchTiered(query string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) searchReport {
	return e.searchTieredScoped(query, "", messages, limit, skipPath, skip...)
}

func (e *Engine) searchTieredScoped(query, kindFilter string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) searchReport {
	return e.searchTieredCovered(nil, query, kindFilter, messages, limit, skipPath, skip...)
}

func (e *Engine) searchTieredCovered(coverage *searchCoverage, query, kindFilter string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) searchReport {
	ws := words(query)
	report := searchReport{Query: query, Words: ws}
	if len(ws) == 0 || limit <= 0 {
		return report
	}

	// Both match modes use the same directory probes for this search.
	var extraDirs []string
	if kindFilter == "" {
		for _, dir := range e.ExtraDirs {
			readable, unanswered := e.extraDirAnswers(dir)
			if readable {
				extraDirs = append(extraDirs, dir)
			}
			if unanswered {
				report.SkippedExtraDirs++
			}
		}
	}

	// Stage 1: strict same-line AND on whitespace-split words (pruned by .search/ index when available).
	andFilter := e.searchFilter(ws)
	andHits := e.collectTiered(ws, func(lowered string) bool { return hasAll(lowered, ws) },
		andFilter, extraDirs, messages, limit, false, false, kindFilter, skipPath, skip, coverage)
	if len(andHits) > 0 {
		report.Hits = andHits
		return report
	}

	// Stage 1b: if CJK/script or punctuation splitting yields multiple sub-tokens (e.g. "iOS卡顿" -> ["ios", "卡顿"]),
	// try same-line AND on those sub-tokens before relaxing across lines.
	sTokens := scriptTokens(query)
	var sFilter *searchFilter
	if len(sTokens) >= 2 && !slices.Equal(sTokens, ws) {
		sFilter = e.searchFilter(sTokens)
		segHits := e.collectTiered(sTokens, func(lowered string) bool { return hasAll(lowered, sTokens) },
			sFilter, extraDirs, messages, limit, false, false, kindFilter, skipPath, skip, coverage)
		if len(segHits) > 0 {
			report.Words = sTokens
			report.Hits = segHits
			return report
		}
	}

	// Stage 2: paragraph / nearby-line proximity AND when 2+ tokens exist (heading + bullets, adjacent lines),
	// or when an unspaced CJK compound of 4+ runes splits into boundary anchors (e.g. "知识库检索" -> "知识"+"检索").
	proxTerms := sTokens
	if len(proxTerms) < 2 {
		proxTerms = cjkAnchorTerms(sTokens)
	}
	if len(proxTerms) >= 2 {
		proxFilter := sFilter
		if proxFilter == nil || !slices.Equal(proxTerms, sTokens) {
			if slices.Equal(proxTerms, ws) {
				proxFilter = andFilter
			} else {
				proxFilter = e.searchFilter(proxTerms)
			}
		}
		// If CJK anchors differ from ws, first try same-line AND on the anchors (e.g. "知识库的检索优化").
		if !slices.Equal(proxTerms, sTokens) {
			anchorHits := e.collectTiered(proxTerms, func(lowered string) bool { return hasAll(lowered, proxTerms) },
				proxFilter, extraDirs, messages, limit, false, false, kindFilter, skipPath, skip, coverage)
			if len(anchorHits) > 0 {
				report.Words = proxTerms
				report.Fallback = true
				report.FallbackMode = fallbackProximity
				report.Hits = anchorHits
				return report
			}
		}
		proxHits := e.collectTiered(proxTerms, func(lowered string) bool { return hasAll(lowered, proxTerms) },
			proxFilter, extraDirs, messages, limit, false, true, kindFilter, skipPath, skip, coverage)
		if len(proxHits) > 0 {
			report.Words = proxTerms
			report.Fallback = true
			report.FallbackMode = fallbackProximity
			report.Hits = proxHits
			return report
		}
	}

	// Stage 3: relaxed ranked OR over CJK-bigram-expanded terms (for multi-word queries or CJK compounds >= 3 chars).
	relaxedTerms := expandCJKTerms(sTokens)
	if len(relaxedTerms) < 2 {
		return report
	}

	// The union filter keeps files that can match even a single term.
	orFilter := e.searchFilterAny(relaxedTerms)
	orHits := e.collectTiered(relaxedTerms, func(lowered string) bool { return hasAny(lowered, relaxedTerms) },
		orFilter, extraDirs, messages, limit, true, false, kindFilter, skipPath, skip, coverage)
	if len(orHits) == 0 {
		return report
	}
	report.Words = relaxedTerms
	report.Fallback = true
	report.FallbackMode = fallbackRelaxedOR
	report.Hits = orHits
	return report
}

// SearchTieredText runs the tiered search and returns the rendered kb_search tool output. It is the root-package
// entry point: the report types stay inside kb. The caller supplies the localized empty-result message when
// there are neither hits nor notices.
func (e *Engine) SearchTieredText(query string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) string {
	return FormatSearchReport(e.searchTiered(query, messages, limit, skipPath, skip...))
}

// SearchKindText preserves the plain path and line format for strict hits.
func (e *Engine) SearchKindText(query, kind string, messages bool, limit int, skipPath func(rel string) bool,
	skip ...func(line string) bool,
) string {
	return formatScopedSearch(e.searchTieredScoped(query, kind, messages, limit, skipPath, skip...), kind)
}

func formatScopedSearch(rep searchReport, kind string) string {
	if kind != "" && !rep.Fallback {
		hits := make([]Hit, len(rep.Hits))
		for i, h := range rep.Hits {
			hits[i] = h.Hit
		}
		return FormatSearchHits(hits)
	}
	return FormatSearchReport(rep)
}

// FormatSearchReport renders a tiered report in the kb_search tool's existing "path: line" style, with a stable
// source-layer tag on every hit and notices for unanswered extra directories and relaxed matching.
func FormatSearchReport(report searchReport) string {
	var b strings.Builder
	switch report.SkippedExtraDirs {
	case 0:
	case 1:
		fmt.Fprintf(&b, "[skipped] 1 extra notes folder did not answer within %s; its notes were not searched.\n", extraDirProbeBudget)
	default:
		fmt.Fprintf(&b, "[skipped] %d extra notes folders did not answer within %s; their notes were not searched.\n",
			report.SkippedExtraDirs, extraDirProbeBudget)
	}
	if report.Fallback {
		if report.FallbackMode == fallbackProximity {
			fmt.Fprintf(&b, "[fallback] no single line matched all %d query term(s) (%s); matched across nearby lines in the same entry/paragraph, ordered by recency.\n",
				len(report.Words), strings.Join(report.Words, " "))
		} else {
			fmt.Fprintf(&b, "[fallback] no line matched all %d query word(s) (%s); relaxed to any-word match, ordered by matched-word count then recency.\n",
				len(report.Words), strings.Join(report.Words, " "))
		}
	}
	for _, h := range report.Hits {
		fmt.Fprintf(&b, "%s %s: %s\n", searchLayerTag(h.Layer), h.Path, h.Line)
	}
	return b.String()
}

// FormatSearchHits renders plain line hits (the kind-filtered kb_search path) in the historical "path: line"
// format, keeping that output unchanged.
func FormatSearchHits(hits []Hit) string {
	var b strings.Builder
	for _, hit := range hits {
		fmt.Fprintf(&b, "%s: %s\n", hit.Path, hit.Line)
	}
	return b.String()
}
