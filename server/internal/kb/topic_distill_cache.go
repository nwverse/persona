package kb

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
)

type distillSourceKey struct{ kind, id string }

type distillFileStamp struct {
	version metaStamp
	mode    os.FileMode
}

func distillStamp(info os.FileInfo) distillFileStamp {
	return distillFileStamp{stampOf(info), info.Mode()}
}

type distillFileValue[T any] struct {
	stamp distillFileStamp
	value T
}

// Distill marks and summary hashes are checked by path on every lookup because other writers can edit or replace the files.
type distillFileCache[T any] struct {
	mu      sync.Mutex
	entries map[distillSourceKey]distillFileValue[T]
	reads   uint64 // file reads observed by tests
}

func (c *distillFileCache[T]) read(key distillSourceKey, path string, decode func([]byte, error) T) T {
	c.mu.Lock()
	defer c.mu.Unlock()
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		delete(c.entries, key)
		var zero T
		return zero
	}
	if err == nil && info.Mode().IsRegular() {
		if saved, ok := c.entries[key]; ok && saved.stamp == distillStamp(info) {
			return saved.value
		}
	}
	return c.fill(key, path, decode)
}

// fill reads through one handle so a replacement between the path stat and open cannot pair a value with the wrong stamp.
// The caller holds mu.
func (c *distillFileCache[T]) fill(key distillSourceKey, path string, decode func([]byte, error) T) T {
	delete(c.entries, key)
	c.reads++
	f, err := os.Open(path)
	if err != nil {
		return decode(nil, err)
	}
	defer f.Close()
	before, statErr := f.Stat()
	raw, err := io.ReadAll(f)
	value := decode(raw, err)
	if err == nil && statErr == nil && before.Mode().IsRegular() && int64(len(raw)) == before.Size() {
		stamp := distillStamp(before)
		if after, err := f.Stat(); err == nil && distillStamp(after) == stamp {
			if c.entries == nil {
				c.entries = make(map[distillSourceKey]distillFileValue[T])
			}
			c.entries[key] = distillFileValue[T]{stamp, value}
		}
	}
	return value
}

func (c *distillFileCache[T]) prune(seen map[distillSourceKey]struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for key := range c.entries {
		if _, ok := seen[key]; !ok {
			delete(c.entries, key)
		}
	}
}

func (s *Store) pruneDistillFiles(projects []*Project, chats []*Chat) {
	seen := make(map[distillSourceKey]struct{}, len(projects)+len(chats))
	for _, p := range projects {
		seen[distillSourceKey{KindProject, p.Slug}] = struct{}{}
	}
	for _, c := range chats {
		seen[distillSourceKey{KindChat, c.ID}] = struct{}{}
	}
	s.topicMarks.prune(seen)
	s.distillHashes.prune(seen)
}

func (s *Store) topicMark(kind, id string) topicMark {
	return s.topicMarks.read(distillSourceKey{kind, id}, s.path(kind, id, topicMarkFile), decodeTopicMark)
}

func (s *Store) putTopicMark(kind, id string, m topicMark) error {
	path := s.path(kind, id, topicMarkFile)
	c := &s.topicMarks
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := writeJSON(path, m); err != nil {
		return err
	}
	// Read back the persisted value and stamp together, even if another writer has already replaced the file.
	c.fill(distillSourceKey{kind, id}, path, decodeTopicMark)
	return nil
}

func decodeTopicMark(raw []byte, err error) topicMark {
	var mark topicMark
	if err == nil {
		_ = json.Unmarshal(raw, &mark)
	}
	return mark
}

func (s *Store) distillSummaryHash(id string) string {
	return s.distillHashes.read(distillSourceKey{KindChat, id}, s.path(KindChat, id, "summary.md"), hashDistillSummary)
}

func hashDistillSummary(raw []byte, _ error) string {
	sum := strings.TrimSpace(string(raw))
	if sum == "" {
		return ""
	}
	return summaryHash(sum)
}
