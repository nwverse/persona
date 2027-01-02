package registry

import (
	"errors"
	"testing"
)

func TestSourceMoveExcludesManagerRemoval(t *testing.T) {
	var s Service[string, *busConnStub]
	failed := errors.New("source move failed")
	source, err := s.WithSourceMove(func() (string, error) {
		if s.moves.managers.TryLock() {
			s.moves.managers.Unlock()
			t.Fatal("manager removal entered during a source move")
		}
		return "mail:x", failed
	})
	if source != "mail:x" || err != failed {
		t.Fatalf("source move returned %q, %v", source, err)
	}
	if !s.moves.managers.TryLock() {
		t.Fatal("a failed source move still blocks manager removal")
	}
	s.moves.managers.Unlock()
}
