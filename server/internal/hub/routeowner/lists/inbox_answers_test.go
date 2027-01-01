package lists

import (
	"compress/gzip"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"
)

// The bounds: at most inboxAnswersMax answers, the oldest going first; a body over inboxAnswerMaxBody is not kept.
func TestInboxAnswersBounds(t *testing.T) {
	var c inboxAnswers
	pool := &sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}
	keyN := func(i int) inboxAnswerKey { return inboxAnswerKey{path: "/api/v1/inbox", query: fmt.Sprint(i)} }
	for i := range inboxAnswersMax + 3 {
		k := keyN(i)
		_, call, leader := c.join(k, nil, time.Now().Add(time.Duration(i)*time.Millisecond))
		if !leader {
			t.Fatal("no fetch under way, yet not the one to fetch")
		}
		c.finish(k, nil, call, &inboxAnswer{status: 200, body: []byte("{}"), shared: true})
	}
	if len(c.kept) != inboxAnswersMax || c.kept[keyN(0)] != nil || c.kept[keyN(inboxAnswersMax+2)] == nil {
		t.Fatalf("%d kept", len(c.kept))
	}
	big := keyN(100)
	_, call, _ := c.join(big, nil, time.Now())
	c.finish(big, nil, call, &inboxAnswer{status: 200, body: make([]byte, inboxAnswerMaxBody+1), shared: true})
	if c.kept[big] != nil || c.size != inboxAnswersMax*2 {
		t.Fatalf("the big one kept: %d bytes counted", c.size)
	}
	// The gzipped copy is made once, counts while its answer is kept, and goes with it.
	last := keyN(inboxAnswersMax + 2)
	gz := c.gzipped(c.kept[last], pool)
	if len(gz) == 0 || c.size != inboxAnswersMax*2+len(gz) || &c.gzipped(c.kept[last], pool)[0] != &gz[0] {
		t.Fatalf("%d bytes counted with a gzipped copy of %d", c.size, len(gz))
	}
	c.drop(last)
	if c.size != (inboxAnswersMax-1)*2 {
		t.Fatalf("%d bytes counted after dropping it", c.size)
	}
}

// The tag leaves out the top-level as_of's value, wherever it is; If-None-Match compares weakly, in lists.
func TestInboxAnswerTag(t *testing.T) {
	tagOf := func(body string) string { return (&inboxAnswer{body: []byte(body)}).etag() }
	for _, tc := range []struct {
		a, b string
		same bool
	}{
		{`{"as_of":"1","items":[1]}`, `{"as_of":"2","items":[1]}`, true},
		{`{"items":[{"as_of":"1"}], "as_of" : "1"}`, `{"items":[{"as_of":"1"}], "as_of" : "2"}`, true},
		{`{"items":[{"as_of":"1"}],"as_of":"1"}`, `{"items":[{"as_of":"2"}],"as_of":"1"}`, false},
		{`{"as_of":"1","items":[1]}`, `{"as_of":"1","items":[2]}`, false},
		{`[1]`, `[2]`, false},
	} {
		if (tagOf(tc.a) == tagOf(tc.b)) != tc.same {
			t.Errorf("%s and %s: tags %s and %s", tc.a, tc.b, tagOf(tc.a), tagOf(tc.b))
		}
	}
	for _, tc := range []struct {
		inm  []string
		want bool
	}{
		{[]string{`W/"i1-ab"`}, true},
		{[]string{`"i1-ab"`}, true},
		{[]string{`"x"`, ` W/"y" , W/"i1-ab"`}, true},
		{[]string{`*`}, true},
		{[]string{`W/"i1-"`}, false},
		{[]string{`W/"i1-abc"`, `i1-ab`}, false},
	} {
		if got := TagMatches(tc.inm, `W/"i1-ab"`); got != tc.want {
			t.Errorf("%q: %v", tc.inm, got)
		}
	}
}

func TestInboxAnswerExpiresAtTTL(t *testing.T) {
	var c inboxAnswers
	start := time.Now()
	key := inboxAnswerKey{path: "/api/v1/inbox"}
	_, call, _ := c.join(key, nil, start)
	a := &inboxAnswer{shared: true, body: []byte("{}")}
	c.finish(key, nil, call, a)
	if got, _, _ := c.join(key, nil, start.Add(inboxAnswerTTL-time.Nanosecond)); got != a {
		t.Fatal("answer expired early")
	}
	if got, next, leader := c.join(key, nil, start.Add(inboxAnswerTTL)); got != nil || !leader || call == next {
		t.Fatal("answer reused past TTL")
	}
}
