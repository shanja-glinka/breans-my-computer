package loginfolder_test

import (
	"fmt"
	"sync"
)

// seqIDs is a deterministic id generator shaped like the production UUIDs.
type seqIDs struct {
	mu sync.Mutex
	n  int
}

func (s *seqIDs) NewID() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", s.n), nil
}
