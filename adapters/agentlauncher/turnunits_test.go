package agentlauncher

import (
	"slices"
	"testing"
)

func TestTurnUnitNamesReadsOnlyTurnUnitNames(t *testing.T) {
	t.Parallel()
	listing := []byte("threads-turn-0123456789abcdef0123456789abcdef.service loaded active running Breans turn\n" +
		"threads-turn-legacy_7.service loaded deactivating stop-sigterm Breans turn\n" +
		"threads-hostworker.service loaded active running Breans worker\n\n")
	want := []string{"threads-turn-0123456789abcdef0123456789abcdef", "threads-turn-legacy_7"}
	if got := turnUnitNames(listing); !slices.Equal(got, want) {
		t.Fatalf("live turn units = %q, want %q", got, want)
	}
	if got := turnUnitNames(nil); got == nil || len(got) != 0 {
		t.Fatalf("empty listing = %q, want no names", got)
	}
}
