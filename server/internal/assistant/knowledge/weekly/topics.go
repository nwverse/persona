package weekly

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

// The daily and weekly passes use the same quiet window, topic order and fingerprints.
const (
	FromHour    = 3
	Quiet       = 10 * time.Minute
	SampleRunes = 60
	FoldFrom    = 20            // a topic of at least this many points has its small subtopics folded
	WaitTopics  = "topics_lane" // the topics lane has work left
	WaitUser    = "user_editing"
)

type topicMark struct {
	Max   int    `json:"max"`
	Sum   string `json:"sum,omitempty"`
	Asked bool   `json:"asked,omitempty"` // the parent question was asked for it, or there is none to ask (it was there at the first look, or it has a parent)
}

// Language is the owner's language as the knowledge base's prompts take it ("" is Chinese).
func Language(l i18n.Lang) string {
	if i18n.Valid(l) && l != i18n.ZhHans {
		return l.Name()
	}
	return ""
}

// PointNumber is the number of a point id ("p12" is 12); 0 for an id of another shape.
func PointNumber(id string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(id, "p"))
	if err != nil || !strings.HasPrefix(id, "p") || n < 0 {
		return 0
	}
	return n
}

// MaxPoint is the highest point number of a topic.
func MaxPoint(pts []kb.TopicPoint) int {
	m := 0
	for _, p := range pts {
		m = max(m, PointNumber(p.ID))
	}
	return m
}

// TopicSum is a short sum of what a topic holds that the tidy goes by: its points as they are, its name, its parent.
func TopicSum(t *kb.Topic, pts []kb.TopicPoint) string {
	h := sha256.New()
	_ = json.NewEncoder(h).Encode([]any{t.Name, t.Parent, pts})
	return hex.EncodeToString(h.Sum(nil)[:12])
}

// Line is s on one line, at most n runes.
func Line(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// Node is a subtopic of a topic as the tidy counts it.
type Node struct {
	path   []string
	total  int      // the points at or under it
	direct []string // the points exactly at it, as lines
}

// Nodes are a topic's subtopics, parents before their children, by path.
func Nodes(pts []kb.TopicPoint) []*Node {
	byPath := map[string]*Node{}
	var out []*Node
	for _, p := range pts {
		for i := 1; i <= len(p.Path); i++ {
			key := strings.Join(p.Path[:i], "\x00")
			n := byPath[key]
			if n == nil {
				n = &Node{path: slices.Clone(p.Path[:i])}
				byPath[key] = n
				out = append(out, n)
			}
			n.total++
			if i == len(p.Path) {
				n.direct = append(n.direct, Line(p.Text, SampleRunes))
			}
		}
	}
	slices.SortFunc(out, func(a, b *Node) int { return slices.Compare(a.path, b.path) })
	return out
}

func (n *Node) Path() []string    { return n.path }
func (n *Node) Samples() []string { return n.direct }
func (n *Node) Count() int        { return n.total }
