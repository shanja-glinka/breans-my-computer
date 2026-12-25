package hostworker

import (
	"testing"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
)

// TestHostWriterGenerationNeverGoesBack: an open frame built before a
// concurrent take-control carries an older generation and must not
// re-enable the superseded writer on the host.
func TestHostWriterGenerationNeverGoesBack(t *testing.T) {
	t.Parallel()
	m := &WorkSessions{writers: map[string]int64{}, attaches: map[string]*hostAttach{}}
	key := "a1b2c3d4e5f6a7b8"
	m.frame(t.Context(), ws1.Frame{Type: ws1.FrameWriter, Key: key, WriterGeneration: 5})
	m.observeWriter(key, 4)
	if got := m.writer(key); got != 5 {
		t.Fatalf("writer generation = %d, want 5", got)
	}
}
