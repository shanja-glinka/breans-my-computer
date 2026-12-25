package worknote

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// The form of the id of a work a note is named by is the form the work core writes and reads (work.ValidNoteID).
func TestWireNoteIDAgreesWithTheWorkCore(t *testing.T) {
	t.Parallel()
	for _, id := range []string{noteWorkID, "", "x", "6F1D1F0E-0000-4000-8000-00000000A001", noteWorkID + "0", "6f1d1f0e_0000_4000_8000_00000000a001", "../../etc/passwd-aaaaaaaaaaaaaaaaaaaa", "0190aaaa-bbbb-7ccc-8ddd-eeeeeeeeeee1"} {
		if workbridgev1.ValidNoteWorkID(id) != work.ValidNoteID(id) {
			t.Errorf("%q: the wire and the work core disagree", id)
		}
	}
}

const noteWorkID = "6f1d1f0e-0000-4000-8000-00000000a001"
