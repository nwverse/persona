package triagepace

import (
	"cmp"
	"slices"
)

// maxTracked is how many ids each map of the Book holds; past it the id that came in first is dropped.
const maxTracked = 4096

// bounded is a map of at most maxTracked ids that drops the one that came in first when a new one would pass the
// bound, in constant time on average: an id dropped is only asked about sooner (its cursor starts over, its backoff
// resets), never later. Its zero value is ready. Under the Book's mu.
type bounded[T any] struct {
	m     map[string]boundedEntry[T]
	order []boundedKey // ids in the order they came in, each with the sequence of the entry it was added with
	seq   uint64
}

type boundedEntry[T any] struct {
	v   T
	seq uint64
}

type boundedKey struct {
	id  string
	seq uint64
}

func (b *bounded[T]) get(id string) (T, bool) {
	e, ok := b.m[id]
	return e.v, ok
}

func (b *bounded[T]) len() int { return len(b.m) }

// put sets id's value; an id already there keeps its place in the order.
func (b *bounded[T]) put(id string, v T) {
	if b.m == nil {
		b.m = map[string]boundedEntry[T]{}
	}
	if e, ok := b.m[id]; ok {
		b.m[id] = boundedEntry[T]{v: v, seq: e.seq}
		return
	}
	b.seq++
	b.m[id] = boundedEntry[T]{v: v, seq: b.seq}
	b.order = append(b.order, boundedKey{id, b.seq})
	for len(b.m) > maxTracked {
		k := b.order[0]
		b.order = b.order[1:]
		if e, ok := b.m[k.id]; ok && e.seq == k.seq {
			delete(b.m, k.id)
		}
	}
	if len(b.order) > 2*maxTracked { // entries deleted meanwhile: rebuild the order from what is left
		b.order = b.order[:0:0]
		for id, e := range b.m {
			b.order = append(b.order, boundedKey{id, e.seq})
		}
		slices.SortFunc(b.order, func(x, y boundedKey) int { return cmp.Compare(x.seq, y.seq) })
	}
}

func (b *bounded[T]) del(id string) { delete(b.m, id) }
