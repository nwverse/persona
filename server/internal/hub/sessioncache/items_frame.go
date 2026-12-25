package sessioncache

import (
	"bytes"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
)

func marshalItemsNoHTML(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func marshalRewriteResetFrame(p ItemsFrameParams, resetSeq int) ([][]byte, error) {
	span := NewSpan(p.span.history, &resetSeq, &resetSeq, p.span.clearFloorSeq)
	frame, err := marshalItemsNoHTML(BuildItemsFrameMap(NewItemsFrameParams(
		p.machineID, p.sessionID, []proto.Item{}, span, nil,
		false, false, false, false, nil, false, false, false, false,
	)))
	if err != nil {
		return nil, err
	}
	return [][]byte{frame}, nil
}

// MarshalItemsFramesWithLimits serializes an items frame, downgrading oversized
// non-backlog rewrite broadcasts to a lightweight history-reset frame or
// splitting oversized batches into contiguous budget-bounded chunks while
// preserving seq-group boundaries whenever possible.
func MarshalItemsFramesWithLimits(p ItemsFrameParams, budget, maxRewriteBytes, maxRewriteFrames int) ([][]byte, bool, error) {
	items := p.items
	if items == nil {
		items = []proto.Item{}
	}
	fullParams := p
	fullParams.items = items
	fullParams.includeHasMore = true
	fullParams.includeMoreAfter = true
	full, err := marshalItemsNoHTML(BuildItemsFrameMap(fullParams))
	if err != nil {
		return nil, false, err
	}
	resetSeq, canDowngrade := CanDowngradeRewriteBroadcast(p.backlog, p.span, items)
	if canDowngrade && maxRewriteBytes > 0 && len(full) > maxRewriteBytes {
		frames, err := marshalRewriteResetFrame(p, resetSeq)
		return frames, err == nil, err
	}
	if budget <= 0 || len(full) <= budget || len(items) <= 1 {
		return [][]byte{full}, false, nil
	}

	itemSizes := make([]int, len(items))
	for i := range items {
		b, err := marshalItemsNoHTML(items[i])
		if err != nil {
			return nil, false, err
		}
		itemSizes[i] = len(b)
	}

	sampleSpan := p.span
	if sampleSpan.toSeq != nil && sampleSpan.fromSeq == nil {
		zero := 0
		sampleSpan.fromSeq = &zero
	}
	sampleParams := p
	sampleParams.items = []proto.Item{}
	sampleParams.span = sampleSpan
	sampleParams.includeHasMore = true
	sampleParams.includeMoreAfter = true
	sampleParams.includeBatchMore = true
	baseFrame, err := marshalItemsNoHTML(BuildItemsFrameMap(sampleParams))
	if err != nil {
		return nil, false, err
	}
	// Reserve 64 bytes of slack for multi-digit from_seq/to_seq values.
	baseBytes := len(baseFrame) + 64

	// Avoid splitting blocks of the same seq across adjacent frames whenever the preceding items form a non-empty
	// chunk; only split inside a seq when that single seq alone exceeds the frame budget.
	backOffToSeqBoundary := func(start, end int) int {
		if end >= len(items) || end <= start+1 || items[end-1].Seq != items[end].Seq {
			return end
		}
		boundary := end - 1
		for boundary > start && items[boundary-1].Seq == items[end].Seq {
			boundary--
		}
		if boundary > start {
			return boundary
		}
		return end
	}

	var frames [][]byte
	var prevTo int
	for start := 0; start < len(items); {
		first := start == 0
		end := start + 1
		est := baseBytes + itemSizes[start]
		for end < len(items) && est+1+itemSizes[end] <= budget {
			est += 1 + itemSizes[end]
			end++
		}
		end = backOffToSeqBoundary(start, end)
		for {
			last := end == len(items)
			chunk := items[start:end]
			chunkSpan := SplitChunkSpan(p.span, chunk, first, last, prevTo)
			chunkParams := p
			chunkParams.items = chunk
			chunkParams.span = chunkSpan
			chunkParams.includeHasMore = first
			chunkParams.includeMoreAfter = last
			chunkParams.includeBatchMore = !last || p.includeBatchMore
			frame, err := marshalItemsNoHTML(BuildItemsFrameMap(chunkParams))
			if err != nil {
				return nil, false, err
			}
			if len(frame) <= budget || end-start == 1 {
				if chunkSpan.toSeq != nil {
					prevTo = *chunkSpan.toSeq
				}
				frames = append(frames, frame)
				start = end
				break
			}
			end = backOffToSeqBoundary(start, end-1)
		}
	}
	if canDowngrade && maxRewriteFrames > 0 && len(frames) > maxRewriteFrames {
		resetFrames, err := marshalRewriteResetFrame(p, resetSeq)
		return resetFrames, err == nil, err
	}
	return frames, false, nil
}
