//go:build darwin || linux

package hostfiles

import (
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestTheCopyIsMadeAtThePathTheDataLayerNames: the data layer of a turn names the path of a delivered file with work.AttachmentPath, and the
// store makes the copy at the path Materialize reports; for every kind of name they are the same path.
func TestTheCopyIsMadeAtThePathTheDataLayerNames(t *testing.T) {
	s, _ := newStore(t)
	for i, name := range []string{"report.pdf", "Мой отчёт.txt", "../../etc/passwd", ".hidden", "", "a b c.tar.gz", strings.Repeat("ж", 80) + ".markdown-extension-long"} {
		ss := newSession(t)
		id := testID(100 + i)
		put(t, s, id, "bytes")
		c, err := materialize(t, s, ss, NewTurnBudget(1<<20), id, name, false)
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		if want := work.AttachmentPath(id, name); c.RelPath != want {
			t.Errorf("%q: the layer names %q, the copy is at %q", name, want, c.RelPath)
		}
	}
}
